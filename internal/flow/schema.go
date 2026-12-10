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
	// Secret says whether a secret is declared by name.
	Secret func(name string) bool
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
	// Secret says whether the environment sets a declared secret.
	Secret func(name string) bool
}

// timeoutParam is the engine's timeout= on every primitive.
var timeoutParam = surface.Param{Name: "timeout", Kind: surface.Duration}

// redactParam is the engine's redact= on every primitive.
var redactParam = surface.Param{Name: "redact", Kind: surface.List}

// redactWants and redactHint say what redact= takes, statically and at
// run time alike.
const (
	redactWants = `redact wants a list of key names, such as redact=["session"]`
	redactHint  = `pass a list of key names, such as redact=["session"]`
)

// titleParam is the engine's title= on every primitive: the call's title
// in reports.
var titleParam = surface.Param{Name: "title", Kind: surface.String}

// engineParams are the parameters the engine adds to every primitive.
var engineParams = []surface.Param{
	{Name: "check", Kind: surface.Bool},
	timeoutParam,
	redactParam,
	titleParam,
}

// primitiveParams gives the parameters a call of p takes, the engine's
// included, and how many of them may be passed positionally.
func primitiveParams(p *surface.Primitive) ([]surface.Param, int) {
	return append(slices.Clone(p.Params), engineParams...), len(p.Params)
}

// tracked is what the schema check knows a name or expression holds: a
// surface, possibly derived, a primitive of one not yet called, a result
// object, or the phase's ctx.
type tracked struct {
	surface string // the surface's name in config
	typ     *surface.Type
	prim    *surface.Primitive // set for a primitive referenced without a call
	object  *surface.Object
	ctx     bool
}

// isSurface says whether t is a surface, not one of its primitives.
func (t tracked) isSurface() bool { return t.typ != nil && t.prim == nil }

// primitiveUse is a primitive referenced in a phase, called or not.
type primitiveUse struct {
	// file is the file it is referenced in, the flow's or a helper's.
	file    string
	surface string
	prim    *surface.Primitive
	pos     syntax.Position
}

// checkSchemas checks how each phase uses the surfaces it takes, against
// their surface types: the primitives called and their arguments, and the
// attributes of the result objects they return. It follows a surface into
// a local function when every call of it passes the same known surface or
// object, ctx.defer(f, args…) counting as a call f(args…). It follows one
// into a function loaded from helpers the same way, when the helpers call
// it nowhere, and reports what it finds there at the helper's lines. It
// knows a name only where a function binds it once, from its parameters or
// from an expression whose type it knows, so it never reports a name the
// flow reuses for something else. It gives the primitives referenced.
func (c *checker) checkSchemas(f *syntax.File, types func(string) *surface.Type, helpers *helperSet) []primitiveUse {
	s := &schemaScopes{types: types, defs: map[string]*syntax.DefStmt{}, scopes: map[*syntax.DefStmt]map[string]tracked{},
		helperOf: map[*syntax.DefStmt]*helper{}, opaque: map[*syntax.DefStmt]bool{}}
	for _, stmt := range f.Stmts {
		if def, ok := stmt.(*syntax.DefStmt); ok {
			s.defs[def.Name.Name] = def
			s.order = append(s.order, def)
		}
	}
	s.loadHelpers(f, helpers)
	s.findCalls(f)
	var uses []primitiveUse
	for _, def := range s.order {
		uses = append(uses, c.walkSchema(def.Body, s.scope(def))...)
	}
	for _, def := range s.loaded {
		scope := s.scope(def)
		if len(scope) == 0 {
			continue
		}
		hc := &checker{file: s.helperOf[def].file}
		uses = append(uses, hc.walkSchema(def.Body, scope)...)
		c.problems = append(c.problems, hc.problems...)
	}
	return uses
}

