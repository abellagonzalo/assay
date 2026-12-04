// Package report renders a run's evidence as reports. A report is a pure
// rendering: it shows nothing the evidence does not hold, and the same
// evidence always renders the same report.
package report

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/leftover"
)

// Summarize gives the one-line form of a call of a surface type's
// primitive, or "" when the surface type gives none.
type Summarize func(surfaceType, primitive string, args map[string]any, result any) string

// Markdown renders run as a Markdown report: a header, the findings, any
// pre-flight problems, a summary table and a section per flow. Every item
// carries the anchor of the event it renders, e<seq>. A run with no
// run_finished renders as incomplete, and each of its cleanups with no
// recorded outcome as an "outcome unknown" finding listing its leftovers.
func Markdown(run *evidence.Run, summarize Summarize) []byte {
	r := &markdown{run: run, summarize: summarize, events: map[int64]evidence.Event{}, minted: map[string][]string{}, cleaned: map[int64]bool{}}
	r.index(run.Events)
	r.header()
	r.findings()
	r.preflight()
	r.summary()
	for _, f := range r.flows {
		r.flow(f)
	}
	return []byte(r.b.String())
}

type markdown struct {
	b         strings.Builder
	run       *evidence.Run
	summarize Summarize
	events    map[int64]evidence.Event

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

func (r *markdown) index(events []evidence.Event) {
	byID := map[string]*flowEvents{}
	for i := range events {
		e := events[i]
		r.events[e.Seq] = e
		switch e.Type {
		case evidence.RunStarted:
			r.started = &events[i]
			continue
		case evidence.RunFinished:
			r.finished = &events[i]
			continue
		case evidence.PreflightProblem:
			r.problems = append(r.problems, e)
			continue
		case evidence.Finding:
			r.findingEvents = append(r.findingEvents, e)
		case evidence.DeferRegistered:
			r.defers = append(r.defers, e)
		}
		switch d := e.Payload.(type) {
		case *evidence.UIDData:
			r.minted[e.Flow] = append(r.minted[e.Flow], d.UID)
		case *evidence.CleanupFinishedData:
			r.cleaned[d.Defer] = true
		}
		if e.Flow == "" {
			continue
		}
		f := byID[e.Flow]
		if f == nil {
			f = &flowEvents{id: e.Flow}
			byID[e.Flow] = f
			r.flows = append(r.flows, f)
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
}

func (r *markdown) p(format string, args ...any) {
	fmt.Fprintf(&r.b, format, args...)
}

// blank ends what was written with a blank line, unless it already does.
func (r *markdown) blank() {
	s := r.b.String()
	switch {
	case strings.HasSuffix(s, "\n\n"):
	case strings.HasSuffix(s, "\n"):
		r.b.WriteString("\n")
	default:
		r.b.WriteString("\n\n")
	}
}

func (r *markdown) header() {
	var rs evidence.RunStartedData
	if r.started != nil {
		rs = *r.started.Payload.(*evidence.RunStartedData)
	}
	r.p("# assay run %s\n\n", text(rs.RunID))
	env := rs.Env
	if env == "" {
		env = "none"
	}
	r.p("- **Environment:** %s\n", text(env))
	outcome := "incomplete: the evidence has no run_finished event"
	if r.finished != nil {
		fd := r.finished.Payload.(*evidence.RunFinishedData)
		outcome = string(fd.Outcome)
		if fd.Reason != "" {
			outcome += " (" + fd.Reason + ")"
		}
	}
	r.p("- **Outcome:** %s\n", text(oneLine(outcome)))
	r.p("- **Engine:** %s\n", text(rs.EngineVersion))
	if rs.Git != nil {
		dirty := ""
		if rs.Git.Dirty {
			dirty = " (with uncommitted changes)"
		}
		r.p("- **Commit:** %s%s\n", code(rs.Git.Commit), dirty)
	}
	if r.started != nil {
		r.p("- **Started:** %s\n", r.started.TS.UTC().Format("2006-01-02 15:04:05Z"))
	}
	if r.finished != nil && r.finished.DurationMS != nil {
		r.p("- **Duration:** %s\n", duration(*r.finished.DurationMS))
	}
	r.p("\n")
	r.insecure()
}

// insecure notes each surface whose calls skipped TLS certificate
// verification.
func (r *markdown) insecure() {
	var surfaces []string
	calls := map[string][]int64{}
	for _, f := range r.flows {
		for _, e := range f.events {
			cf, ok := e.Payload.(*evidence.CallFinishedData)
			if !ok || cf.Detail["tls_insecure"] != true {
				continue
			}
			name := "?"
			if cs, ok := r.events[cf.Call].Payload.(*evidence.CallStartedData); ok {
				name = cs.Surface
			}
			if _, seen := calls[name]; !seen {
				surfaces = append(surfaces, name)
			}
			calls[name] = append(calls[name], cf.Call)
		}
	}
	for _, s := range surfaces {
		n := len(calls[s])
		r.p("> **Insecure TLS:** surface %s skipped certificate verification on %d call%s, first %s.\n\n", code(s), n, plural(n), cite(calls[s][0]))
	}
}

func (r *markdown) findings() {
	r.p("## Findings\n\n")
	// In an incomplete run, a cleanup with no recorded outcome is one the
	// run never got to, or was running when its process died: what it
	// was to undo may remain.
	var unrecorded []evidence.Event
	for _, e := range r.defers {
		if r.finished == nil && !r.cleaned[e.Seq] {
			unrecorded = append(unrecorded, e)
		}
	}
	if len(r.findingEvents) == 0 && len(unrecorded) == 0 {
		r.p("None.\n\n")
		return
	}
	for _, e := range r.findingEvents {
		fd := e.Payload.(*evidence.FindingData)
		r.p("- %s**e%d** %s: %s\n", anchor(e.Seq), e.Seq, flowLink(e.Flow), r.finding(fd))
		r.leftovers(fd.Leftovers)
	}
	for _, e := range unrecorded {
		dr := e.Payload.(*evidence.DeferRegisteredData)
		r.p("- %s: cleanup %s (registered %s) outcome unknown: %s\n", flowLink(e.Flow), r.cleanupCall(dr), cite(e.Seq), text("the evidence holds no cleanup_finished for it"))
		r.leftovers(leftover.Find(r.minted[e.Flow], r.value(dr.Args), r.value(dr.Kwargs)))
	}
	r.p("\n")
}

// leftovers writes a finding's leftovers on a line of their own, if any.
func (r *markdown) leftovers(uids []string) {
	if len(uids) == 0 {
		return
	}
	var codes []string
	for _, l := range uids {
		codes = append(codes, code(l))
	}
	r.p("  - Leftovers: %s\n", strings.Join(codes, ", "))
}

// value gives v, or the list or dict an artifact v refers to when it can
// be read; otherwise v as it is.
func (r *markdown) value(v any) any {
	if a, ok := v.(evidence.Artifact); ok && a.JSON {
		if read, err := r.run.ReadValue(a); err == nil {
			return read
		}
	}
	return v
}

// finding gives a finding as one line: for a cleanup, the call it would
// have made, where it was registered, and how it went.
func (r *markdown) finding(fd *evidence.FindingData) string {
	dr, ok := r.events[fd.Defer].Payload.(*evidence.DeferRegisteredData)
	cf, ok2 := r.events[fd.Cleanup].Payload.(*evidence.CleanupFinishedData)
	if !ok || !ok2 {
		return text(oneLine(fd.Message))
	}
	how := map[evidence.CleanupOutcome]string{
		evidence.CleanupFailed:      "failed at",
		evidence.CleanupNotFinished: "was cut short at",
		evidence.CleanupNotRun:      "did not run, see",
	}[cf.Outcome]
	if how == "" {
		how = string(cf.Outcome) + " at"
	}
	line := fmt.Sprintf("cleanup %s (registered %s) %s %s", r.cleanupCall(dr), cite(fd.Defer), how, cite(fd.Cleanup))
	if cf.Error != "" {
		line += ": " + text(oneLine(cf.Error))
	}
	return line
}

// cleanupCall gives, as inline code, the call a registered cleanup makes.
func (r *markdown) cleanupCall(dr *evidence.DeferRegisteredData) string {
	var args []string
	if list, ok := dr.Args.([]any); ok {
		for _, a := range list {
			args = append(args, compact(a))
		}
	} else if dr.Args != nil {
		args = append(args, "*"+compact(dr.Args))
	}
	if kw, ok := dr.Kwargs.(map[string]any); ok {
		for _, k := range slices.Sorted(maps.Keys(kw)) {
			args = append(args, k+" = "+compact(kw[k]))
		}
	} else if dr.Kwargs != nil {
		args = append(args, "**"+compact(dr.Kwargs))
	}
	return code(dr.Name + "(" + strings.Join(args, ", ") + ")")
}

// preflightFailed says the run ended with a failed pre-flight.
func (r *markdown) preflightFailed() bool {
	return r.finished != nil && r.finished.Payload.(*evidence.RunFinishedData).Outcome == evidence.OutcomePreflightFailed
}

func (r *markdown) preflight() {
	failed := r.preflightFailed()
	if len(r.problems) == 0 && !failed {
		return
	}
	r.p("## Pre-flight\n\n")
	if failed {
		r.p("Pre-flight failed, so no flow ran.\n\n")
	}
	for _, e := range r.problems {
		r.p("- %s**e%d** ", anchor(e.Seq), e.Seq)
		r.problem(e.Payload.(*evidence.ProblemData))
	}
	r.p("\n")
}

// problem writes the rest of a problem's list item, and its hint on a
// line of its own.
func (r *markdown) problem(pd *evidence.ProblemData) {
	r.p("%s %s: %s", pd.Severity, code(pd.Code), text(oneLine(pd.Message)))
	if pd.File != "" {
		loc := pd.File
		if pd.Line > 0 {
			loc += fmt.Sprintf(":%d", pd.Line)
			if pd.Col > 0 {
				loc += fmt.Sprintf(":%d", pd.Col)
			}
		}
		r.p(" at %s", code(loc))
	}
	r.p("\n")
	if pd.Hint != "" {
		r.p("  - hint: %s\n", text(oneLine(pd.Hint)))
	}
}

var verdictIcon = map[evidence.Verdict]string{
	evidence.VerdictPass:    "✅",
	evidence.VerdictFail:    "❌",
	evidence.VerdictError:   "⚠️",
	evidence.VerdictSkipped: "⏭️",
}

// verdictLabel gives a verdict with its icon.
func verdictLabel(v evidence.Verdict) string {
	if v == "" {
		return "no verdict"
	}
	return verdictIcon[v] + " " + string(v)
}

func (r *markdown) summary() {
	r.p("## Summary\n\n")
	counts := map[evidence.Verdict]int{}
	type row struct{ flow, verdict, dur, reason string }
	var rows []row
	listed := map[string]bool{}
	for _, f := range r.flows {
		listed[f.id] = true
		v, dur, reason := evidence.Verdict(""), "", ""
		if f.finished != nil {
			ff := f.finished.Payload.(*evidence.FlowFinishedData)
			v, reason = ff.Verdict, ff.Reason
			if ff.Kind != "" {
				reason = string(ff.Kind) + ": " + reason
			}
			if f.finished.DurationMS != nil {
				dur = duration(*f.finished.DurationMS)
			}
		}
		counts[v]++
		rows = append(rows, row{flowLink(f.id), verdictLabel(v), dur, text(cut(oneLine(reason)))})
	}
	// A failed pre-flight starts no flow; run_started names them all.
	if r.started != nil && r.preflightFailed() {
		for _, id := range r.started.Payload.(*evidence.RunStartedData).Flows {
			if !listed[id] {
				counts[evidence.VerdictSkipped]++
				rows = append(rows, row{text(id), verdictLabel(evidence.VerdictSkipped), "", "preflight"})
			}
		}
	}
	r.p("%d pass, %d fail, %d error, %d skipped\n\n", counts[evidence.VerdictPass], counts[evidence.VerdictFail], counts[evidence.VerdictError], counts[evidence.VerdictSkipped])
	if len(rows) == 0 {
		r.p("No flow was selected.\n\n")
		return
	}
	r.p("| Flow | Verdict | Duration | Reason |\n| --- | --- | --- | --- |\n")
	for _, row := range rows {
		r.p("| %s | %s | %s | %s |\n", row.flow, row.verdict, row.dur, row.reason)
	}
	r.p("\n")
}

func (r *markdown) flow(f *flowEvents) {
	v := evidence.Verdict("")
	var ff *evidence.FlowFinishedData
	if f.finished != nil {
		ff = f.finished.Payload.(*evidence.FlowFinishedData)
		v = ff.Verdict
	}
	r.p("## %s%s — %s\n\n", flowAnchor(f.id), text(f.id), verdictLabel(v))
	if f.started != nil {
		if d := f.started.Payload.(*evidence.FlowStartedData).Description; d != "" {
			r.p("> %s\n\n", text(oneLine(d)))
		}
	}
	cause := r.cause(f)
	if ff != nil && v != evidence.VerdictPass {
		r.excerpt(f, ff, cause)
	}

	var setup, verify, cleanup []evidence.Event
	for _, e := range f.events {
		switch {
		case e.Type == evidence.Finding:
		case e.Phase == "setup":
			setup = append(setup, e)
		case e.Phase == "verify":
			verify = append(verify, e)
		default:
			cleanup = append(cleanup, e)
		}
	}
	if len(setup) > 0 {
		open := ""
		if cause != nil && cause.Phase == "setup" {
			open = " open"
		}
		r.p("<details%s>\n<summary>Setup%s</summary>\n\n", open, r.phaseDuration(setup))
		r.items(setup, "")
		r.blank()
		r.p("</details>\n\n")
	}
	if len(verify) > 0 {
		r.verify(verify)
	}
	if len(cleanup) > 0 {
		r.cleanup(cleanup)
	}
}

// phaseDuration gives " — <duration>" from a phase's phase_finished, if any.
func (r *markdown) phaseDuration(events []evidence.Event) string {
	for _, e := range events {
		if e.Type == evidence.PhaseFinished && e.DurationMS != nil {
			return " — " + duration(*e.DurationMS)
		}
	}
	return ""
}

// cause gives the event that ended a flow that did not pass: its last
// failed expectation, failed call, problem or unmatched poll.
func (r *markdown) cause(f *flowEvents) *evidence.Event {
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

func (r *markdown) excerpt(f *flowEvents, ff *evidence.FlowFinishedData, cause *evidence.Event) {
	if ff.Verdict == evidence.VerdictSkipped {
		r.p("Skipped (%s): %s\n\n", cite(f.finished.Seq), text(oneLine(ff.Reason)))
		return
	}
	label := "Failure"
	if ff.Verdict == evidence.VerdictError {
		label = "Error"
		if ff.Kind != "" {
			label += " (" + string(ff.Kind) + ")"
		}
	}
	at := cite(f.finished.Seq)
	if cause != nil {
		at = cite(cause.Seq)
		if cf, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			at = cite(cf.Call)
		}
	}
	r.p("**%s** at %s:\n\n", label, at)
	body := ff.Reason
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
	r.p("%s\n", block("text", body))
}

func (r *markdown) verify(events []evidence.Event) {
	var group []evidence.Event
	flush := func() {
		r.items(group, "")
		if len(group) > 0 {
			r.blank()
		}
		group = nil
	}
	for _, e := range events {
		switch e.Type {
		case evidence.PhaseStarted, evidence.PhaseFinished:
			continue
		case evidence.StepStarted:
			flush()
			title := "Before the first step"
			if !e.Payload.(*evidence.StepStartedData).Implicit {
				title = "Step: " + text(oneLine(e.Step))
			}
			r.p("### %s%s\n\n", anchor(e.Seq), title)
			continue
		case evidence.StepFinished:
			if len(group) == 0 {
				r.p("Nothing was recorded.\n\n")
			}
			flush()
			continue
		case evidence.StepNotReached:
			flush()
			r.p("### %s~~Step: %s~~\n\n*Not reached* (%s).\n\n", anchor(e.Seq), text(oneLine(e.Step)), cite(e.Seq))
			continue
		}
		group = append(group, e)
	}
	flush()
}

func (r *markdown) cleanup(events []evidence.Event) {
	r.p("### Cleanup\n\n")
	var during []evidence.Event
	for _, e := range events {
		cf, ok := e.Payload.(*evidence.CleanupFinishedData)
		if !ok {
			during = append(during, e)
			continue
		}
		icon := "✅"
		if cf.Outcome != evidence.CleanupOK {
			icon = "❌"
		}
		name := "?"
		if dr, ok := r.events[cf.Defer].Payload.(*evidence.DeferRegisteredData); ok {
			name = dr.Name
		}
		r.p("- %s**e%d** %s %s %s (registered %s)", anchor(e.Seq), e.Seq, icon, code(name), cf.Outcome, cite(cf.Defer))
		if cf.Error != "" {
			r.p(": %s", text(oneLine(cf.Error)))
		}
		r.p("\n")
		r.items(during, "  ")
		during = nil
	}
	r.items(during, "")
	r.blank()
}

// items writes one list item per event, indented by indent; a poll's
// attempts and the events made during them nest under the poll.
func (r *markdown) items(events []evidence.Event, indent string) {
	for i := 0; i < len(events); i++ {
		e := events[i]
		if e.Type == evidence.PollStarted {
			end := i + 1
			for end < len(events) && !isPollEnd(events[end], e.Seq) {
				end++
			}
			var fin *evidence.Event
			if end < len(events) {
				fin = &events[end]
			}
			r.poll(e, events[i+1:end], fin, indent)
			i = end
			continue
		}
		r.item(e, indent)
	}
}

func isPollEnd(e evidence.Event, poll int64) bool {
	pf, ok := e.Payload.(*evidence.PollFinishedData)
	return ok && pf.Poll == poll
}

// poll writes a poll as one item: its last attempt shown, the earlier
// ones collapsed.
func (r *markdown) poll(start evidence.Event, inner []evidence.Event, fin *evidence.Event, indent string) {
	ps := start.Payload.(*evidence.PollStartedData)
	r.p("%s- %s**e%d** poll every %s for up to %s", indent, anchor(start.Seq), start.Seq, text(ps.Interval), text(ps.Timeout))
	if fin != nil {
		pf := fin.Payload.(*evidence.PollFinishedData)
		r.p(": %s%s after %d attempt%s", anchor(fin.Seq), pf.Outcome, pf.Attempts, plural(pf.Attempts))
		if fin.DurationMS != nil {
			r.p(", %s", duration(*fin.DurationMS))
		}
		if pf.Value != "" {
			r.p(", last value %s", code(pf.Value))
		}
		if pf.Error != "" {
			r.p(": %s", text(oneLine(pf.Error)))
		}
		r.p(" (%s)", cite(fin.Seq))
	} else {
		r.p(": did not finish")
	}
	r.p("\n")
	// Group the events by attempt; each attempt ends with its poll_attempt.
	var attempts [][]evidence.Event
	var cur []evidence.Event
	for _, e := range inner {
		cur = append(cur, e)
		if e.Type == evidence.PollAttempt {
			attempts = append(attempts, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		attempts = append(attempts, cur)
	}
	if len(attempts) == 0 {
		return
	}
	sub := indent + "  "
	if len(attempts) > 1 {
		earlier := attempts[:len(attempts)-1]
		r.p("%s<details>\n%s<summary>%d earlier attempt%s</summary>\n\n", sub, sub, len(earlier), plural(len(earlier)))
		for _, a := range earlier {
			r.attempt(a, sub)
		}
		r.blank()
		r.p("%s</details>\n\n", sub)
	}
	r.attempt(attempts[len(attempts)-1], sub)
}

// attempt writes one poll attempt and, under it, the events made during it.
func (r *markdown) attempt(events []evidence.Event, indent string) {
	last := events[len(events)-1]
	pa, ok := last.Payload.(*evidence.PollAttemptData)
	if !ok {
		r.items(events, indent)
		return
	}
	state := "not matched"
	if pa.Matched {
		state = "matched"
	}
	r.p("%s- %s**e%d** attempt %d at %s: %s", indent, anchor(last.Seq), last.Seq, pa.Attempt, duration(pa.ElapsedMS), state)
	if pa.Value != "" {
		r.p(", value %s", code(pa.Value))
	}
	if pa.Failure != "" {
		r.p(", failed: %s", text(oneLine(pa.Failure)))
	}
	r.p("\n")
	r.items(events[:len(events)-1], indent+"  ")
}

// item writes one event as a list item.
func (r *markdown) item(e evidence.Event, indent string) {
	if e.Type == evidence.PhaseStarted || e.Type == evidence.PhaseFinished {
		return
	}
	head := fmt.Sprintf("%s- %s**e%d** ", indent, anchor(e.Seq), e.Seq)
	switch d := e.Payload.(type) {
	case *evidence.CallStartedData:
		r.call(e, d, head, indent)
	case *evidence.CallFinishedData:
		// Rendered with its call_started, unless that is missing.
		if _, ok := r.events[d.Call].Payload.(*evidence.CallStartedData); !ok {
			r.p("%scall finished without a recorded start\n", head)
		}
	case *evidence.ExpectData:
		icon := "✅"
		if !d.OK {
			icon = "❌"
		}
		r.p("%s%s expect %s %s %s", head, icon, code(d.Label), matcher(d), code(compact(d.Expected)))
		if !d.OK && d.Message != "" {
			r.p(": %s", text(oneLine(d.Message)))
		}
		r.p("\n")
		r.details(indent+"  ", "actual", block("json", pretty(d.Actual)))
	case *evidence.LogData:
		r.p("%slog: %s\n", head, text(oneLine(d.Message)))
		if d.Data != nil {
			r.details(indent+"  ", "data", block("json", pretty(d.Data)))
		}
	case *evidence.ProblemData:
		r.p("%s", head)
		r.problem(d)
	case *evidence.UIDData:
		r.p("%suid %s\n", head, code(d.UID))
	case *evidence.ClockData:
		r.p("%snow is %s\n", head, d.Time.UTC().Format("2006-01-02 15:04:05.000Z"))
	case *evidence.DeferRegisteredData:
		r.p("%scleanup registered: %s with %s\n", head, code(d.Name), code(compact(d.Args)))
	default:
		r.p("%s%s\n", head, e.Type)
	}
}

// call writes a call as one line, its payloads collapsed under it.
func (r *markdown) call(e evidence.Event, cs *evidence.CallStartedData, head, indent string) {
	var cf *evidence.CallFinishedData
	var fin evidence.Event
	for _, x := range r.after(e) {
		if d, ok := x.Payload.(*evidence.CallFinishedData); ok && d.Call == e.Seq {
			cf, fin = d, x
			break
		}
	}
	var result any
	if cf != nil {
		result = cf.Result
	}
	line := code(cs.Surface + "." + cs.Primitive)
	if r.summarize != nil {
		if s := r.summarize(cs.Type, cs.Primitive, cs.Args, result); s != "" {
			line += " " + text(oneLine(s))
		}
	}
	icon := "✅"
	switch {
	case cf == nil:
		icon, line = "❔", line+": did not finish"
	case cf.Error != "":
		icon, line = "❌", line+": "+text(oneLine(cf.Error))
	}
	r.p("%s%s %s", head, icon, line)
	if cf != nil {
		if fin.DurationMS != nil {
			r.p(" — %s", duration(*fin.DurationMS))
		}
		r.p(" (%s%s)", anchor(fin.Seq), cite(fin.Seq))
	}
	r.p("\n")
	payload := map[string]any{"args": cs.Args}
	if cf != nil {
		if cf.Result != nil {
			payload["result"] = cf.Result
		}
		if cf.Detail != nil {
			payload["detail"] = cf.Detail
		}
		if cf.Error != "" {
			payload["error"] = cf.Error
		}
	}
	r.details(indent+"  ", "payload", block("json", pretty(payload)))
}

// after gives the events recorded after e.
func (r *markdown) after(e evidence.Event) []evidence.Event {
	var out []evidence.Event
	for seq := e.Seq + 1; ; seq++ {
		x, ok := r.events[seq]
		if !ok {
			return out
		}
		out = append(out, x)
		if d, ok := x.Payload.(*evidence.CallFinishedData); ok && d.Call == e.Seq {
			return out
		}
	}
}

// details writes body collapsed under summary, indented to sit inside a
// list item.
func (r *markdown) details(indent, summary, body string) {
	r.p("%s<details><summary>%s</summary>\n\n", indent, summary)
	for _, l := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if l == "" {
			r.p("\n")
			continue
		}
		r.p("%s%s\n", indent, l)
	}
	r.p("\n%s</details>\n\n", indent)
}

func matcher(d *evidence.ExpectData) string {
	if d.Negated {
		return "not_." + d.Matcher
	}
	return d.Matcher
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func anchor(seq int64) string { return fmt.Sprintf(`<a id="e%d"></a>`, seq) }

func cite(seq int64) string { return fmt.Sprintf("[e%d](#e%d)", seq, seq) }

func flowAnchor(id string) string { return fmt.Sprintf(`<a id="flow-%s"></a>`, attr(id)) }

func flowLink(id string) string { return fmt.Sprintf("[%s](#flow-%s)", text(id), attr(id)) }

// attr escapes s for an HTML attribute and a URL fragment alike.
func attr(s string) string {
	var b strings.Builder
	for _, c := range s {
		// Only "_" starts an escape, so no two ids escape alike.
		if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-./", c)) {
			b.WriteRune(c)
		} else {
			fmt.Fprintf(&b, "_%x_", c)
		}
	}
	return b.String()
}

func duration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm%02ds", ms/60_000, ms/1000%60)
}

// oneLine joins the lines of s with " ⏎ ".
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(s), "\n", " ⏎ ")), " ")
}

