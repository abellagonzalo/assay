package flow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/surface"
)

// Surfaces is what a flow's static check knows of the config's surfaces.
type Surfaces struct {
	// Type gives the type of the surface declared by name, or nil when no
	// usable surface is declared by that name.
	Type func(name string) *surface.Type
	// Env, if set, also checks the flow against one environment's
	// bindings.
	Env *Env
}

// Env is an environment a flow is checked against.
type Env struct {
	Name string
	// Binding gives the decoded config of the environment's binding of a
	// surface, and whether it binds the surface at all.
	Binding func(surface string) (cfg any, ok bool)
}

// engineParams are the parameters the engine adds to every primitive.
var engineParams = []surface.Param{
	{Name: "check", Kind: surface.Bool},
	{Name: "timeout", Kind: surface.Duration},
}

// tracked is what the schema check knows a name in a phase holds: a
// surface, possibly derived, or a result object.
type tracked struct {
	surface string // the surface's name in config
	typ     *surface.Type
	object  *surface.Object
}

// primitiveUse is a primitive call found in a phase.
type primitiveUse struct {
	surface string
	prim    *surface.Primitive
	pos     syntax.Position
}

// checkSchemas checks how each phase uses the surfaces it takes, against
// their surface types: the primitives called and their arguments, and the
// attributes of the result objects they return. It knows a name only
// where the phase binds it once, from its parameters or a primitive call,
// so it never reports a name the flow reuses for something else. It gives
// the primitive calls it found.
func (c *checker) checkSchemas(f *syntax.File, types func(string) *surface.Type) []primitiveUse {
	var uses []primitiveUse
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || (def.Name.Name != setupPhase && def.Name.Name != verifyPhase) || len(def.Params) < 2 {
			continue
		}
		bound := bindings(def.Body)
		scope := map[string]tracked{}
		for _, p := range def.Params[1:] {
			id, ok := p.(*syntax.Ident)
			if !ok || bound[id.Name] > 0 {
				continue
			}
			if t := types(id.Name); t != nil {
				scope[id.Name] = tracked{surface: id.Name, typ: t}
			}
		}
		// Results and derived surfaces, assigned once from a primitive call.
		for _, body := range def.Body {
			syntax.Walk(body, func(n syntax.Node) bool {
				as, ok := n.(*syntax.AssignStmt)
				if !ok || as.Op != syntax.EQ {
					return true
				}
				lhs, ok := as.LHS.(*syntax.Ident)
				if !ok || bound[lhs.Name] != 1 {
					return true
				}
				s, prim := primitiveCall(as.RHS, scope)
				switch {
				case prim == nil:
				case prim.Derives:
					scope[lhs.Name] = tracked{surface: s.surface, typ: s.typ}
				case prim.Returns != nil:
					scope[lhs.Name] = tracked{object: prim.Returns}
				}
				return true
			})
		}
		uses = append(uses, c.walkSchema(def.Body, scope)...)
	}
	return uses
}

// primitiveCall gives, if e calls a known primitive on a surface in
// scope, the surface and the primitive.
func primitiveCall(e syntax.Expr, scope map[string]tracked) (tracked, *surface.Primitive) {
	call, ok := e.(*syntax.CallExpr)
	if !ok {
		return tracked{}, nil
	}
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok {
		return tracked{}, nil
	}
	x, ok := dot.X.(*syntax.Ident)
	if !ok || scope[x.Name].typ == nil {
		return tracked{}, nil
	}
	s := scope[x.Name]
	return s, primitive(s.typ, dot.Name.Name)
}

func primitive(t *surface.Type, name string) *surface.Primitive {
	for i := range t.Primitives {
		if t.Primitives[i].Name == name {
			return &t.Primitives[i]
		}
	}
	return nil
}

func method(o *surface.Object, name string) *surface.Method {
	for i := range o.Methods {
		if o.Methods[i].Name == name {
			return &o.Methods[i]
		}
	}
	return nil
}

// walkSchema checks the uses of the names in scope within body, and of
// those a nested function does not shadow within its own body.
func (c *checker) walkSchema(body []syntax.Stmt, scope map[string]tracked) []primitiveUse {
	var uses []primitiveUse
	var visit func(n syntax.Node) bool
	nested := func(params []syntax.Expr, body []syntax.Stmt) {
		inner := map[string]tracked{}
		shadowed := bindings(body)
		for _, p := range params {
			if id := paramIdent(p); id != nil {
				shadowed[id.Name]++
			}
		}
		for name, t := range scope {
			if shadowed[name] == 0 {
				inner[name] = t
			}
		}
		uses = append(uses, c.walkSchema(body, inner)...)
	}
	visit = func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.DefStmt:
			nested(n.Params, n.Body)
			return false
		case *syntax.LambdaExpr:
			nested(n.Params, []syntax.Stmt{&syntax.ReturnStmt{Result: n.Body}})
			return false
		case *syntax.CallExpr:
			dot, ok := n.Fn.(*syntax.DotExpr)
			if !ok {
				return true
			}
			x, ok := dot.X.(*syntax.Ident)
			if !ok {
				return true
			}
			t, ok := scope[x.Name]
			if !ok {
				return true
			}
			if params, positional, fn, ok := c.attribute(t, x.Name, dot); ok {
				c.checkArgs(fn, params, positional, n.Args, dot.Name.NamePos)
				if t.typ != nil {
					uses = append(uses, primitiveUse{surface: t.surface, prim: primitive(t.typ, dot.Name.Name), pos: dot.Name.NamePos})
				}
			}
			for _, a := range n.Args {
				syntax.Walk(a, visit)
			}
			return false
		case *syntax.DotExpr:
			if x, ok := n.X.(*syntax.Ident); ok {
				if t, ok := scope[x.Name]; ok {
					c.attribute(t, x.Name, n)
					return false
				}
			}
		}
		return true
	}
	for _, stmt := range body {
		syntax.Walk(stmt, visit)
	}
	return uses
}