// loadHelpers binds the names f loads from helpers to the functions they
// name. A function another helper loads, or whose own module names it
// anywhere but in its def, is called where the check cannot see.
func (s *schemaScopes) loadHelpers(f *syntax.File, helpers *helperSet) {
	elsewhere := helpers.loadedByHelpers()
	for _, ld := range loadStmts(f) {
		h := helpers.byModule[ld.ModuleName()]
		if h == nil {
			continue
		}
		for i, from := range ld.From {
			def := h.def(from.Name)
			name := ld.To[i].Name
			if def == nil || s.defs[name] != nil {
				continue
			}
			s.defs[name] = def
			if s.helperOf[def] == nil {
				s.helperOf[def] = h
				s.loaded = append(s.loaded, def)
			}
			if elsewhere[def] || h.mentions(def.Name.Name) > 1 {
				s.opaque[def] = true
			}
		}
	}
}

// schemaScopes works out what the check knows the names of each top-level
// function hold, the flow's and those it loads from helpers.
type schemaScopes struct {
	types func(string) *surface.Type
	// defs are the functions the flow's top level names: its own and
	// those it loads, by the name it loads them as.
	defs   map[string]*syntax.DefStmt
	order  []*syntax.DefStmt
	scopes map[*syntax.DefStmt]map[string]tracked
	// helperOf gives the helper of each function the flow loads, and
	// loaded lists those functions in load order.
	helperOf map[*syntax.DefStmt]*helper
	loaded   []*syntax.DefStmt
	// calls are the calls of each local function made directly in a
	// top-level function's body.
	calls map[*syntax.DefStmt][]localCall
	// A local function here is any the flow's top level names other than
	// a phase, its own or loaded from a helper.
	//
	// opaque are the local functions the check cannot see every call of:
	// used as a value, called from a nested function, at top level or in
	// a helper, or named by a local of a caller.
	opaque map[*syntax.DefStmt]bool
}

// localCall is a call of a local function made in caller's body.
type localCall struct {
	caller *syntax.DefStmt
	call   *syntax.CallExpr
}

// isPhase says whether def is setup or verify.
func isPhase(def *syntax.DefStmt) bool {
	return def.Name.Name == setupPhase || def.Name.Name == verifyPhase
}

// isLocalFunc says whether name is a local function: a top-level function
// of the flow other than a phase, or one it loads.
func (s *schemaScopes) isLocalFunc(name string) bool {
	def, ok := s.defs[name]
	return ok && !s.isFlowPhase(def)
}

// isFlowPhase says whether def is the flow's setup or verify.
func (s *schemaScopes) isFlowPhase(def *syntax.DefStmt) bool {
	return s.helperOf[def] == nil && isPhase(def)
}

// findCalls finds every call of each local function, and those whose
// calls it cannot all see. A phase's ctx.defer(f, args…) is a call of f
// with args.
func (s *schemaScopes) findCalls(f *syntax.File) {
	s.calls = map[*syntax.DefStmt][]localCall{}
	// ctxName names the ctx of the phase being walked, or is empty when
	// the walk is not in a phase or the phase rebinds its ctx.
	var ctxName string
	// walk finds the calls in root. A call made in a nested function, or
	// with no caller, is not one the check can follow.
	var walk func(root syntax.Node, caller *syntax.DefStmt, nested bool)
	walk = func(root syntax.Node, caller *syntax.DefStmt, nested bool) {
		syntax.Walk(root, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.DefStmt:
				for _, p := range n.Params {
					walk(p, caller, true)
				}
				for _, stmt := range n.Body {
					walk(stmt, caller, true)
				}
				return false
			case *syntax.LambdaExpr:
				for _, p := range n.Params {
					walk(p, caller, true)
				}
				walk(n.Body, caller, true)
				return false
			case *syntax.CallExpr:
				if !nested && caller != nil {
					if d, ok := ctxDefer(n, ctxName); ok {
						n = d
					}
				}
				id, ok := n.Fn.(*syntax.Ident)
				if !ok || !s.isLocalFunc(id.Name) {
					return true
				}
				def := s.defs[id.Name]
				if nested || caller == nil {
					s.opaque[def] = true
				} else {
					s.calls[def] = append(s.calls[def], localCall{caller: caller, call: n})
				}
				for _, a := range n.Args {
					walk(a, caller, nested)
				}
				return false
			case *syntax.Ident:
				if s.isLocalFunc(n.Name) {
					s.opaque[s.defs[n.Name]] = true
				}
			}
			return true
		})
	}
	for _, stmt := range f.Stmts {
		if _, ok := stmt.(*syntax.LoadStmt); ok {
			continue
		}
		caller, ok := stmt.(*syntax.DefStmt)
		if !ok {
			walk(stmt, nil, true)
			continue
		}
		locals := bindings(caller.Body)
		ctxName = ""
		if id := phaseCtx(caller); id != nil && locals[id.Name] == 0 {
			ctxName = id.Name
		}
		for _, p := range caller.Params {
			if id := paramIdent(p); id != nil {
				locals[id.Name]++
			}
			walk(p, nil, true)
		}
		for name := range locals {
			if s.isLocalFunc(name) {
				s.opaque[s.defs[name]] = true
			}
		}
		for _, stmt := range caller.Body {
			walk(stmt, caller, false)
		}
	}
}