// cut shortens s to 200 characters for a table cell; the section below
// holds it whole.
func cut(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// text escapes s for Markdown text, so that nothing in it is taken for
// markup.
func text(s string) string {
	var b strings.Builder
	// A leading -, + or > would start a list or a quote, and digits
	// then . or ) an ordered list.
	mark := -1
	if s != "" && strings.ContainsRune("-+>", rune(s[0])) {
		mark = 0
	} else if n := leadingDigits(s); n > 0 && n < len(s) && (s[n] == '.' || s[n] == ')') {
		mark = n
	}
	for i, c := range s {
		if i == mark || strings.ContainsRune("\\`*_[]<>|~&#!", c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// leadingDigits counts the digits s starts with.
func leadingDigits(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

// code gives s as an inline code span, fenced with more backticks than
// any run of them inside it.
func code(s string) string {
	s = strings.ReplaceAll(s, "\n", "⏎")
	fence := strings.Repeat("`", longestRun(s, '`')+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") || s == "" {
		s = " " + s + " "
	}
	return fence + s + fence
}

// block gives s as a fenced code block in lang.
func block(lang, s string) string {
	fence := strings.Repeat("`", max(3, longestRun(s, '`')+1))
	return fence + lang + "\n" + strings.TrimSuffix(s, "\n") + "\n" + fence + "\n"
}

func longestRun(s string, c rune) int {
	best, n := 0, 0
	for _, r := range s {
		if r == c {
			n++
			best = max(best, n)
		} else {
			n = 0
		}
	}
	return best
}

// compact gives v as one line of JSON.
func compact(v any) string { return marshal(v, "") }

// pretty gives v as indented JSON with map keys sorted.
func pretty(v any) string { return marshal(v, "  ") }

// marshal gives v as JSON indented by indent, without escaping <, > and &.
func marshal(v any, indent string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
