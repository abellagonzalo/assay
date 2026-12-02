package flow

import (
	"fmt"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
)

// deferred is one cleanup a flow registered with ctx.defer.
type deferred struct {
	fn     starlark.Callable
	args   starlark.Tuple
	kwargs []starlark.Tuple
	// seq is the seq of its defer_registered event.
	seq int64
	// recorded is its defer_registered payload, and site where ctx.defer
	// was called.
	recorded *evidence.DeferRegisteredData
	site     syntax.Position
}

// deferBuiltin implements ctx.defer(fn, *args, **kwargs): it pushes a
// cleanup onto the flow's stack and records it.
func (c *ctxValue) deferBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%s: missing the function to call (usage: ctx.defer(fn, *args, **kwargs))", b.Name())
	}
	fn, ok := args[0].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not callable", b.Name(), args[0].Type())
	}
	if err := notInPoll(thread, b.Name()); err != nil {
		return nil, err
	}
	if c.st.inCleanup {
		return nil, fmt.Errorf("%s: a cleanup cannot register cleanups", b.Name())
	}
	data := &evidence.DeferRegisteredData{Name: fn.Name(), File: c.st.file}
	d := deferred{fn: fn, args: args[1:], kwargs: kwargs, recorded: data}
	goArgs := make([]any, 0, len(d.args))
	for _, a := range d.args {
		goArgs = append(goArgs, toGo(a))
	}
	data.Args = goArgs
	if len(kwargs) > 0 {
		goKwargs := make(map[string]any, len(kwargs))
		for _, kv := range kwargs {
			goKwargs[string(kv[0].(starlark.String))] = toGo(kv[1])
		}
		data.Kwargs = goKwargs
	}
	d.site = callerPos(thread)
	// A helper's defer is recorded against the helper's file.
	if f := d.site.Filename(); f != "" {
		data.File = f
	}
	data.Line, data.Col = d.site.Line, d.site.Col
	d.seq = c.st.emitWork(thread, evidence.DeferRegistered, data)
	c.st.cleanups = append(c.st.cleanups, d)
	return starlark.None, nil
}

// runCleanups runs the flow's cleanups, last registered first, records how
// each went and gives a finding for each that did not succeed. They share
// st.ctx, the grace budget: one it cuts short did not finish, and those
// after it do not run. Each runs on a fresh thread, so that a flow that used up its execution budget can
// still be cleaned up; a failing cleanup does not stop the others.
// Cleanups run after the phases, so their events carry no phase.
func (fl *Flow) runCleanups(st *state) []evidence.FindingData {
	st.inCleanup = true
	defer func() { st.inCleanup = false }()
	var findings []evidence.FindingData
	for i := len(st.cleanups) - 1; i >= 0; i-- {
		d := st.cleanups[i]
		st.cleanupSite = d.site
		start := time.Now()
		res := &evidence.CleanupFinishedData{Defer: d.seq, Outcome: evidence.CleanupOK}
		if st.ctx.Err() != nil {
			res.Outcome, res.Error = evidence.CleanupNotRun, StopReason(st.ctx)
		} else {
			thread, release := fl.thread(st)
			if _, err := starlark.Call(thread, d.fn, d.args, d.kwargs); err != nil {
				if st.ctx.Err() != nil {
					res.Outcome, res.Error = evidence.CleanupNotFinished, StopReason(st.ctx)
				} else {
					_, reason, _ := classify(err)
					res.Outcome, res.Error = evidence.CleanupFailed, reason
				}
			}
			release()
		}
		seq := st.rec.Finish(evidence.CleanupFinished, start, res)
		if res.Outcome != evidence.CleanupOK {
			findings = append(findings, st.recordFinding(d, seq, res))
		}
	}
	return findings
}

// recordFinding records and gives the finding for cleanup d, which
// failed as its cleanup_finished event, seq, records in res.
func (st *state) recordFinding(d deferred, seq int64, res *evidence.CleanupFinishedData) evidence.FindingData {
	f := evidence.FindingData{
		Message:   fmt.Sprintf("cleanup `%s` %s: %s", d.call(), outcomeVerbs[res.Outcome], res.Error),
		Defer:     d.seq,
		Cleanup:   seq,
		Outcome:   res.Outcome,
		Leftovers: leftovers(st.identity.minted, d.recorded),
	}
	st.rec.Emit(evidence.Finding, &f)
	return f
}

// outcomeVerbs say, in a finding, how a cleanup that did not succeed went.
var outcomeVerbs = map[evidence.CleanupOutcome]string{
	evidence.CleanupFailed:      "failed",
	evidence.CleanupNotFinished: "did not finish",
	evidence.CleanupNotRun:      "did not run",
}

// call renders the cleanup as the call it makes, e.g.
// delete_customer("cust-…-2", hard = True).
func (d deferred) call() string {
	var args []string
	for _, a := range d.args {
		args = append(args, a.String())
	}
	for _, kv := range d.kwargs {
		args = append(args, fmt.Sprintf("%s = %s", kv[0].(starlark.String).GoString(), kv[1].String()))
	}
	return d.fn.Name() + "(" + strings.Join(args, ", ") + ")"
}

// leftovers gives, in minting order, the uids in minted that appear in a
// cleanup's recorded arguments, inside any string there. A uid ends in its
// counter, so one followed by a digit is part of a longer uid, not itself.
func leftovers(minted []string, d *evidence.DeferRegisteredData) []string {
	var texts []string
	var collect func(v any)
	collect = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
		case []any:
			for _, x := range v {
				collect(x)
			}
		case map[string]any:
			for k, x := range v {
				texts = append(texts, k)
				collect(x)
			}
		}
	}
	collect(d.Args)
	collect(d.Kwargs)

	var out []string
	for _, uid := range minted {
		for _, text := range texts {
			if containsUID(text, uid) {
				out = append(out, uid)
				break
			}
		}
	}
	return out
}

// containsUID says whether uid occurs in text other than as the start of a
// longer uid.
func containsUID(text, uid string) bool {
	for i := strings.Index(text, uid); i >= 0; {
		end := i + len(uid)
		if end == len(text) || text[end] < '0' || text[end] > '9' {
			return true
		}
		j := strings.Index(text[i+1:], uid)
		if j < 0 {
			return false
		}
		i += 1 + j
	}
	return false
}