// phaseCtx gives the parameter a phase binds its ctx to, or nil when def
// is not a phase.
func phaseCtx(def *syntax.DefStmt) *syntax.Ident {
	if !isPhase(def) || len(def.Params) == 0 {
		return nil
	}
	id, _ := def.Params[0].(*syntax.Ident)
	return id
}

// ctxDefer gives the call f(args…) that call makes, when call is
// ctxName.defer(f, args…) and ctxName is not empty.
func ctxDefer(call *syntax.CallExpr, ctxName string) (*syntax.CallExpr, bool) {
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok || ctxName == "" || dot.Name.Name != "defer" {
		return nil, false
	}
	if x, ok := dot.X.(*syntax.Ident); !ok || x.Name != ctxName {
		return nil, false
	}
	return deferredCall(call)
}

// deferredCall gives the call f(args…) that ctx.defer(f, args…) makes. It
// gives none when f is passed by name or with * or **.
func deferredCall(call *syntax.CallExpr) (*syntax.CallExpr, bool) {
	if len(call.Args) == 0 {
		return nil, false
	}
	if a, ok := call.Args[0].(*syntax.BinaryExpr); ok && a.Op == syntax.EQ {
		return nil, false
	}
	if a, ok := call.Args[0].(*syntax.UnaryExpr); ok && (a.Op == syntax.STAR || a.Op == syntax.STARSTAR) {
		return nil, false
	}
	return &syntax.CallExpr{Fn: call.Args[0], Lparen: call.Lparen, Args: call.Args[1:], Rparen: call.Rparen}, true
}

// scope gives what the check knows the names of def's body hold.
func (s *schemaScopes) scope(def *syntax.DefStmt) map[string]tracked {
	if scope, ok := s.scopes[def]; ok {
		return scope
	}
	// Until it is known, def's scope is empty, which ends recursion.
	s.scopes[def] = map[string]tracked{}
	params := map[string]tracked{}
	if s.isFlowPhase(def) {
		if id := phaseCtx(def); id != nil {
			params[id.Name] = tracked{ctx: true}
		}
		if len(def.Params) >= 2 {
			for _, p := range def.Params[1:] {
				if id, ok := p.(*syntax.Ident); ok {
					if t := s.types(id.Name); t != nil {
						params[id.Name] = tracked{surface: id.Name, typ: t}
					}
				}
			}
		}
	} else {
		params = s.localParams(def)
	}
	scope := bodyScope(def, params)
	s.scopes[def] = scope
	return scope
}

// localParams gives what the check knows a local function's parameters
// hold: those that every call of it passes the same known surface or
// object.
func (s *schemaScopes) localParams(def *syntax.DefStmt) map[string]tracked {
	params := map[string]tracked{}
	calls := s.calls[def]
	if s.opaque[def] || len(calls) == 0 {
		return params
	}
	for i, p := range def.Params {
		id, ok := p.(*syntax.Ident)
		if !ok {
			// A parameter with a default may not be passed, and those after
			// * or ** are not positional.
			break
		}
		var agreed tracked
		for j, lc := range calls {
			t, ok := typeOf(localArg(lc.call, i, id.Name), s.scope(lc.caller))
			if !ok || t.ctx || (j > 0 && t != agreed) {
				agreed = tracked{}
				break
			}
			agreed = t
		}
		if agreed != (tracked{}) {
			params[id.Name] = agreed
		}
	}
	return params
}

