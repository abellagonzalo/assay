package flow

import (
	"errors"
	"fmt"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// The poll defaults: how long a poll may wait, and how long it waits
// between attempts.
const (
	defaultPollTimeout  = 30 * time.Second
	defaultPollInterval = time.Second
)

// durationArg unpacks a duration given as a number of seconds (int or
// float), a duration string such as "5s" or a time.duration. Starlark's
// own unpacking rejects ints where it wants floats.
type durationArg time.Duration

var _ starlark.Unpacker = (*durationArg)(nil)

func (d *durationArg) Unpack(v starlark.Value) error {
	g, err := convert(v, surface.Duration)
	if err != nil {
		return err
	}
	if g.(time.Duration) <= 0 {
		return fmt.Errorf("must be positive, got %s", g)
	}
	*d = durationArg(g.(time.Duration))
	return nil
}

// pollBuiltin implements poll(fn, until=pred, timeout=, interval=, check=):
// it calls fn until pred judges what fn returned true, waiting interval
// between attempts, for at most timeout. Each attempt is recorded as an
// expect event carrying its number.
//
// A protocol or transport failure inside fn is a non-match. A poll that
// runs out ends the flow with fail, citing its last attempt; with
// check=False it returns struct(matched, value, attempts) instead, as it
// does when it matches.
func pollBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn, until starlark.Callable
	timeout, interval := durationArg(defaultPollTimeout), durationArg(defaultPollInterval)
	check := true
	if err := starlark.UnpackArgs(b.Name(), args, kwargs,
		"fn", &fn, "until", &until, "timeout?", &timeout, "interval?", &interval, "check?", &check); err != nil {
		return nil, fmt.Errorf("%w (usage: poll(fn, until = pred, timeout = \"30s\", interval = \"1s\"))", err)
	}
	p := &poll{fn: fn, until: until, timeout: time.Duration(timeout), interval: time.Duration(interval), check: check}
	return p.run(thread)
}

type poll struct {
	fn, until         starlark.Callable
	timeout, interval time.Duration
	check             bool
}

// attempt is how one attempt went: what fn returned, or how it failed,
// and whether until matched it.
type attempt struct {
	value   starlark.Value
	failure string
	matched bool
}

func (p *poll) run(thread *starlark.Thread) (starlark.Value, error) {
	st := stateOf(thread)
	where := callerPos(thread)
	seq := st.emitWork(thread, evidence.PollStarted, &evidence.PollStartedData{
		Timeout: p.timeout.String(), Interval: p.interval.String(), Check: p.check,
	})
	start := time.Now()
	finished := &evidence.PollFinishedData{Poll: seq}
	finish := func(outcome evidence.PollOutcome) {
		finished.Outcome = outcome
		st.rec.Finish(evidence.PollFinished, start, finished)
	}

	outer := st.rec.Attempt
	st.inPoll++
	defer func() {
		st.inPoll--
		st.rec.Attempt = outer
	}()
	for n := 1; ; n++ {
		st.rec.Attempt = n
		a, err := p.attempt(thread)
		if err != nil {
			st.rec.Attempt = outer
			if st.ctx.Err() != nil {
				finished.Error = StopReason(st.ctx)
			} else {
				_, finished.Error, _ = classify(err)
			}
			finish(evidence.PollError)
			return nil, err
		}
		last := a.matched || time.Since(start)+p.interval > p.timeout
		p.record(thread, st, a, last)
		st.rec.Attempt = outer
		finished.Attempts, finished.Value = n, toGo(a.value)

		if a.matched {
			finish(evidence.PollMatched)
			return p.result(a, n), nil
		}
		if last {
			finish(evidence.PollExhausted)
			if !p.check {
				return p.result(a, n), nil
			}
			return nil, &callError{verdict: evidence.VerdictFail, msg: fmt.Sprintf(
				"%s: poll exhausted: no match in %d attempts within %s; the last attempt %s",
				where, n, p.timeout, a.describe())}
		}
		select {
		case <-st.ctx.Done():
			finished.Error = StopReason(st.ctx)
			finish(evidence.PollError)
			return nil, &callError{verdict: evidence.VerdictError, kind: evidence.KindEnvironment, msg: fmt.Sprintf("%s: poll stopped after %d attempts: %s", where, n, finished.Error)}
		case <-time.After(p.interval):
		}
	}
}

// attempt calls fn and judges its value with until. A protocol or
// transport failure in fn is a non-match; any other error, or the flow's
// context ending during the attempt, ends the poll.
func (p *poll) attempt(thread *starlark.Thread) (attempt, error) {
	v, err := starlark.Call(thread, p.fn, nil, nil)
	if err != nil {
		var call *callError
		if errors.As(err, &call) && call.surfaceFailed && stateOf(thread).ctx.Err() == nil {
			return attempt{value: starlark.None, failure: call.msg}, nil
		}
		return attempt{}, err
	}
	r, err := starlark.Call(thread, p.until, starlark.Tuple{v}, nil)
	if err != nil {
		return attempt{}, err
	}
	matched, ok := r.(starlark.Bool)
	if !ok {
		return attempt{}, fmt.Errorf("poll: until must return a bool, got %s; write the check as a predicate and call expect after poll returns", r.Type())
	}
	return attempt{value: v, matched: bool(matched)}, nil
}

// record emits the expect event for attempt a. Its judgement is the
// flow's failure only when it is the last attempt of a poll with
// check=True.
func (p *poll) record(thread *starlark.Thread, st *state, a attempt, last bool) {
	data := &evidence.ExpectData{
		Label:   "poll until " + p.until.Name(),
		Matcher: "until",
		Actual:  toGo(a.value),
		OK:      a.matched,
	}
	if !a.matched {
		data.Message = a.describe()
		if !last || !p.check {
			notFinal := false
			data.Final = &notFinal
		}
	}
	st.emitWork(thread, evidence.Expect, data)
}

// describe says how a non-matching attempt went.
func (a attempt) describe() string {
	if a.failure != "" {
		return "failed: " + a.failure
	}
	return "returned " + a.value.String() + ", which until did not match"
}

// result gives what poll returns: the value that matched or, with
// check=False, struct(matched, value, attempts).
func (p *poll) result(a attempt, attempts int) starlark.Value {
	if p.check {
		return a.value
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"matched":  starlark.Bool(a.matched),
		"value":    a.value,
		"attempts": starlark.MakeInt(attempts),
	})
}
