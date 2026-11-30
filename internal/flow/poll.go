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

// maxShort is how many characters of a value its short form keeps.
const maxShort = 200

// shortForm gives a value as poll messages and evidence show it: its
// Starlark form, without a result object's Verbose fields (such as an HTTP
// response's headers and raw body), cut to maxShort characters.
func shortForm(v starlark.Value) string {
	s := v.String()
	if o, ok := v.(*objectValue); ok {
		s = o.v.Object.Name + "(" + starlarkFields(o.v, true) + ")"
	}
	if r := []rune(s); len(r) > maxShort {
		return string(r[:maxShort]) + "…"
	}
	return s
}

// The poll defaults: how long a poll may wait, and how long it waits
// between attempts.
const (
	defaultPollTimeout  = 30 * time.Second
	defaultPollInterval = time.Second
)

// minAttempt is the least time left a poll starts an attempt with, so its
// calls never start with only the 1ms floor; the calls inside a poll get
// its remaining time in whole milliseconds. A slow call's last attempt can
// still be cut short by the poll's end; an exhausted poll does not cite it.
const minAttempt = 10 * time.Millisecond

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
// between attempts, for at most timeout. Each attempt is recorded as a
// poll_attempt event; the events made during it carry its number. The
// surface calls fn makes run with at most the poll's remaining time, and
// the poll starts an attempt only with at least minAttempt left.
//
// A protocol or transport failure inside fn is a non-match. A poll that
// runs out ends the flow with fail, citing its last attempt that its own
// end did not cut short (or its last attempt, if every one was); with
// check=False it returns struct(matched, value, attempts) instead, value
// being that same attempt's, as it does, with the matching value, when it
// matches.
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
	n        int
	value    starlark.Value
	failure  string
	matched  bool
	cutShort bool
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

	active := &activePoll{seq: seq, start: start, ends: start.Add(p.timeout)}
	if n := len(st.polls); n > 0 && st.polls[n-1].ends.Before(active.ends) {
		active.ends = st.polls[n-1].ends
	}
	outer := st.rec.Attempt
	st.polls = append(st.polls, active)
	defer func() {
		st.polls = st.polls[:len(st.polls)-1]
		st.rec.Attempt = outer
	}()
	var cited attempt // the last attempt not cut short by the poll's end
	for n := 1; ; n++ {
		st.rec.Attempt = n
		active.calls, active.cutShort = nil, false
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
		a.n, a.cutShort = n, active.cutShort
		active.record(st, a)
		st.rec.Attempt = outer
		if !a.cutShort || cited.n == 0 || cited.cutShort {
			cited = a
		}
		finished.Attempts, finished.Value = n, cited.short()

		if a.matched {
			finish(evidence.PollMatched)
			return p.result(a, n), nil
		}
		if time.Now().Add(p.interval + minAttempt).After(active.ends) {
			finish(evidence.PollExhausted)
			if !p.check {
				return p.result(cited, n), nil
			}
			which := "the last attempt"
			if cited.n != n {
				which = fmt.Sprintf("attempt %d was cut short by the poll's end, and attempt %d", n, cited.n)
			}
			return nil, &callError{verdict: evidence.VerdictFail, msg: fmt.Sprintf(
				"%s: poll exhausted: no match in %d attempts within %s; %s %s",
				where, n, p.timeout, which, cited.describe())}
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

// record emits the poll_attempt event for a, and the calls it made.
func (p *activePoll) record(st *state, a attempt) {
	st.rec.Emit(evidence.PollAttempt, &evidence.PollAttemptData{
		Poll:      p.seq,
		Attempt:   a.n,
		ElapsedMS: time.Since(p.start).Milliseconds(),
		Matched:   a.matched,
		Value:     a.short(),
		Failure:   a.failure,
		Calls:     append([]int64{}, p.calls...),
	})
}

// short gives the short form of what the attempt's fn returned, or "" when
// it failed.
func (a attempt) short() string {
	if a.failure != "" {
		return ""
	}
	return shortForm(a.value)
}

// describe says how a non-matching attempt went.
func (a attempt) describe() string {
	if a.failure != "" {
		return "failed: " + a.failure
	}
	return "returned " + a.short() + ", which until did not match"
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