// localArg gives the argument a call passes to the parameter at index i
// named name, or nil when it passes none or passes arguments with * or **.
func localArg(call *syntax.CallExpr, i int, name string) syntax.Expr {
	var arg syntax.Expr
	positional := 0
	for _, a := range call.Args {
		switch a := a.(type) {
		case *syntax.UnaryExpr:
			if a.Op == syntax.STAR || a.Op == syntax.STARSTAR {
				return nil
			}
		case *syntax.BinaryExpr:
			if a.Op == syntax.EQ {
				if id, ok := a.X.(*syntax.Ident); ok && id.Name == name {
					arg = a.Y
				}
				continue
			}
		}
		if positional == i {
			arg = a
		}
		positional++
	}
	return arg
}

// bodyScope gives what the check knows the names of def's body hold: those
// of params the body does not rebind, and those it binds once from an
// expression of known type. A parameter the body rebinds is not known: it
// holds what it was passed until the rebinding, and something else after.
func bodyScope(def *syntax.DefStmt, params map[string]tracked) map[string]tracked {
	bound := bindings(def.Body)
	isParam := map[string]bool{}
	for _, p := range def.Params {
		if id := paramIdent(p); id != nil {
			isParam[id.Name] = true
		}
	}
	scope := map[string]tracked{}
	for name, t := range params {
		if bound[name] == 0 {
			scope[name] = t
		}
	}
	for _, stmt := range def.Body {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			as, ok := n.(*syntax.AssignStmt)
			if !ok || as.Op != syntax.EQ {
				return true
			}
			lhs, ok := as.LHS.(*syntax.Ident)
			if !ok || bound[lhs.Name] != 1 || isParam[lhs.Name] {
				return true
			}
			if t, ok := typeOf(as.RHS, scope); ok {
				scope[lhs.Name] = t
			}
			return true
		})
	}
	return scope
}

// typeOf gives what e holds, when the check knows it: a name in scope, a
// primitive of a surface, or what calling a primitive gives.
func typeOf(e syntax.Expr, scope map[string]tracked) (tracked, bool) {
	switch e := e.(type) {
	case *syntax.ParenExpr:
		return typeOf(e.X, scope)
	case *syntax.Ident:
		t, ok := scope[e.Name]
		return t, ok
	case *syntax.DotExpr:
		t, ok := typeOf(e.X, scope)
		if !ok || !t.isSurface() {
			return tracked{}, false
		}
		if p := primitive(t.typ, e.Name.Name); p != nil {
			return tracked{surface: t.surface, typ: t.typ, prim: p}, true
		}
	case *syntax.CallExpr:
		t, ok := typeOf(e.Fn, scope)
		if !ok || t.prim == nil {
			return tracked{}, false
		}
		switch {
		case t.prim.Derives:
			return tracked{surface: t.surface, typ: t.typ}, true
		case t.prim.Returns != nil:
			return tracked{object: t.prim.Returns}, true
		}
	}
	return tracked{}, false
}

// exprName gives how messages name e.
func exprName(e syntax.Expr) string {
	switch e := e.(type) {
	case *syntax.ParenExpr:
		return exprName(e.X)
	case *syntax.Ident:
		return e.Name
	case *syntax.DotExpr:
		return exprName(e.X) + "." + e.Name.Name
	case *syntax.CallExpr:
		return exprName(e.Fn) + "(…)"
	}
	return "…"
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
	// checkDot checks the attribute dot names, on an expression of known type,
	// and records a primitive it references. For something callable, it
	// gives its full name and parameters.
	checkDot := func(dot *syntax.DotExpr) (params []surface.Param, positional int, fn string, ok bool) {
		t, known := typeOf(dot.X, scope)
		if !known || t.prim != nil || t.ctx {
			return nil, 0, "", false
		}
		params, positional, fn, ok = c.attribute(t, exprName(dot.X), dot)
		if ok && t.isSurface() {
			uses = append(uses, primitiveUse{file: c.file, surface: t.surface, prim: primitive(t.typ, dot.Name.Name), pos: dot.Name.NamePos})
		}
		return params, positional, fn, ok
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
			switch fn := n.Fn.(type) {
			case *syntax.DotExpr:
				if params, positional, name, ok := checkDot(fn); ok {
					c.checkArgs(name, params, positional, n.Args, fn.Name.NamePos)
				}
				c.checkDeferredPrimitive(fn, n, scope)
				syntax.Walk(fn.X, visit)
			case *syntax.Ident:
				// A call of a primitive through an alias.
				if t, ok := scope[fn.Name]; ok && t.prim != nil {
					params, positional := primitiveParams(t.prim)
					c.checkArgs(t.surface+"."+t.prim.Name, params, positional, n.Args, fn.NamePos)
				}
			default:
				syntax.Walk(n.Fn, visit)
			}
			for _, a := range n.Args {
				syntax.Walk(a, visit)
			}
			return false
		case *syntax.DotExpr:
			checkDot(n)
			syntax.Walk(n.X, visit)
			return false
		}
		return true
	}
	for _, stmt := range body {
		syntax.Walk(stmt, visit)
	}
	return uses
}