// attribute checks that dot, on name holding t, names a primitive of the
// surface or a field or method of the object. For something callable, it
// gives its full name and its parameters.
func (c *checker) attribute(t tracked, name string, dot *syntax.DotExpr) (params []surface.Param, positional int, fn string, ok bool) {
	attr := dot.Name.Name
	if t.typ != nil {
		if p := primitive(t.typ, attr); p != nil {
			return append(slices.Clone(p.Params), engineParams...), len(p.Params), name + "." + attr, true
		}
		var names []string
		for _, p := range t.typ.Primitives {
			names = append(names, p.Name)
		}
		c.add(problem.UnknownPrimitive, dot.Name.NamePos,
			fmt.Sprintf("surface %s (%s) has no primitive %s", t.surface, t.typ.Name, attr),
			suggest(attr, names, "primitives"))
		return nil, 0, "", false
	}
	if m := method(t.object, attr); m != nil {
		return m.Params, len(m.Params), t.object.Name + "." + attr, true
	}
	var names []string
	for _, f := range t.object.Fields {
		if f.Name == attr {
			return nil, 0, "", false
		}
		names = append(names, f.Name)
	}
	for _, m := range t.object.Methods {
		names = append(names, m.Name+"()")
	}
	c.add(problem.UnknownAttribute, dot.Name.NamePos,
		fmt.Sprintf("%s is a %s, which has no field or method %s", name, t.object.Name, attr),
		suggest(attr, names, "its fields and methods"))
	return nil, 0, "", false
}

