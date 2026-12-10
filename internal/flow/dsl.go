package flow

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	starlarktime "go.starlark.net/lib/time"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
)

// predeclared holds the globals every flow sees besides the Starlark
// universe.
var predeclared = starlark.StringDict{
	"expect":   starlark.NewBuiltin("expect", expectBuiltin),
	"struct":   starlark.NewBuiltin("struct", starlarkstruct.Make),
	"fail":     starlark.NewBuiltin("fail", failBuiltin),
	"poll":     starlark.NewBuiltin("poll", pollBuiltin),
	"flow":     starlark.NewBuiltin(headerName, headerBuiltin),
	"resource": starlark.NewBuiltin("resource", resourceBuiltin),
	"time":     timeModule(),
}

// timeModule is Starlark's time module without time.now: a flow reads the
// clock only through ctx.now(), which records what it read.
func timeModule() *starlarkstruct.Module {
	members := starlark.StringDict{}
	for name, v := range starlarktime.Module.Members {
		if name != "now" {
			members[name] = v
		}
	}
	return &starlarkstruct.Module{Name: "time", Members: members}
}

// notInPoll refuses fn, which must not run inside a poll callback: there,
// until= is a bool predicate, and expect comes after poll returns.
func notInPoll(thread *starlark.Thread, fn string) error {
	if len(stateOf(thread).polls) > 0 {
		return fmt.Errorf("%s cannot be called inside a poll callback; make until= return a bool and call expect, ctx.step or ctx.defer after poll returns", fn)
	}
	return nil
}

// failBuiltin is Starlark's fail, but ends the flow with an environment
// error: a flow calls it when it cannot go on, not when the system
// misbehaved, which is what expect is for.
func failBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	// Check fail's own arguments first, so that misusing fail stays an
	// author error; Starlark's fail reads sep itself.
	var sep string
	if err := starlark.UnpackArgs(b.Name(), nil, kwargs, "sep?", &sep); err != nil {
		return nil, err
	}
	_, err := starlark.Universe["fail"].(*starlark.Builtin).CallInternal(thread, args, kwargs)
	where := callerPos(thread).String()
	return nil, &callError{verdict: evidence.VerdictError, kind: evidence.KindEnvironment, msg: fmt.Sprintf("%s: %v", where, err)}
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
func (c *ctxValue) AttrNames() []string {
	return []string{"defer", "log", "now", "random", "redact", "run_id", "secret", "step", "uid"}
}

func (c *ctxValue) Attr(name string) (starlark.Value, error) {
	switch name {
	case "step":
		return starlark.NewBuiltin("ctx.step", c.step), nil
	case "log":
		return starlark.NewBuiltin("ctx.log", c.log), nil
	case "defer":
		return starlark.NewBuiltin("ctx.defer", c.deferBuiltin), nil
	case "run_id":
		return starlark.String(c.st.identity.runID), nil
	case "uid":
		return starlark.NewBuiltin("ctx.uid", c.uid), nil
	case "random":
		return &randomValue{rng: c.st.identity.rng}, nil
	case "now":
		return starlark.NewBuiltin("ctx.now", c.now), nil
	case "secret":
		return starlark.NewBuiltin("ctx.secret", c.secret), nil
	case "redact":
		return starlark.NewBuiltin("ctx.redact", c.redact), nil
	}
	return nil, nil
}

// secret gives the value of a declared secret the flow names with a
// literal, as a plain string.
func (c *ctxValue) secret(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "name", &name); err != nil {
		return nil, err
	}
	v, ok := c.st.secrets[name]
	if !ok {
		// The static check lets through only literal, declared names, which
		// pre-flight resolves; anything else is a name it never saw.
		return nil, fmt.Errorf("%s: secret %q was not resolved for this flow; name a declared secret with a string literal", b.Name(), name)
	}
	return starlark.String(v), nil
}

// redact registers a value the flow obtained at run time for redaction,
// and gives it back unchanged. Evidence recorded before the call is not
// rewritten, so the call that obtained the value has recorded it already:
// to keep a token a call returns out of that call's evidence too, give the
// call the key it comes under, as in api.post("/login", redact=["jwt"]).
// A value under redact.MinLen bytes is not redacted.
func (c *ctxValue) redact(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var value starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &value); err != nil {
		return nil, err
	}
	switch v := value.(type) {
	case starlark.String:
		c.st.rec.Redactor.Add(b.Name(), string(v))
	case starlark.Bytes:
		c.st.rec.Redactor.Add(b.Name(), string(v))
	default:
		return nil, fmt.Errorf("%s: want a string or bytes, got %s; pass the secret value itself, e.g. ctx.redact(resp.json()[\"token\"])", b.Name(), value.Type())
	}
	return value, nil
}

// log records a note, and optional data, in the current step. It never
// affects the verdict.
func (c *ctxValue) log(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	var data starlark.Value = starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "msg", &msg, "data?", &data); err != nil {
		return nil, err
	}
	c.st.emitWork(thread, evidence.Log, &evidence.LogData{Message: msg, Data: toGo(data)})
	return starlark.None, nil
}

