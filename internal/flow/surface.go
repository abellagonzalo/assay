package flow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/redact"
	"github.com/abellagonzalo/assay/surface"
)

// DefaultCallTimeout is a call's timeout when neither the call, its
// binding nor defaults.timeouts.call sets one.
const DefaultCallTimeout = 30 * time.Second

// Surface is an opened surface a flow's phases can receive.
type Surface struct {
	Name     string
	Type     *surface.Type
	Config   any
	Instance surface.Instance
	// FlowInstance is the surface's state for the running flow, when its
	// Instance is a surface.FlowOpener; Flow.Run sets it.
	FlowInstance surface.FlowInstance
	// Timeout is the binding's call timeout, or defaults.timeouts.call, or
	// 0 for DefaultCallTimeout.
	Timeout time.Duration
	// Dropped, if set, says why the tunnel the surface goes through
	// dropped, waiting up to its argument for it to, or nil while it is
	// up. A transport failure of a call quotes it.
	Dropped func(wait time.Duration) error
}

// droppedWait is how long a call's transport failure waits for the
// surface's tunnel to say it dropped, which it may do just after.
const droppedWait = time.Second

// surfaceValue is a surface as flows see it: one attribute per primitive.
type surfaceValue struct{ s *Surface }

var _ starlark.HasAttrs = (*surfaceValue)(nil)

func (v *surfaceValue) String() string {
	return fmt.Sprintf("<surface %s (%s)>", v.s.Name, v.s.Type.Name)
}
func (v *surfaceValue) Type() string         { return v.s.Type.Name }
func (v *surfaceValue) Freeze()              {}
func (v *surfaceValue) Truth() starlark.Bool { return starlark.True }
func (v *surfaceValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", v.s.Type.Name)
}

func (v *surfaceValue) AttrNames() []string {
	var names []string
	for _, p := range v.s.Type.Primitives {
		names = append(names, p.Name)
	}
	slices.Sort(names)
	return names
}

func (v *surfaceValue) Attr(name string) (starlark.Value, error) {
	for i := range v.s.Type.Primitives {
		p := &v.s.Type.Primitives[i]
		if p.Name == name {
			return starlark.NewBuiltin(v.s.Name+"."+p.Name, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return v.call(thread, p, args, kwargs)
			}), nil
		}
	}
	return nil, nil
}

// callError ends a phase when a surface call fails under check=True, times
// out or cannot be made. surfaceFailed says the call failed in the system
// under test or on the way to it, a protocol or transport failure, which a
// poll attempt counts as a non-match.
type callError struct {
	verdict       evidence.Verdict
	kind          evidence.ErrorKind
	msg           string
	surfaceFailed bool
}

func (e *callError) Error() string { return e.msg }

