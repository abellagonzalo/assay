package flow

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.starlark.net/resolve"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/problem"
)

// checker collects the problems a flow file's static check finds.
type checker struct {
	file     string
	problems []evidence.ProblemData
	// secrets are the declared secrets the flow names in ctx.secret, in
	// order of first use, each with where it is first named.
	secrets []param
}

func (c *checker) add(code problem.Code, pos syntax.Position, msg, hint string) {
	c.addIn(code, c.file, pos, msg, hint)
}

// addIn reports a problem in file, which may be a helper the flow loads.
func (c *checker) addIn(code problem.Code, file string, pos syntax.Position, msg, hint string) {
	c.problems = append(c.problems, problem.New(code, file, pos, msg, hint))
}

// blocking says whether any problem found keeps the flow from running.
func (c *checker) blocking() bool {
	return slices.ContainsFunc(c.problems, func(p evidence.ProblemData) bool { return p.Severity == evidence.SeverityError })
}

// reportedAt says whether a problem was already reported at pos.
func (c *checker) reportedAt(pos syntax.Position) bool {
	return slices.ContainsFunc(c.problems, func(p evidence.ProblemData) bool { return p.Line == pos.Line && p.Col == pos.Col })
}

// ptr gives a pointer to a copy of v.
func ptr[T any](v T) *T { return &v }

// reservedFunctions are function names a flow must not define, with what
// to do instead.
var reservedFunctions = map[string]string{
	"teardown": "flows have no teardown; register each cleanup with ctx.defer(fn, ...) right after creating what it undoes",
	"run":      "a flow's checks go in verify(ctx, <surfaces…>); rename run to verify",
}

// checkFunctions checks the flow's top-level functions: it must define
// verify, and must not define a reserved function.
func (c *checker) checkFunctions(f *syntax.File) {
	hasVerify := false
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok {
			continue
		}
		if def.Name.Name == verifyPhase {
			hasVerify = true
		}
		if hint, ok := reservedFunctions[def.Name.Name]; ok {
			c.add(problem.ReservedFunction, def.Name.NamePos, fmt.Sprintf("a flow cannot define a function named %s", def.Name.Name), hint)
		}
	}
	if !hasVerify {
		c.add(problem.MissingVerify, syntax.MakePosition(&c.file, 1, 1), "the flow defines no verify function",
			`add def verify(ctx, <surfaces…>): with its expectations, starting with ctx.step("…")`)
	}
}

// checkCtxLiterals checks the ctx calls whose argument must be a literal
// for the check to know it: every ctx.uid prefix that is a string literal
// against the uid prefix format, and every ctx.secret name, which must be
// a string literal naming a declared secret. ctx is whatever a function
// names its first parameter, as phases and helpers take ctx first.
func (c *checker) checkCtxLiterals(f *syntax.File, declared func(string) bool) {
	seen := map[syntax.Position]bool{}
	syntax.Walk(f, func(n syntax.Node) bool {
		def, ok := n.(*syntax.DefStmt)
		if !ok || len(def.Params) == 0 {
			return true
		}
		ctx, ok := def.Params[0].(*syntax.Ident)
		if !ok {
			return true
		}
		for _, stmt := range def.Body {
			syntax.Walk(stmt, func(n syntax.Node) bool {
				call, ok := ctxCall(n, ctx.Name)
				if !ok || seen[call.Lparen] {
					return true
				}
				seen[call.Lparen] = true
				switch name := call.Fn.(*syntax.DotExpr).Name.Name; name {
				case "uid":
					if lit := stringLiteral(firstArg(call, "prefix")); lit != nil {
						if prefix := lit.Value.(string); !uidPrefix.MatchString(prefix) {
							c.add(problem.UIDPrefix, lit.TokenPos, fmt.Sprintf("uid prefix %q is not a lowercase letter followed by up to 11 lowercase letters or digits", prefix),
								`a prefix matches [a-z][a-z0-9]{0,11}: a short lowercase name for what the uid names, such as ctx.uid("cust")`)
						}
					}
				case "secret":
					arg := firstArg(call, "name")
					if arg == nil {
						return true
					}
					if lit := stringLiteral(arg); lit != nil {
						name := lit.Value.(string)
						switch {
						case !declared(name):
							c.add(problem.UnknownSecret, lit.TokenPos, fmt.Sprintf("no secret %q is declared in config", name),
								"declare it under secrets: in .assay/config.yaml, or name one of the declared secrets")
						case !slices.ContainsFunc(c.secrets, func(p param) bool { return p.name == name }):
							c.secrets = append(c.secrets, param{name, lit.TokenPos})
						}
						return true
					}
					start, _ := arg.Span()
					c.add(problem.SecretNotLiteral, start, "ctx.secret takes the secret's name as a string literal",
						`write the name itself, as in ctx.secret("api_token"), so that check knows which secrets the flow needs`)
				}
				return true
			})
		}
		return true
	})
}