// suggest gives a hint listing what got could have been, nearest first
// when one is close.
func suggest(got string, names []string, what string) string {
	slices.Sort(names)
	hint := fmt.Sprintf("%s are %s", what, strings.Join(names, ", "))
	best, bestDist := "", 3
	for _, n := range names {
		if d := distance(got, strings.TrimSuffix(n, "()")); d < bestDist {
			best, bestDist = n, d
		}
	}
	if best != "" {
		return fmt.Sprintf("did you mean %s? %s", best, hint)
	}
	return hint
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// checkArgs checks a call's arguments against params, of which the first
// maxPositional may be passed positionally, in order, and all by name:
// unknown keywords, too many positional arguments, missing required
// parameters and literals of the wrong kind. Arguments passed with * or **
// are not counted.
func (c *checker) checkArgs(fn string, params []surface.Param, maxPositional int, args []syntax.Expr, pos syntax.Position) {
	given := map[string]bool{}
	spread := false
	positional := 0
	for _, a := range args {
		switch a := a.(type) {
		case *syntax.UnaryExpr:
			if a.Op == syntax.STAR || a.Op == syntax.STARSTAR {
				spread = true
				continue
			}
		case *syntax.BinaryExpr:
			if a.Op != syntax.EQ {
				break
			}
			id := a.X.(*syntax.Ident)
			i := slices.IndexFunc(params, func(p surface.Param) bool { return p.Name == id.Name })
			if i < 0 {
				c.add(problem.UnknownParam, id.NamePos, fmt.Sprintf("%s has no parameter %s", fn, id.Name),
					suggest(id.Name, paramList(params), "its parameters"))
				continue
			}
			given[id.Name] = !isNone(a.Y)
			c.checkKind(fn, params[i], a.Y)
			continue
		}
		if positional == maxPositional {
			start, _ := a.Span()
			c.add(problem.TooManyArgs, start, fmt.Sprintf("%s takes at most %d positional arguments", fn, maxPositional),
				"its parameters, in order, are "+strings.Join(paramList(params[:maxPositional]), ", ")+"; pass the rest by name")
			positional++
			continue
		}
		if positional < maxPositional {
			given[params[positional].Name] = !isNone(a)
			c.checkKind(fn, params[positional], a)
		}
		positional++
	}
	if spread {
		return
	}
	for _, p := range params {
		if p.Required && !given[p.Name] {
			c.add(problem.MissingParam, pos, fmt.Sprintf("%s needs %s", fn, p.Name),
				fmt.Sprintf("pass %s (%s): %s", p.Name, kindNames(p.Kind), p.Desc))
		}
	}
}

// isNone says whether e is None, which a call treats as not given.
func isNone(e syntax.Expr) bool {
	id, ok := e.(*syntax.Ident)
	return ok && id.Name == "None"
}

func paramList(params []surface.Param) []string {
	out := make([]string, len(params))
	for i, p := range params {
		out[i] = p.Name
	}
	return out
}

// checkKind checks a literal argument against the kinds its parameter
// accepts, as the engine converts it at run time. It knows nothing of
// arguments that are not literals.
func (c *checker) checkKind(fn string, p surface.Param, arg syntax.Expr) {
	got, lit := literalKind(arg)
	if got == 0 {
		return
	}
	ok := false
	switch got {
	case surface.String:
		ok = p.Kind&surface.String != 0
		if !ok && p.Kind&surface.Duration != 0 {
			_, err := time.ParseDuration(lit)
			ok = err == nil
		}
	case surface.Int:
		ok = p.Kind&(surface.Int|surface.Float|surface.Duration) != 0
	case surface.Float:
		ok = p.Kind&(surface.Float|surface.Duration) != 0
	default:
		ok = p.Kind&got != 0
	}
	if ok {
		return
	}
	start, _ := arg.Span()
	hint := fmt.Sprintf("%s takes %s", p.Name, kindNames(p.Kind))
	if p.Kind&surface.Duration != 0 {
		hint += `, a duration such as "10s" or a number of seconds`
	}
	c.add(problem.ParamType, start, fmt.Sprintf("%s: %s wants %s, got %s", fn, p.Name, kindNames(p.Kind), kindNames(got)), hint)
}

// literalKind gives the kind of a literal expression, and for a string
// its value, or 0 when e is not a literal.
func literalKind(e syntax.Expr) (surface.Kind, string) {
	switch e := e.(type) {
	case *syntax.Literal:
		switch e.Token {
		case syntax.STRING:
			return surface.String, e.Value.(string)
		case syntax.BYTES:
			return surface.Bytes, ""
		case syntax.INT:
			return surface.Int, ""
		case syntax.FLOAT:
			return surface.Float, ""
		}
	case *syntax.UnaryExpr:
		if e.Op == syntax.MINUS || e.Op == syntax.PLUS {
			if k, _ := literalKind(e.X); k == surface.Int || k == surface.Float {
				return k, ""
			}
		}
	case *syntax.ListExpr, *syntax.TupleExpr:
		return surface.List, ""
	case *syntax.DictExpr:
		return surface.Map, ""
	case *syntax.Ident:
		if e.Name == "True" || e.Name == "False" {
			return surface.Bool, ""
		}
	}
	return 0, ""
}

// bindings counts, by name, how often body binds each name: assignments,
// for loops, comprehensions and nested function names. Bindings inside
// nested functions count too, which errs on the side of not knowing what a
// name holds; their parameters are left to walkSchema.
func bindings(body []syntax.Stmt) map[string]int {
	out := map[string]int{}
	var targets func(e syntax.Expr)
	targets = func(e syntax.Expr) {
		switch e := e.(type) {
		case *syntax.Ident:
			out[e.Name]++
		case *syntax.TupleExpr:
			for _, x := range e.List {
				targets(x)
			}
		case *syntax.ListExpr:
			for _, x := range e.List {
				targets(x)
			}
		case *syntax.ParenExpr:
			targets(e.X)
		}
	}
	for _, stmt := range body {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.AssignStmt:
				targets(n.LHS)
			case *syntax.ForStmt:
				targets(n.Vars)
			case *syntax.ForClause:
				targets(n.Vars)
			case *syntax.DefStmt:
				out[n.Name.Name]++
			}
			return true
		})
	}
	return out
}

// paramIdent gives the name a function parameter binds.
func paramIdent(p syntax.Expr) *syntax.Ident {
	switch p := p.(type) {
	case *syntax.Ident:
		return p
	case *syntax.BinaryExpr:
		id, _ := p.X.(*syntax.Ident)
		return id
	case *syntax.UnaryExpr:
		id, _ := p.X.(*syntax.Ident)
		return id
	}
	return nil
}

// checkEnv checks the flow against env: each surface it uses is bound
// there, and each primitive it calls can be used with its binding.
func (c *checker) checkEnv(env *Env, surfaces []param, uses []primitiveUse) {
	for _, s := range surfaces {
		if _, ok := env.Binding(s.name); !ok {
			c.add(problem.UnboundSurface, s.pos,
				fmt.Sprintf("surface %s is not bound in environment %s, so a run there skips this flow", s.name, env.Name),
				fmt.Sprintf("bind %s under environments.%s in .assay/config.yaml, if the flow should run there", s.name, env.Name))
		}
	}
	for _, u := range uses {
		if u.prim == nil || u.prim.Check == nil {
			continue
		}
		cfg, ok := env.Binding(u.surface)
		if !ok {
			continue
		}
		if err := u.prim.Check(cfg); err != nil {
			c.add(problem.PrimitiveUnavailable, u.pos,
				fmt.Sprintf("%s.%s cannot be used in environment %s: %v", u.surface, u.prim.Name, env.Name, err),
				fmt.Sprintf("change the binding of %s under environments.%s, or do not call %s there", u.surface, env.Name, u.prim.Name))
		}
	}
}
