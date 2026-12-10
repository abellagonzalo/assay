package report

import (
	"fmt"
	"strings"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flowdoc"
	"github.com/abellagonzalo/assay/internal/leftover"
)

// index is a run's evidence arranged for rendering: the run's own events,
// and the events of each flow in order.
type index struct {
	run    *evidence.Run
	events map[int64]evidence.Event

	started       *evidence.Event
	finished      *evidence.Event
	problems      []evidence.Event
	findingEvents []evidence.Event
	flows         []*flowEvents

	// minted are the uids each flow minted, in order; defers are the
	// defer_registered events, and cleaned the seqs of those a
	// cleanup_finished gives the outcome of.
	minted  map[string][]string
	defers  []evidence.Event
	cleaned map[int64]bool
}

// flowEvents are the events of one flow, in order.
type flowEvents struct {
	id       string
	started  *evidence.Event
	finished *evidence.Event
	events   []evidence.Event
}

// description gives the flow's docstring, or "" when it has none.
func (f *flowEvents) description() string {
	if f.started == nil {
		return ""
	}
	return f.started.Payload.(*evidence.FlowStartedData).Description
}

// doc gives the flow's docstring, parsed.
func (f *flowEvents) doc() flowdoc.Doc {
	d, _ := flowdoc.Parse(f.description())
	return d
}

// setupRecords gives the uid and clock events of the flow's setup, in
// order: the test data the engine recorded there.
func (f *flowEvents) setupRecords() []evidence.Event {
	var out []evidence.Event
	for _, e := range f.events {
		if e.Phase == "setup" && (e.Type == evidence.UID || e.Type == evidence.Clock) {
			out = append(out, e)
		}
	}
	return out
}

// verdict gives the flow's verdict, or "" when it did not finish.
func (f *flowEvents) verdict() evidence.Verdict {
	if f.finished == nil {
		return ""
	}
	return f.finished.Payload.(*evidence.FlowFinishedData).Verdict
}

func newIndex(run *evidence.Run) *index {
	x := &index{run: run, events: map[int64]evidence.Event{}, minted: map[string][]string{}, cleaned: map[int64]bool{}}
	events := run.Events
	byID := map[string]*flowEvents{}
	for i := range events {
		e := events[i]
		x.events[e.Seq] = e
		switch e.Type {
		case evidence.RunStarted:
			x.started = &events[i]
			continue
		case evidence.RunFinished:
			x.finished = &events[i]
			continue
		case evidence.PreflightProblem:
			x.problems = append(x.problems, e)
			continue
		case evidence.Finding:
			x.findingEvents = append(x.findingEvents, e)
		case evidence.DeferRegistered:
			x.defers = append(x.defers, e)
		}
		switch d := e.Payload.(type) {
		case *evidence.UIDData:
			x.minted[e.Flow] = append(x.minted[e.Flow], d.UID)
		case *evidence.CleanupFinishedData:
			x.cleaned[d.Defer] = true
		}
		if e.Flow == "" {
			continue
		}
		f := byID[e.Flow]
		if f == nil {
			f = &flowEvents{id: e.Flow}
			byID[e.Flow] = f
			x.flows = append(x.flows, f)
		}
		switch e.Type {
		case evidence.FlowStarted:
			f.started = &events[i]
		case evidence.FlowFinished:
			f.finished = &events[i]
		default:
			f.events = append(f.events, e)
		}
	}
	return x
}

// preflightFailed says the run ended with a failed pre-flight.
func (x *index) preflightFailed() bool {
	return x.finished != nil && x.finished.Payload.(*evidence.RunFinishedData).Outcome == evidence.OutcomePreflightFailed
}