// ctxCall gives n if it is a call of a method of ctx.
func ctxCall(n syntax.Node, ctx string) (*syntax.CallExpr, bool) {
	call, ok := n.(*syntax.CallExpr)
	if !ok {
		return nil, false
	}
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok {
		return nil, false
	}
	x, ok := dot.X.(*syntax.Ident)
	return call, ok && x.Name == ctx
}

// firstArg gives a call's first argument, passed positionally or as name.
func firstArg(call *syntax.CallExpr, name string) syntax.Expr {
	var arg syntax.Expr
	for _, a := range call.Args {
		if bin, ok := a.(*syntax.BinaryExpr); ok && bin.Op == syntax.EQ {
			if id, ok := bin.X.(*syntax.Ident); ok && id.Name == name {
				arg = bin.Y
			}
			continue
		}
		if arg == nil {
			arg = a
		}
	}
	return arg
}

// stringLiteral gives e if it is a string literal.
func stringLiteral(e syntax.Expr) *syntax.Literal {
	if lit, ok := e.(*syntax.Literal); ok && lit.Token == syntax.STRING {
		return lit
	}
	return nil
}

// checkRecursion finds top-level functions that call themselves, directly
// or through other top-level functions. The dialect forbids recursion, so
// such a function fails when it recurses; the check reports it before.
func (c *checker) checkRecursion(f *syntax.File) {
	defs := map[string]*syntax.DefStmt{}
	var order []string
	for _, stmt := range f.Stmts {
		if def, ok := stmt.(*syntax.DefStmt); ok {
			if _, dup := defs[def.Name.Name]; !dup {
				order = append(order, def.Name.Name)
			}
			defs[def.Name.Name] = def
		}
	}
	calls := map[string][]string{}
	for name, def := range defs {
		for _, stmt := range def.Body {
			syntax.Walk(stmt, func(n syntax.Node) bool {
				if call, ok := n.(*syntax.CallExpr); ok {
					if id, ok := call.Fn.(*syntax.Ident); ok && defs[id.Name] != nil && !slices.Contains(calls[name], id.Name) {
						calls[name] = append(calls[name], id.Name)
					}
				}
				return true
			})
		}
	}
	for _, name := range order {
		path := cycle(name, calls)
		if path == nil {
			continue
		}
		msg := fmt.Sprintf("%s calls itself", name)
		if len(path) > 2 {
			msg += " through " + strings.Join(path[1:len(path)-1], ", ")
		}
		c.add(problem.DialectRecursion, defs[name].Name.NamePos, msg+", and flows cannot recurse",
			"rewrite it as a for loop over range(n), or over a list that grows as you go")
	}
}

// cycle gives a shortest call path from start back to itself, or nil.
func cycle(start string, calls map[string][]string) []string {
	prev := map[string]string{}
	queue := []string{start}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, m := range calls[n] {
			if m == start {
				path := []string{start}
				for x := n; x != start; x = prev[x] {
					path = append(path, x)
				}
				slices.Reverse(path[1:])
				return append(path, start)
			}
			if _, seen := prev[m]; !seen {
				prev[m] = n
				queue = append(queue, m)
			}
		}
	}
	return nil
}