// checkDeferredPrimitive checks the arguments of call, when it is
// ctx.defer(p, args…) for p a primitive, as those of the call p(args…) it
// makes. dot is call's function.
func (c *checker) checkDeferredPrimitive(dot *syntax.DotExpr, call *syntax.CallExpr, scope map[string]tracked) {
	if t, ok := typeOf(dot.X, scope); !ok || !t.ctx || dot.Name.Name != "defer" {
		return
	}
	d, ok := deferredCall(call)
	if !ok {
		return
	}
	t, ok := typeOf(d.Fn, scope)
	if !ok || t.prim == nil {
		return
	}
	pos, _ := d.Fn.Span()
	if fn, ok := d.Fn.(*syntax.DotExpr); ok {
		pos = fn.Name.NamePos
	}
	params, positional := primitiveParams(t.prim)
	c.checkArgs(t.surface+"."+t.prim.Name, params, positional, d.Args, pos)
}

// attribute checks that dot, on name holding t, names a primitive of the
// surface or a field or method of the object. For something callable, it
// gives its full name and its parameters.
func (c *checker) attribute(t tracked, name string, dot *syntax.DotExpr) (params []surface.Param, positional int, fn string, ok bool) {
	attr := dot.Name.Name
	if t.typ != nil {
		if p := primitive(t.typ, attr); p != nil {
			params, positional := primitiveParams(p)
			return params, positional, name + "." + attr, true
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
// parameters, parameters passed twice, literals of the wrong kind and
// literal timeouts that are not positive. Arguments passed with * or **
// are not counted.
func (c *checker) checkArgs(fn string, params []surface.Param, maxPositional int, args []syntax.Expr, pos syntax.Position) {
	given := map[string]bool{}
	passed := map[string]bool{}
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
			if passed[id.Name] {
				c.add(problem.DuplicateParam, id.NamePos, fmt.Sprintf("%s gets %s both positionally and by name", fn, id.Name),
					fmt.Sprintf("pass %s once, either in its position or as %s = …", id.Name, id.Name))
				continue
			}
			passed[id.Name] = true
			given[id.Name] = !isNone(a.Y)
			c.checkArg(fn, params[i], a.Y)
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
			passed[params[positional].Name] = true
			given[params[positional].Name] = !isNone(a)
			c.checkArg(fn, params[positional], a)
		}
		positional++
	}
	if spread {
		return
	}
	if strings.HasSuffix(fn, ".execute") && !given["expect_rows"] && slices.ContainsFunc(params, func(p surface.Param) bool { return p.Name == "expect_rows" }) {
		c.add(problem.ExecuteWithoutExpectRows, pos, fn+" is called without expect_rows",
			"pass expect_rows = n: a statement that touches any other number of rows is rolled back and fails, instead of silently changing the wrong rows")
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

// checkArg checks a literal argument: its kind, for the engine's timeout=
// that it is positive, as the engine rejects any other, and for its
// redact= that it is a list of strings.
func (c *checker) checkArg(fn string, p surface.Param, arg syntax.Expr) {
	if p == redactParam {
		c.checkRedact(fn, arg)
		return
	}
	if !c.checkKind(fn, p, arg) || p != timeoutParam {
		return
	}
	if d, ok := literalDuration(arg); ok && d <= 0 {
		start, _ := arg.Span()
		c.add(problem.ParamValue, start, fmt.Sprintf("%s: timeout must be positive, got %s", fn, d),
			`pass a positive duration such as "10s", or a number of seconds; leave timeout= out for the binding's default`)
	}
}

// checkRedact checks a literal redact=: a list whose literal keys are
// strings.
func (c *checker) checkRedact(fn string, arg syntax.Expr) {
	var list []syntax.Expr
	switch e := arg.(type) {
	case *syntax.ListExpr:
		list = e.List
	case *syntax.TupleExpr:
		list = e.List
	default:
		if got, _ := literalKind(arg); got != 0 {
			start, _ := arg.Span()
			c.add(problem.ParamType, start, fmt.Sprintf("%s: %s, got %s", fn, redactWants, kindNames(got)), redactHint)
		}
		return
	}
	for _, k := range list {
		if got, _ := literalKind(k); got != 0 && got != surface.String {
			start, _ := k.Span()
			c.add(problem.ParamType, start, fmt.Sprintf("%s: %s, but it holds %s", fn, redactWants, kindNames(got)), redactHint)
		}
	}
}

// literalDuration gives the duration a literal argument converts to: a
// number of seconds or a duration string.
func literalDuration(e syntax.Expr) (time.Duration, bool) {
	switch e := e.(type) {
	case *syntax.Literal:
		switch v := e.Value.(type) {
		case int64:
			return time.Duration(v) * time.Second, true
		case float64:
			return time.Duration(v * float64(time.Second)), true
		case string:
			d, err := time.ParseDuration(v)
			return d, err == nil
		}
	case *syntax.UnaryExpr:
		d, ok := literalDuration(e.X)
		switch {
		case !ok || e.Op == syntax.PLUS:
			return d, ok
		case e.Op == syntax.MINUS:
			return -d, true
		}
	}
	return 0, false
}

// checkKind checks a literal argument against the kinds its parameter
// accepts, as the engine converts it at run time, and says whether it is
// of an accepted kind as far as it knows. It knows nothing of arguments
// that are not literals.
func (c *checker) checkKind(fn string, p surface.Param, arg syntax.Expr) bool {
	got, lit := literalKind(arg)
	if got == 0 {
		return true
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
		return true
	}
	start, _ := arg.Span()
	hint := fmt.Sprintf("%s takes %s", p.Name, kindNames(p.Kind))
	if p.Kind&surface.Duration != 0 {
		hint += `, a duration such as "10s" or a number of seconds`
	}
	c.add(problem.ParamType, start, fmt.Sprintf("%s: %s wants %s, got %s", fn, p.Name, kindNames(p.Kind), kindNames(got)), hint)
	return false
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

// checkEnv checks the flow against env: each secret it reads is set
// there, each surface it uses is bound there, and each primitive it calls can be used with its binding.
func (c *checker) checkEnv(env *Env, surfaces []param, uses []primitiveUse) {
	for _, s := range c.secrets {
		if !env.Secret(s.name) {
			c.add(problem.UnsetSecret, s.pos,
				fmt.Sprintf("secret %s is not set in environment %s, so a run there skips this flow", s.name, env.Name),
				fmt.Sprintf("set it under secrets: or environments.%s.secrets in config.yaml, if the flow should run there", env.Name))
		}
	}
	for _, s := range surfaces {
		if _, ok := env.Binding(s.name); !ok {
			c.add(problem.UnboundSurface, s.pos,
				fmt.Sprintf("surface %s is not bound in environment %s, so a run there skips this flow", s.name, env.Name),
				fmt.Sprintf("bind %s under environments.%s in config.yaml, if the flow should run there", s.name, env.Name))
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
			c.addIn(problem.PrimitiveUnavailable, u.file, u.pos,
				fmt.Sprintf("%s.%s cannot be used in environment %s: %v", u.surface, u.prim.Name, env.Name, err),
				fmt.Sprintf("change the binding of %s under environments.%s, or do not call %s there", u.surface, env.Name, u.prim.Name))
		}
	}
}