// unstarted gives the flows run_started names that have no events: those
// a failed pre-flight skipped, or an incomplete run never got to.
func (x *index) unstarted() []string {
	if x.started == nil || (x.finished != nil && !x.preflightFailed()) {
		return nil
	}
	listed := map[string]bool{}
	for _, f := range x.flows {
		listed[f.id] = true
	}
	var ids []string
	for _, id := range x.started.Payload.(*evidence.RunStartedData).Flows {
		if !listed[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// unrecorded gives, in an incomplete run, the defer_registered events of
// the cleanups with no recorded outcome: those the run never got to, or
// was running when its process died. What they were to undo may remain.
func (x *index) unrecorded() []evidence.Event {
	if x.finished != nil {
		return nil
	}
	var out []evidence.Event
	for _, e := range x.defers {
		if !x.cleaned[e.Seq] {
			out = append(out, e)
		}
	}
	return out
}

// noOutcome says why an unrecorded cleanup is a finding.
const noOutcome = "the evidence holds no cleanup_finished for it"

// unrecordedLeftovers gives the leftovers of the unrecorded cleanup
// registered by e: the uids its flow minted that its arguments hold.
func (x *index) unrecordedLeftovers(e evidence.Event) []string {
	dr := e.Payload.(*evidence.DeferRegisteredData)
	return leftover.Find(x.minted[e.Flow], x.value(dr.Args), x.value(dr.Kwargs))
}

// location gives where a problem is, file:line:col, as far as it is known,
// or "" when it names no file.
func location(pd *evidence.ProblemData) string {
	loc := pd.File
	if loc != "" && pd.Line > 0 {
		loc += fmt.Sprintf(":%d", pd.Line)
		if pd.Col > 0 {
			loc += fmt.Sprintf(":%d", pd.Col)
		}
	}
	return loc
}

// value gives v, or the list or dict an artifact v refers to when it can
// be read; otherwise v as it is.
func (x *index) value(v any) any {
	if a, ok := v.(evidence.Artifact); ok && a.JSON {
		if read, err := x.run.ReadValue(a); err == nil {
			return read
		}
	}
	return v
}

// cause gives the event that ended a flow that did not pass: its last
// failed expectation, failed call, problem or unmatched poll.
func (x *index) cause(f *flowEvents) *evidence.Event {
	var out *evidence.Event
	for i, e := range f.events {
		if e.Phase == "" || e.Attempt > 0 {
			continue
		}
		failed := false
		switch d := e.Payload.(type) {
		case *evidence.ExpectData:
			failed = !d.OK
		case *evidence.CallFinishedData:
			failed = d.Error != ""
		case *evidence.ProblemData:
			failed = d.Severity == evidence.SeverityError
		case *evidence.PollFinishedData:
			failed = d.Outcome != evidence.PollMatched
		}
		if failed {
			out = &f.events[i]
		}
	}
	return out
}

// failure gives where a flow that failed or errored went wrong, the seq
// to cite, and what went wrong, as plain text: for a failed expectation,
// its message, differing paths, expected and actual values; otherwise
// the flow's reason.
func (x *index) failure(f *flowEvents, ff *evidence.FlowFinishedData, cause *evidence.Event) (at int64, body string) {
	at = f.finished.Seq
	if cause != nil {
		at = cause.Seq
		if cf, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			at = cf.Call
		}
	}
	body = ff.Reason
	if cause != nil {
		if ed, ok := cause.Payload.(*evidence.ExpectData); ok {
			var lines []string
			if ed.Message != "" {
				lines = append(lines, ed.Message)
			}
			lines = append(lines, ed.Paths...)
			if ed.PathsOmitted > 0 {
				lines = append(lines, fmt.Sprintf("… and %d more paths", ed.PathsOmitted))
			}
			lines = append(lines, "expected: "+compact(ed.Expected), "actual:   "+compact(ed.Actual))
			body = fmt.Sprintf("expect(…, %q).%s:\n%s", ed.Label, matcher(ed), strings.Join(lines, "\n"))
		}
	}
	return at, body
}

// producer gives the call_finished of the call that produced the value
// the expectation ed judged, as the engine recorded it; or nil.
func (f *flowEvents) producer(ed *evidence.ExpectData) *evidence.Event {
	if ed.Call == 0 {
		return nil
	}
	for i := range f.events {
		if d, ok := f.events[i].Payload.(*evidence.CallFinishedData); ok && d.Call == ed.Call {
			return &f.events[i]
		}
	}
	return nil
}

// Culprit gives the events that ended a flow that did not pass: the
// failed expectation, or nil when something else ended it, and the call
// that produced the value it judged, or that failed, as its call_started
// and call_finished events. Each is nil when there is none.
func Culprit(run *evidence.Run, flow string) (expect, start, finish *evidence.Event) {
	x := newIndex(run)
	for _, f := range x.flows {
		if f.id != flow {
			continue
		}
		cause := x.cause(f)
		if cause == nil {
			return nil, nil, nil
		}
		if ed, ok := cause.Payload.(*evidence.ExpectData); ok {
			expect = cause
			finish = f.producer(ed)
		} else if _, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			finish = cause
		}
		if finish != nil {
			if s, ok := x.events[finish.Payload.(*evidence.CallFinishedData).Call]; ok {
				start = &s
			}
		}
		return expect, start, finish
	}
	return nil, nil, nil
}