// step closes the current step, if any, and opens a new one.
func (c *ctxValue) step(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var title string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &title); err != nil {
		return nil, err
	}
	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("%s: title must not be empty", b.Name())
	}
	if inHelper(thread) {
		return nil, fmt.Errorf("%s: a helper cannot open a step; the flow titles its steps, so call the helper from one", b.Name())
	}
	if err := notInPoll(thread, b.Name()); err != nil {
		return nil, err
	}
	if c.st.rec.Phase != verifyPhase {
		return nil, fmt.Errorf("%s: steps belong in verify; setup only prepares data", b.Name())
	}
	c.st.openStep(title, callerPos(thread))
	return starlark.None, nil
}

// expectBuiltin implements expect(actual, label).
func expectBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := notInPoll(thread, b.Name()); err != nil {
		return nil, err
	}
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
// value. not_ gives the same expectation negated.
type expectation struct {
	actual  starlark.Value
	label   string
	negated bool
}

func (e *expectation) String() string        { return fmt.Sprintf("<expectation %q>", e.label) }
func (e *expectation) Type() string          { return "expectation" }
func (e *expectation) Freeze()               {}
func (e *expectation) Truth() starlark.Bool  { return starlark.True }
func (e *expectation) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: expectation") }

func (e *expectation) AttrNames() []string {
	names := []string{"not_"}
	for name := range matchers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (e *expectation) Attr(name string) (starlark.Value, error) {
	if name == "not_" {
		if e.negated {
			return nil, fmt.Errorf("expectation %q is already negated; use .not_ once", e.label)
		}
		return &expectation{actual: e.actual, label: e.label, negated: true}, nil
	}
	m, ok := matchers[name]
	if !ok {
		return nil, nil
	}
	return starlark.NewBuiltin(name, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var expected starlark.Value
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &expected); err != nil {
			return nil, err
		}
		return e.judge(thread, name, m, expected)
	}), nil
}

// judgement is how a matcher judged a value: whether it matched and, for
// each way the expectation can fail, what to say.
type judgement struct {
	matched bool
	// failed explains why a match failed; negatedFailed explains why a
	// negated expectation failed, i.e. why the value matched.
	failed, negatedFailed string
	paths                 []string
	pathsOmitted          int
}

// matcher judges actual against expected. An error means the matcher was
// misused: an author error, not a failed expectation.
type matcher func(actual, expected starlark.Value) (judgement, error)

var matchers = map[string]matcher{
	"to_equal":       toEqual,
	"to_contain":     toContain,
	"to_match":       toMatch,
	"to_be_at_least": bound(syntax.GE, "at least", "less than"),
	"to_be_at_most":  bound(syntax.LE, "at most", "more than"),
}

// Matchers gives the names of the matchers an expectation offers, sorted.
func Matchers() []string {
	return slices.Sorted(maps.Keys(matchers))
}

// judge runs a matcher, records the expect event and ends the phase when
// the expectation does not hold.
func (e *expectation) judge(thread *starlark.Thread, name string, m matcher, expected starlark.Value) (starlark.Value, error) {
	v, err := m(e.actual, expected)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	ok := v.matched != e.negated
	data := &evidence.ExpectData{
		Label:    e.label,
		Matcher:  name,
		Negated:  e.negated,
		Expected: toGo(expected),
		Actual:   toGo(e.actual),
		OK:       ok,
	}
	pos := callerPos(thread)
	data.File, data.Line, data.Col = pos.Filename(), pos.Line, pos.Col
	data.Stack = stack(thread)
	st := stateOf(thread)
	if ok {
		st.emitWork(thread, evidence.Expect, data)
		return starlark.None, nil
	}
	if e.negated {
		data.Message = v.negatedFailed
	} else {
		data.Message, data.Paths, data.PathsOmitted = v.failed, v.paths, v.pathsOmitted
	}
	// Only a failed expect cites its producing call, and it ends the
	// phase, so the search does not run once per judged row.
	data.Call = st.producer(e.actual)
	st.emitWork(thread, evidence.Expect, data)
	return nil, &expectationFailed{label: e.label, message: data.Message}
}

// stack gives the Starlark call stack of the builtin running on thread,
// innermost frame first, each as file:line:col in function.
func stack(thread *starlark.Thread) []string {
	var out []string
	for i := 1; i < thread.CallStackDepth(); i++ {
		f := thread.CallFrame(i)
		out = append(out, fmt.Sprintf("%s:%d:%d in %s", f.Pos.Filename(), f.Pos.Line, f.Pos.Col, f.Name))
	}
	return out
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
	case starlarktime.Time:
		return time.Time(v).Format(time.RFC3339Nano)
	case *starlarkstruct.Struct:
		out := make(map[string]any, len(v.AttrNames()))
		for _, name := range v.AttrNames() {
			field, _ := v.Attr(name)
			out[name] = toGo(field)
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
