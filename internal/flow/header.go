package flow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/problem"
)

// headerName is the predeclared builtin a flow calls, at most once and at
// top level, to set its timeout and tags.
const headerName = "flow"

// headerUsage shows how the header is written.
const headerUsage = `flow(timeout = "2m", tags = ["smoke"])`

// header is what a flow's header declares.
type header struct {
	timeout time.Duration
	tags    []string
}

// readHeader finds the flow header in f and evaluates its arguments,
// adding a problem for each mistake in it. f must not have been resolved
// yet: it is parsed only for this. The header is read before the flow
// runs, so its arguments may use only literals and predeclared names. A
// header call inside a def or lambda is rejected.
func (c *checker) readHeader(f *syntax.File) header {
	var calls []*syntax.CallExpr
	for _, stmt := range f.Stmts {
		if as, ok := stmt.(*syntax.AssignStmt); ok && as.Op == syntax.EQ {
			if id, ok := as.LHS.(*syntax.Ident); ok && id.Name == headerName {
				c.add(problem.HeaderAssigned, id.NamePos,
					fmt.Sprintf("%q is the flow header, so assigning to it hides it and fails with \"referenced before assignment\"", headerName),
					"call it on its own line instead: "+headerUsage)
				continue
			}
		}
		syntax.Walk(stmt, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.DefStmt, *syntax.LambdaExpr:
				if nested := headerCallIn(n); nested != nil {
					c.add(problem.HeaderNested, nested.Lparen,
						fmt.Sprintf("%s(...) is the flow header, so it cannot be called inside a function", headerName),
						"call it once at the top level of the file: "+headerUsage)
				}
				return false
			}
			if call := headerCall(n); call != nil {
				calls = append(calls, call)
			}
			return true
		})
	}
	if len(calls) == 0 {
		return header{}
	}
	for _, call := range calls[1:] {
		c.add(problem.HeaderRepeated, call.Lparen,
			fmt.Sprintf("%s(...) is called again; a flow has at most one header (first at %s)", headerName, calls[0].Lparen),
			"merge the arguments into the first call")
	}

	var h header
	capture := starlark.NewBuiltin(headerName, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		h = c.unpackHeader(calls[0], args, kwargs)
		return starlark.None, nil
	})
	env := starlark.StringDict{headerName: capture}
	for name, v := range predeclared {
		if name != headerName {
			env[name] = v
		}
	}
	if _, err := starlark.EvalExprOptions(fileOptions, &starlark.Thread{Name: "header"}, calls[0], env); err != nil {
		var resolveErrs resolve.ErrorList
		if errors.As(err, &resolveErrs) {
			for _, re := range resolveErrs {
				if strings.Contains(re.Msg, "repeated") {
					c.add(problem.HeaderArgs, re.Pos, headerName+": "+re.Msg, "give each argument once: "+headerUsage)
					continue
				}
				c.add(problem.HeaderNotLiteral, re.Pos, re.Msg+"; header arguments must be literals",
					"the header is read before the flow runs, so it cannot refer to globals; write the value inline")
			}
			return header{}
		}
		msg := err.Error()
		if evalErr, ok := err.(*starlark.EvalError); ok {
			msg = evalErr.Msg
		}
		c.add(problem.HeaderNotLiteral, calls[0].Lparen, msg, "header arguments must be literals: "+headerUsage)
		return header{}
	}
	return h
}

// headerCallIn gives the first call of the flow header inside n, or nil.
func headerCallIn(n syntax.Node) *syntax.CallExpr {
	var found *syntax.CallExpr
	syntax.Walk(n, func(n syntax.Node) bool {
		if found == nil {
			found = headerCall(n)
		}
		return found == nil
	})
	return found
}

// headerCall gives n if it is a call of the flow header.
func headerCall(n syntax.Node) *syntax.CallExpr {
	call, ok := n.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	if id, ok := call.Fn.(*syntax.Ident); ok && id.Name == headerName {
		return call
	}
	return nil
}

// unpackHeader validates the header's arguments, adding a problem for
// each bad one.
func (c *checker) unpackHeader(call *syntax.CallExpr, args starlark.Tuple, kwargs []starlark.Tuple) header {
	var h header
	if len(args) > 0 {
		c.add(problem.HeaderArgs, call.Lparen, headerName+"(...) takes only keyword arguments", "usage: "+headerUsage)
	}
	for _, kv := range kwargs {
		name, v := string(kv[0].(starlark.String)), kv[1]
		switch name {
		case "timeout":
			var d durationArg
			if err := d.Unpack(v); err != nil {
				c.add(problem.HeaderTimeout, call.Lparen, fmt.Sprintf("%s: timeout %v", headerName, err),
					`give a positive duration such as "2m" or 90 (seconds)`)
				continue
			}
			h.timeout = time.Duration(d)
		case "tags":
			h.tags = c.unpackTags(call, v)
		default:
			c.add(problem.HeaderArgs, call.Lparen, fmt.Sprintf("%s: unexpected keyword argument %q", headerName, name),
				"the header takes timeout= and tags=: "+headerUsage)
		}
	}
	return h
}

// unpackTags validates the header's tags.
func (c *checker) unpackTags(call *syntax.CallExpr, v starlark.Value) []string {
	const hint = `give a list of distinct non-empty strings without spaces or commas, such as tags = ["smoke"]`
	list, ok := v.(*starlark.List)
	if !ok {
		c.add(problem.HeaderTags, call.Lparen, fmt.Sprintf("%s: tags is a %s, want a list", headerName, v.Type()), hint)
		return nil
	}
	var tags []string
	for i := range list.Len() {
		s, ok := starlark.AsString(list.Index(i))
		switch {
		case !ok:
			c.add(problem.HeaderTags, call.Lparen, fmt.Sprintf("%s: tags[%d] is a %s, want a string", headerName, i, list.Index(i).Type()), hint)
		case s == "" || strings.ContainsFunc(s, isTagSpace):
			c.add(problem.HeaderTags, call.Lparen, fmt.Sprintf("%s: tag %q must be non-empty, without spaces or commas", headerName, s), hint)
		case slices.Contains(tags, s):
			c.add(problem.HeaderTags, call.Lparen, fmt.Sprintf("%s: tag %q is listed twice", headerName, s), hint)
		default:
			tags = append(tags, s)
		}
	}
	return tags
}

func isTagSpace(r rune) bool {
	return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

// headerBuiltin is the flow header as a flow runs: Load has already read
// and validated it, so at run time it only refuses calls from inside a
// function.
func headerBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if thread.CallStackDepth() > 2 {
		return nil, fmt.Errorf("%s(...) is the flow header; call it once at the top level of the file", headerName)
	}
	return starlark.None, nil
}

// ReadTags reads the tags the header of the flow file at path, in the repo
// at root, declares, for selection, without checking the rest of the flow.
// When the header cannot be read, because the file does not parse or the
// header has a mistake, it gives the problems that say why instead. The
// error is for a file that cannot be read.
func ReadTags(root, path string) ([]string, []evidence.ProblemData, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil, nil, err
	}
	file := filepath.ToSlash(rel)
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	f, err := fileOptions.Parse(file, src, 0)
	if err != nil {
		return nil, parseProblems(file, src, err), nil
	}
	c := &checker{file: file}
	h := c.readHeader(f)
	if c.blocking() {
		return nil, c.problems, nil
	}
	return h.tags, nil, nil
}