// call runs one primitive call through the engine's pipeline: unpack the
// arguments, record call_started, call with the timeout, record
// call_finished and classify how the call went.
func (v *surfaceValue) call(thread *starlark.Thread, p *surface.Primitive, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	name := v.s.Name + "." + p.Name
	where := callerPos(thread).String()

	params := append(slices.Clone(p.Params),
		surface.Param{Name: "check", Kind: surface.Bool},
		surface.Param{Name: "timeout", Kind: surface.Duration},
		surface.Param{Name: "redact", Kind: surface.Any},
		titleParam)
	goArgs, err := unpack(name, params, len(p.Params), args, kwargs)
	if err != nil {
		return nil, err
	}
	check := true
	if c, ok := goArgs["check"].(bool); ok {
		check = c
	}
	timeout := DefaultCallTimeout
	if v.s.Timeout > 0 {
		timeout = v.s.Timeout
	}
	if d, ok := goArgs["timeout"].(time.Duration); ok {
		if d <= 0 {
			return nil, fmt.Errorf("%s: timeout must be positive, got %s", name, d)
		}
		timeout = d
	}
	redactArg := goArgs["redact"]
	keys, err := redactKeys(name, redactArg)
	if err != nil {
		return nil, err
	}
	delete(goArgs, "check")
	delete(goArgs, "timeout")
	delete(goArgs, "redact")
	title, titled := goArgs["title"].(string)
	delete(goArgs, "title")
	if p.Check != nil {
		if err := p.Check(v.s.Config); err != nil {
			return nil, &callError{verdict: evidence.VerdictError, kind: evidence.KindAuthor, msg: fmt.Sprintf("%s: %s cannot be used with this binding: %v", where, name, err)}
		}
	}

	st := stateOf(thread)
	timeout, cappedBy := st.capTimeout(timeout)
	recorded := map[string]any{"check": check, "timeout": timeout.String()}
	if keys != nil {
		recorded["redact"] = redactArg
	}
	if titled {
		recorded["title"] = title
	}
	for k, a := range goArgs {
		recorded[k] = toEvidence(a)
	}
	// The call's own redact= keys are sensitive in its evidence and in all
	// the flow writes after it, for the result can flow anywhere once it
	// is returned: into a poll attempt, an expectation, a log or another
	// call. A value under one of them, sent or obtained, is also
	// registered before the event that holds it is written, so evidence
	// that holds it under no sensitive key, such as a response that echoes
	// it, does not hold it either.
	st.rec.Redactor = st.rec.Redactor.With(keys)
	redactor := st.rec.Redactor
	registerUnder := func(v any) {
		for _, value := range redact.Under(keys, v) {
			redactor.Add(name, value)
		}
	}
	registerUnder(goArgs)
	seq := st.emitWorkWith(thread, redactor, evidence.CallStarted, &evidence.CallStartedData{
		Surface: v.s.Name, Type: v.s.Type.Name, Primitive: p.Name, Args: recorded,
	})
	st.noteCall(seq)

	start := time.Now()
	ctx, cancel := context.WithTimeout(st.ctx, timeout)
	defer cancel()
	c := surface.NewCall(ctx, v.s.Instance, goArgs, surface.Redaction{
		Register:  func(value string) { redactor.Add(name, value) },
		Sensitive: redactor.Sensitive,
	}).WithFlowInstance(v.s.FlowInstance)
	result, err := p.Func(c)
	var derived *Surface
	if err == nil && p.Derives {
		inst, ok := result.(surface.Instance)
		if !ok {
			err = fmt.Errorf("surface type %s: %s derives a surface but returned %T", v.s.Type.Name, p.Name, result)
		} else {
			// A derived surface keeps its parent's name, so its calls are
			// recorded under the same surface.
			d := *v.s
			d.Instance = inst
			derived = &d
			result = nil
		}
	}
	if err == nil && resultSize(result) > Backstop {
		result, err = nil, overBackstop(name)
	} else if serr := (*surface.Error)(nil); errors.As(err, &serr) && serr.Class == surface.ClassProtocol && resultSize(serr.Result) > Backstop {
		err = overBackstop(name)
	}
	// Only the call's own timeout firing is a call-scope timeout; the flow's
	// context ending is not, and is recorded as why it ended.
	stopped := st.ctx.Err() != nil
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded) && !stopped
	if timedOut && cappedBy != nil {
		st.noteCutShort(cappedBy)
	}
	if serr := (*surface.Error)(nil); v.s.Dropped != nil && !timedOut && !stopped && errors.As(err, &serr) && serr.Class == surface.ClassTransport {
		if why := v.s.Dropped(droppedWait); why != nil {
			err = surface.Transport(fmt.Errorf("%v; %w", err, why))
		}
	}

	finished := &evidence.CallFinishedData{Call: seq, Detail: c.Detail()}
	var serr *surface.Error
	switch {
	case err == nil:
		finished.Result = toEvidence(result)
	case timedOut:
		finished.Error = (&Timeout{Scope: ScopeCall, Limit: timeout}).Error()
	case stopped:
		finished.Error = StopReason(st.ctx)
	case errors.As(err, &serr) && serr.Class == surface.ClassProtocol:
		finished.Result = toEvidence(serr.Result)
		finished.Error = serr.Error()
	default:
		finished.Error = err.Error()
	}
	registerUnder(finished)
	finishedSeq := st.rec.FinishWith(redactor, evidence.CallFinished, start, finished)

	switch {
	case derived != nil:
		return &surfaceValue{s: derived}, nil
	case err == nil:
		return st.noteResult(seq, toStarlark(result)), nil
	case timedOut:
		return nil, &callError{verdict: evidence.VerdictError, kind: evidence.KindEnvironment, msg: fmt.Sprintf("%s: %s: %s", where, name, &Timeout{Scope: ScopeCall, Limit: timeout}), surfaceFailed: true}
	case stopped:
		return nil, &callError{verdict: evidence.VerdictError, kind: evidence.KindEnvironment, msg: fmt.Sprintf("%s: %s: %s", where, name, StopReason(st.ctx))}
	}
	if !errors.As(err, &serr) {
		st.unclassified(v.s.Type.Name, name, finishedSeq, err, redactor)
	}
	out, err := classifyCall(where, name, err, check, redactor)
	if err != nil {
		return nil, err
	}
	return st.noteResult(seq, out), nil
}