// resolveProblems turns the resolver's errors into problems.
func (c *checker) resolveProblems(err error) {
	var errs resolve.ErrorList
	if !errors.As(err, &errs) {
		c.add(problem.InvalidCode, syntax.Position{}, err.Error(), "")
		return
	}
	for _, e := range errs {
		// A mistake the header check already reported, such as a repeated
		// header argument, is not reported again.
		if c.reportedAt(e.Pos) {
			continue
		}
		switch {
		case strings.Contains(e.Msg, "does not support while loops"):
			c.add(problem.DialectWhile, e.Pos, "flows cannot use while loops",
				"loop over range(n) for a bounded loop, or use poll(fn, until = pred) to wait for something")
		case strings.Contains(e.Msg, "not within a function"):
			c.add(problem.DialectTopLevelControl, e.Pos, e.Msg+"; flows cannot use if or for at top level",
				"move it into a function, or build the value with a comprehension or a conditional expression")
		case strings.HasPrefix(e.Msg, "cannot reassign global"):
			c.add(problem.DialectGlobalReassign, e.Pos, e.Msg,
				"give the new value a new name, or compute it in a function")
		case strings.HasPrefix(e.Msg, "undefined: "):
			c.add(problem.UndefinedName, e.Pos, e.Msg,
				"define it, load it with load(), or check its spelling against the predeclared names")
		default:
			c.add(problem.InvalidCode, e.Pos, e.Msg, "")
		}
	}
}

// pythonism is a Python construct Starlark lacks, as a problem.
type pythonism struct {
	code      problem.Code
	msg, hint string
}

var (
	pyFString   = pythonism{problem.PythonFString, "f-strings are Python, not Starlark", `format with %: "id=%s" % id, or with "id={}".format(id)`}
	pyWith      = pythonism{problem.PythonWith, "Starlark has no with statement", "call the function directly; register what undoes it with ctx.defer(fn, ...)"}
	pyTry       = pythonism{problem.PythonTry, "Starlark has no try/except", "a failing call ends the flow; to judge a failure, pass check=False and expect on the result"}
	pyClass     = pythonism{problem.PythonClass, "Starlark has no classes", "use a dict, or struct(field = value), and plain functions"}
	pyImport    = pythonism{problem.PythonImport, "Starlark has no import", `load a helper with load("@helpers/<file>.star", "<name>")`}
	pyDecorator = pythonism{problem.PythonDecorator, "Starlark has no decorators", "call the wrapping function explicitly: f = wrap(f_impl)"}
	pyAssert    = pythonism{problem.PythonAssert, "Starlark has no assert statement", `use expect(actual, "label").to_equal(expected), which records the expectation`}
	pyRaise     = pythonism{problem.PythonRaise, "Starlark has no raise statement", `use expect(...) for a check, or fail("message") when the flow cannot go on`}
	pyGlobal    = pythonism{problem.PythonGlobal, "Starlark has no global or nonlocal statement", "return the new value, or keep shared state in a dict you mutate"}
	pyDel       = pythonism{problem.PythonDel, "Starlark has no del statement", "use d.pop(key) for a dict, or l.remove(x) for a list"}
	pyYield     = pythonism{problem.PythonYield, "Starlark has no generators", "build a list and return it"}
	pyAsync     = pythonism{problem.PythonAsync, "Starlark has no async or await", "calls are synchronous; to wait for something, use poll(fn, until = pred)"}
	pyIs        = pythonism{problem.PythonIs, "Starlark has no is operator", "compare with == or !=, as in x == None"}
	pyWalrus    = pythonism{problem.PythonWalrus, "Starlark has no assignment expressions (:=)", "assign the value on its own line first"}
)

// statementPythonisms are the Python keywords that start a statement
// Starlark lacks.
var statementPythonisms = map[string]pythonism{
	"with": pyWith, "try": pyTry, "class": pyClass, "import": pyImport, "from": pyImport,
	"assert": pyAssert, "raise": pyRaise, "global": pyGlobal, "nonlocal": pyGlobal,
	"del": pyDel, "async": pyAsync,
}

