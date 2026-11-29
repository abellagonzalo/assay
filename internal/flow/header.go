package flow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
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

// readHeader finds the flow header in f and evaluates its arguments. f
// must not have been resolved yet: it is parsed only for this. The
// header's arguments may use only literals and predeclared names.
func readHeader(f *syntax.File) (header, error) {
	var calls []*syntax.CallExpr
	for _, stmt := range f.Stmts {
		if as, ok := stmt.(*syntax.AssignStmt); ok && as.Op == syntax.EQ {
			if id, ok := as.LHS.(*syntax.Ident); ok && id.Name == headerName {
				return header{}, fmt.Errorf("%s: %q is the flow header, so assigning to it hides it and fails with \"referenced before assignment\"; call it on its own line instead: %s",
					id.NamePos, headerName, headerUsage)
			}
		}
		if def, ok := stmt.(*syntax.DefStmt); ok {
			var nested *syntax.CallExpr
			for _, s := range def.Body {
				syntax.Walk(s, func(n syntax.Node) bool {
					if call := headerCall(n); call != nil && nested == nil {
						nested = call
					}
					return nested == nil
				})
			}
			if nested != nil {
				return header{}, fmt.Errorf("%s: %s(...) is the flow header; call it once at the top level of the file, not inside %s", nested.Lparen, headerName, def.Name.Name)
			}
			continue
		}
		syntax.Walk(stmt, func(n syntax.Node) bool {
			if call := headerCall(n); call != nil {
				calls = append(calls, call)
			}
			return true
		})
	}
	switch len(calls) {
	case 0:
		return header{}, nil
	case 1:
	default:
		return header{}, fmt.Errorf("%s: %s(...) is called again; a flow has at most one header (first at %s)", calls[1].Lparen, headerName, calls[0].Lparen)
	}

	var h header
	capture := starlark.NewBuiltin(headerName, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var err error
		h, err = unpackHeader(b, args, kwargs)
		return starlark.None, err
	})
	env := starlark.StringDict{headerName: capture}
	for name, v := range predeclared {
		if name != headerName {
			env[name] = v
		}
	}
	if _, err := starlark.EvalExprOptions(fileOptions, &starlark.Thread{Name: "header"}, calls[0], env); err != nil {
		if evalErr, ok := err.(*starlark.EvalError); ok {
			err = fmt.Errorf("%s", evalErr.Msg)
		}
		return header{}, fmt.Errorf("%s: %w", calls[0].Lparen, err)
	}
	return h, nil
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

// unpackHeader validates the header's arguments.
func unpackHeader(b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (header, error) {
	if len(args) > 0 {
		return header{}, fmt.Errorf("%s: takes only keyword arguments (usage: %s)", b.Name(), headerUsage)
	}
	var timeout durationArg
	var tags *starlark.List
	if err := starlark.UnpackArgs(b.Name(), nil, kwargs, "timeout?", &timeout, "tags?", &tags); err != nil {
		return header{}, fmt.Errorf("%w (usage: %s)", err, headerUsage)
	}
	h := header{timeout: time.Duration(timeout)}
	if tags == nil {
		return h, nil
	}
	for i := range tags.Len() {
		s, ok := starlark.AsString(tags.Index(i))
		if !ok {
			return header{}, fmt.Errorf("%s: tags[%d] is a %s, want a string", b.Name(), i, tags.Index(i).Type())
		}
		if s == "" || strings.ContainsFunc(s, isTagSpace) {
			return header{}, fmt.Errorf("%s: tag %q must be non-empty, without spaces or commas", b.Name(), s)
		}
		if slices.Contains(h.tags, s) {
			return header{}, fmt.Errorf("%s: tag %q is listed twice", b.Name(), s)
		}
		h.tags = append(h.tags, s)
	}
	return h, nil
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