// unclassified records, once per primitive and flow, a finding for a surface
// type whose primitive returned an error that is none of surface's classes.
// The engine treats it as a transport failure, but the surface type should
// classify its errors, so a human is told which one to fix. seq is the
// call_finished event that holds the error.
func (st *state) unclassified(typeName, primitive string, seq int64, err error, redactor *redact.Redactor) {
	key := typeName + "/" + primitive
	if st.unclassifiedSeen[key] {
		return
	}
	if st.unclassifiedSeen == nil {
		st.unclassifiedSeen = map[string]bool{}
	}
	st.unclassifiedSeen[key] = true
	msg := fmt.Sprintf("surface type %s: %s returned an unclassified error, treated as a transport failure (call e%d): %v; the surface type should return surface.Protocol, Transport, AuthorError or CapExceeded", typeName, primitive, seq, err)
	f := evidence.FindingData{Message: st.rec.Redactor.String(redactor.Keys(msg))}
	st.rec.Emit(evidence.Finding, &f)
	st.findings = append(st.findings, f)
}

// redactKeys gives the keys of a call's redact=, which must be a list of
// strings, or nil when it was not given.
func redactKeys(name string, arg any) ([]string, error) {
	if arg == nil {
		return nil, nil
	}
	bad := fmt.Errorf("%s: %s, got %s", name, redactWants, kindOf(arg))
	list, ok := arg.([]any)
	if !ok {
		return nil, bad
	}
	keys := make([]string, 0, len(list))
	for _, k := range list {
		s, ok := k.(string)
		if !ok {
			return nil, fmt.Errorf("%s: %s, but it holds %s", name, redactWants, kindOf(k))
		}
		keys = append(keys, s)
	}
	return keys, nil
}

// kindOf names the kind of an argument's Go value, as flows know it.
func kindOf(v any) string {
	kinds := map[reflect.Type]surface.Kind{
		reflect.TypeFor[string](): surface.String, reflect.TypeFor[int64](): surface.Int,
		reflect.TypeFor[float64](): surface.Float, reflect.TypeFor[bool](): surface.Bool,
		reflect.TypeFor[[]byte](): surface.Bytes, reflect.TypeFor[[]any](): surface.List,
		reflect.TypeFor[map[string]any](): surface.Map, reflect.TypeFor[time.Duration](): surface.Duration,
	}
	if k, ok := kinds[reflect.TypeOf(v)]; ok {
		return kindNames(k)
	}
	return fmt.Sprintf("%T", v)
}

// Backstop is the most a call's result may hold, summed over its text
// and bytes, whatever caps its surface type has of its own. A result over
// it is an error, never truncated.
const Backstop = 32 << 20

func overBackstop(name string) error {
	return surface.CapExceeded(fmt.Sprintf("%s: the result is over the engine's %d MiB backstop", name, Backstop>>20),
		"narrow what the call returns, e.g. select fewer rows or ask for less output")
}

// resultSize sums the lengths of the text and bytes in a result.
func resultSize(v any) int {
	switch v := v.(type) {
	case string:
		return len(v)
	case []byte:
		return len(v)
	case surface.Value:
		return resultSize(v.Fields)
	case map[string]any:
		n := 0
		for k, x := range v {
			n += len(k) + resultSize(x)
		}
		return n
	case []any:
		n := 0
		for _, x := range v {
			n += resultSize(x)
		}
		return n
	}
	return 0
}