// anywherePythonisms are the Python keywords Starlark lacks wherever they
// appear.
var anywherePythonisms = map[string]pythonism{"yield": pyYield, "await": pyAsync, "is": pyIs}

// parseProblems gives the problems of a file that does not parse. The
// parser stops at its first error, so the source is scanned for every
// Python construct Starlark lacks; the parse error is a problem of its own
// unless such a construct is on its line.
func parseProblems(file string, src []byte, err error) []evidence.ProblemData {
	c := &checker{file: file}
	lines := map[int32]bool{}
	for _, f := range scanPythonisms(src) {
		c.add(f.code, syntax.MakePosition(&file, f.line, f.col), f.msg, f.hint)
		lines[f.line] = true
	}
	var se syntax.Error
	if errors.As(err, &se) {
		if !lines[se.Pos.Line] {
			c.add(problem.SyntaxError, se.Pos, se.Msg, "")
		}
	} else {
		c.add(problem.SyntaxError, syntax.Position{}, err.Error(), "")
	}
	return c.problems
}

// foundPythonism is a Python construct found in source, at line:col.
type foundPythonism struct {
	pythonism
	line, col int32
}

// scanPythonisms scans src, skipping strings and comments, for the Python
// constructs Starlark lacks. It is a lexer, not a parser: it knows where
// statements start but nothing of their structure.
func scanPythonisms(src []byte) []foundPythonism {
	var out []foundPythonism
	line, col := int32(1), int32(1)
	i := 0
	depth := 0
	stmtStart := true
	next := func() rune {
		r, n := utf8.DecodeRune(src[i:])
		i += n
		if r == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
		return r
	}
	peek := func(k int) byte {
		if i+k < len(src) {
			return src[i+k]
		}
		return 0
	}
	skipString := func() {
		quote := src[i]
		triple := peek(1) == quote && peek(2) == quote
		if triple {
			next()
			next()
		}
		next()
		for i < len(src) {
			switch r := next(); {
			case r == '\\':
				if i < len(src) {
					next()
				}
			case byte(r) == quote && !triple:
				return
			case byte(r) == quote && peek(0) == quote && peek(1) == quote:
				next()
				next()
				return
			case r == '\n' && !triple:
				return
			}
		}
	}
	found := func(p pythonism, l, c int32) {
		out = append(out, foundPythonism{p, l, c})
	}
	for i < len(src) {
		b := src[i]
		switch {
		case b == '#':
			for i < len(src) && src[i] != '\n' {
				next()
			}
		case b == '\n':
			next()
			if depth == 0 {
				stmtStart = true
			}
		case b == '\\' && peek(1) == '\n':
			next()
			next()
		case b == ' ' || b == '\t' || b == '\r':
			next()
		case b == '"' || b == '\'':
			skipString()
			stmtStart = false
		case b == '_' || unicode.IsLetter(rune(b)) || b >= utf8.RuneSelf:
			l, c := line, col
			start := i
			for i < len(src) {
				r, _ := utf8.DecodeRune(src[i:])
				if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
					break
				}
				next()
			}
			word := string(src[start:i])
			if (peek(0) == '"' || peek(0) == '\'') && len(word) <= 2 && strings.Trim(strings.ToLower(word), "rbfu") == "" {
				if strings.ContainsAny(word, "fF") {
					found(pyFString, l, c)
				}
				skipString()
				stmtStart = false
				continue
			}
			if p, ok := statementPythonisms[word]; ok && stmtStart {
				found(p, l, c)
			} else if p, ok := anywherePythonisms[word]; ok {
				found(p, l, c)
			}
			stmtStart = false
		case b == '@' && stmtStart:
			found(pyDecorator, line, col)
			next()
			stmtStart = false
		case b == ':' && peek(1) == '=':
			found(pyWalrus, line, col)
			next()
			next()
		case b == ';':
			next()
			stmtStart = depth == 0
		default:
			switch b {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth > 0 {
					depth--
				}
			}
			next()
			stmtStart = false
		}
	}
	return out
}
