package flow

import (
	"fmt"
	"math"
	"strings"

	"go.starlark.net/starlark"

	"github.com/abellagonzalo/assay/evidence"
)

// predeclared holds the globals every flow sees besides the Starlark
// universe.
var predeclared = starlark.StringDict{
	"expect": starlark.NewBuiltin("expect", expectBuiltin),
}

// ctxValue is the ctx a flow's phases receive.
type ctxValue struct{ st *state }

var (
	_ starlark.HasAttrs = (*ctxValue)(nil)
	_ starlark.HasAttrs = (*expectation)(nil)
)

func (c *ctxValue) String() string        { return "<ctx>" }
func (c *ctxValue) Type() string          { return "ctx" }
func (c *ctxValue) Freeze()               {}
func (c *ctxValue) Truth() starlark.Bool  { return starlark.True }
func (c *ctxValue) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: ctx") }
func (c *ctxValue) AttrNames() []string   { return []string{"step"} }

func (c *ctxValue) Attr(name string) (starlark.Value, error) {
	if name == "step" {
		return starlark.NewBuiltin("ctx.step", c.step), nil
	}
	return nil, nil
}

// step closes the current step, if any, and opens a new one.
func (c *ctxValue) step(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var title string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &title); err != nil {
		return nil, err
	}
	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("%s: title must not be empty", b.Name())
	}
	c.st.openStep(title)
	return starlark.None, nil
}

// expectBuiltin implements expect(actual, label).
func expectBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var actual starlark.Value
	var label string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &actual, &label); err != nil {
		return nil, fmt.Errorf("%w (usage: expect(actual, \"label\"))", err)
	}
	if strings.TrimSpace(label) == "" {
		return nil, fmt.Errorf("%s: label must not be empty", b.Name())
	}
	return &expectation{actual: actual, label: label}, nil
}

// expectation is the value expect() returns; its matchers judge the actual
// value.
type expectation struct {
	actual starlark.Value
	label  string
}

func (e *expectation) String() string        { return fmt.Sprintf("<expectation %q>", e.label) }
func (e *expectation) Type() string          { return "expectation" }
func (e *expectation) Freeze()               {}
func (e *expectation) Truth() starlark.Bool  { return starlark.True }
func (e *expectation) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: expectation") }
func (e *expectation) AttrNames() []string   { return []string{"to_equal"} }

func (e *expectation) Attr(name string) (starlark.Value, error) {
	if name == "to_equal" {
		return starlark.NewBuiltin("to_equal", e.toEqual), nil
	}
	return nil, nil
}

func (e *expectation) toEqual(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var expected starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &expected); err != nil {
		return nil, err
	}
	ok, err := starlark.Equal(e.actual, expected)
	if err != nil {
		return nil, err
	}
	data := &evidence.ExpectData{
		Label:    e.label,
		Matcher:  "to_equal",
		Expected: toGo(expected),
		Actual:   toGo(e.actual),
		OK:       ok,
	}
	if !ok {
		data.Message = fmt.Sprintf("expected %s, got %s", expected.String(), e.actual.String())
	}
	stateOf(thread).rec.Emit(evidence.Expect, data)
	if !ok {
		return nil, &expectationFailed{label: e.label, message: data.Message}
	}
	return starlark.None, nil
}

// expectationFailed ends a phase when an expectation does not hold.
type expectationFailed struct {
	label, message string
}

func (f *expectationFailed) Error() string {
	return fmt.Sprintf("expectation %q failed: %s", f.label, f.message)
}

// toGo converts a Starlark value to a JSON-encodable Go value for evidence.
func toGo(v starlark.Value) any {
	switch v := v.(type) {
	case starlark.NoneType:
		return nil
	case starlark.Bool:
		return bool(v)
	case starlark.Int:
		if i, ok := v.Int64(); ok {
			return i
		}
		return v.String()
	case starlark.Float:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return v.String()
		}
		return f
	case starlark.String:
		return string(v)
	case starlark.Bytes:
		return string(v)
	case *starlark.Dict:
		out := make(map[string]any, v.Len())
		for _, item := range v.Items() {
			key, ok := item[0].(starlark.String)
			if !ok {
				out[item[0].String()] = toGo(item[1])
				continue
			}
			out[string(key)] = toGo(item[1])
		}
		return out
	case starlark.Iterable:
		out := []any{}
		iter := v.Iterate()
		defer iter.Done()
		var x starlark.Value
		for iter.Next(&x) {
			out = append(out, toGo(x))
		}
		return out
	}
	return v.String()
}