// classifyCall maps a failed call's error to what the flow sees: the result,
// under check=False for a protocol error, or an error that ends the phase.
func classifyCall(where, name string, err error, check bool, redactor *redact.Redactor) (starlark.Value, error) {
	// The error can quote the call's result, and becomes evidence beyond
	// its call_finished, such as a reason or a poll attempt's failure, which
	// the run's redactor writes. So the value under one of the call's own
	// redact= keys is masked here, as in its call_finished, also one too
	// short to be a registered value.
	failed := func(verdict evidence.Verdict, kind evidence.ErrorKind, cause any, surfaceFailed bool) error {
		msg := redactor.Keys(fmt.Sprintf("%s: %s: %v", where, name, cause))
		return &callError{verdict: verdict, kind: kind, msg: msg, surfaceFailed: surfaceFailed}
	}
	var serr *surface.Error
	if !errors.As(err, &serr) {
		// An unclassified error is treated as a transport failure.
		return nil, failed(evidence.VerdictError, evidence.KindEnvironment, err, true)
	}
	switch serr.Class {
	case surface.ClassProtocol:
		if !check {
			return toStarlark(serr.Result), nil
		}
		return nil, failed(evidence.VerdictFail, "", serr.Error(), true)
	case surface.ClassAuthor:
		return nil, failed(evidence.VerdictError, evidence.KindAuthor, serr.Error(), false)
	default:
		return nil, failed(evidence.VerdictError, evidence.KindEnvironment, serr.Error(), true)
	}
}

// objectValue is a result object, such as a CommandResult, as flows see
// it. made is the call that returned it, when that call can be cited as
// producing a value: what its methods return is added to it.
type objectValue struct {
	v    surface.Value
	made *produced
}

var _ starlark.HasAttrs = (*objectValue)(nil)

func (o *objectValue) String() string {
	return fmt.Sprintf("%s(%s)", o.v.Object.Name, starlarkFields(o.v, false))
}
func (o *objectValue) Type() string         { return o.v.Object.Name }
func (o *objectValue) Freeze()              {}
func (o *objectValue) Truth() starlark.Bool { return starlark.True }
func (o *objectValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", o.v.Object.Name)
}

func (o *objectValue) AttrNames() []string {
	var names []string
	for _, f := range o.v.Object.Fields {
		names = append(names, f.Name)
	}
	for _, m := range o.v.Object.Methods {
		names = append(names, m.Name)
	}
	slices.Sort(names)
	return names
}

func (o *objectValue) Attr(name string) (starlark.Value, error) {
	for _, f := range o.v.Object.Fields {
		if f.Name == name {
			return o.made.adopt(toStarlark(o.v.Fields[name])), nil
		}
	}
	for i := range o.v.Object.Methods {
		m := &o.v.Object.Methods[i]
		if m.Name != name {
			continue
		}
		full := o.v.Object.Name + "." + m.Name
		return starlark.NewBuiltin(full, func(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			goArgs, err := unpack(full, m.Params, len(m.Params), args, kwargs)
			if err != nil {
				return nil, err
			}
			res, err := m.Func(o.v, goArgs)
			if err != nil {
				// The error can quote the result, so it is masked under the
				// keys of the calls the flow has made, the one that returned
				// the result among them.
				return classifyCall(callerPos(thread).String(), full, err, true, stateOf(thread).rec.Redactor)
			}
			return o.made.add(toStarlark(res)), nil
		}), nil
	}
	return nil, nil
}

// starlarkFields gives v's fields as name=value pairs, without its
// Verbose fields when brief is set.
func starlarkFields(v surface.Value, brief bool) string {
	var out []string
	for _, f := range v.Object.Fields {
		if brief && f.Verbose {
			continue
		}
		out = append(out, f.Name+"="+toStarlark(v.Fields[f.Name]).String())
	}
	return strings.Join(out, ", ")
}
