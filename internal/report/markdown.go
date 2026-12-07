// Package report renders a run's evidence as reports. A report is a pure
// rendering: it shows nothing the evidence does not hold, and the same
// evidence always renders the same report.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/abellagonzalo/assay/evidence"
)

// Summarize gives the one-line form of a call of a surface type's
// primitive, or "" when the surface type gives none.
type Summarize func(surfaceType, primitive string, args map[string]any, result any) string

// Verbose says whether a field of the result object a surface type's
// primitive returns is verbose, so that a report leaves it out.
type Verbose func(surfaceType, primitive, field string) bool

// Markdown renders run as a Markdown report. It leads with the verdict
// line and a short header, then, when pre-flight failed, its problems;
// the flows that failed, errored and were skipped, one line each; any
// insecure TLS; and the findings. A section per flow follows in run
// order, then the pre-flight problems of a run whose pre-flight passed.
// Every item carries the anchor of the event it renders, e<seq>, and
// ends citing it. A run with no run_finished renders as incomplete, and
// each of its cleanups with no recorded outcome as an "outcome unknown"
// finding listing its leftovers.
//
// Call payloads are trimmed: verbose says which result fields to leave
// out, and the engine's timeout= and a check=True are dropped.
func Markdown(run *evidence.Run, summarize Summarize, verbose Verbose) []byte {
	r := &markdown{index: newIndex(run), summarize: summarize, verbose: verbose, payloads: map[string]int64{}}
	r.verdictLine()
	r.header()
	if r.preflightFailed() {
		r.preflight()
	}
	r.verdicts()
	r.insecure()
	r.findings()
	for _, f := range r.flows {
		r.flow(f)
	}
	if !r.preflightFailed() {
		r.preflight()
	}
	return []byte(r.b.String())
}

type markdown struct {
	*index
	b         strings.Builder
	summarize Summarize
	verbose   Verbose
	// payloads gives the call_started seq of the first call with each
	// trimmed payload.
	payloads map[string]int64
}

// verdictLine writes the report's H1: how the run ended, when not
// normally, then the non-zero count of each verdict.
func (r *markdown) verdictLine() {
	var parts []string
	switch {
	case r.finished == nil:
		parts = append(parts, "⛔ incomplete: no run_finished")
	case r.preflightFailed():
		parts = append(parts, "⛔ pre-flight failed")
	default:
		if fd := r.finished.Payload.(*evidence.RunFinishedData); fd.Outcome == evidence.OutcomeAborted {
			parts = append(parts, "⛔ aborted: "+text(oneLine(fd.Reason)))
		}
	}
	counts := map[evidence.Verdict]int{}
	for _, f := range r.flows {
		counts[f.verdict()]++
	}
	counts[evidence.VerdictSkipped] += len(r.unstarted())
	for _, c := range []struct {
		v    evidence.Verdict
		icon string
		word string
	}{
		{evidence.VerdictFail, "❌", "failed"},
		{evidence.VerdictError, "⚠️", "error"},
		{evidence.VerdictSkipped, "⏭️", "skipped"},
		{evidence.VerdictPass, "✅", "passed"},
		{"", "❔", "unfinished"},
	} {
		if n := counts[c.v]; n > 0 {
			word := c.word
			if c.v == evidence.VerdictError && n > 1 {
				word = "errors"
			}
			parts = append(parts, fmt.Sprintf("%s %d %s", c.icon, n, word))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "no flow ran")
	}
	r.p("# %s\n\n", strings.Join(parts, " · "))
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

// header writes the run on one line: environment, duration, start
// time, run id and engine version; then the commit the flows came from,
// and where the data the report trims is.
func (r *markdown) header() {
	var rs evidence.RunStartedData
	if r.started != nil {
		rs = *r.started.Payload.(*evidence.RunStartedData)
	}
	env := rs.Env
	if env == "" {
		env = "no environment"
	}
	meta := []string{text(env)}
	if r.finished != nil && r.finished.DurationMS != nil {
		meta = append(meta, duration(*r.finished.DurationMS))
	}
	if r.started != nil {
		meta = append(meta, r.started.TS.UTC().Format("2006-01-02 15:04:05Z"))
	}
	meta = append(meta, "run "+text(rs.RunID), "assay "+text(rs.EngineVersion))
	r.p("%s\n\n", strings.Join(meta, " · "))
	if rs.Git != nil {
		where := "local checkout"
		if rs.Git.Dirty {
			where += ", uncommitted changes"
		}
		r.p("Flows from: %s (%s)\n\n", code(rs.Git.Commit), where)
	}
	r.p("Payloads are trimmed here; the full data is in %s.\n\n", code(evidence.EventsFile))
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

// findings lists the run's findings, if it has any.
func (r *markdown) findings() {
	unrecorded := r.unrecorded()
	if len(r.findingEvents) == 0 && len(unrecorded) == 0 {
		return
	}
	r.p("## Findings\n\n")
	for _, e := range r.findingEvents {
		fd := e.Payload.(*evidence.FindingData)
		r.p("- %s%s: %s (%s)\n", anchor(e.Seq), flowLink(e.Flow), r.finding(fd), cite(e.Seq))
		r.leftovers(fd.Leftovers)
	}
	for _, e := range unrecorded {
		dr := e.Payload.(*evidence.DeferRegisteredData)
		r.p("- %s: cleanup %s (registered %s) outcome unknown: %s\n", flowLink(e.Flow), r.cleanupCall(dr), cite(e.Seq), text(noOutcome))
		r.leftovers(r.unrecordedLeftovers(e))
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

// preflight lists the pre-flight problems, if there are any.
func (r *markdown) preflight() {
	failed := r.preflightFailed()
	if len(r.problems) == 0 && !failed {
		return
	}
	r.p("## Pre-flight problems\n\n")
	if failed {
		r.p("Pre-flight failed, so no flow ran.\n\n")
	}
	for _, e := range r.problems {
		r.problem(e, "")
	}
	r.p("\n")
}

var severityIcon = map[evidence.Severity]string{
	evidence.SeverityError:   "❌",
	evidence.SeverityWarning: "⚠️",
	evidence.SeverityHint:    "💡",
}

var verdictIcon = map[evidence.Verdict]string{
	evidence.VerdictPass:    "✅",
	evidence.VerdictFail:    "❌",
	evidence.VerdictError:   "⚠️",
	evidence.VerdictSkipped: "⏭️",
}

// problem writes a problem as a list item, its message first and its
// code after, and its hint on a line of its own.
func (r *markdown) problem(e evidence.Event, indent string) {
	pd := e.Payload.(*evidence.ProblemData)
	icon := severityIcon[pd.Severity]
	if icon != "" {
		icon += " "
	}
	r.p("%s- %s%s%s: %s", indent, anchor(e.Seq), icon, pd.Severity, text(oneLine(pd.Message)))
	if loc := location(pd); loc != "" {
		r.p(" at %s", code(loc))
	}
	r.p(" — %s (%s)\n", code(pd.Code), cite(e.Seq))
	if pd.Hint != "" {
		r.p("%s  - hint: %s\n", indent, text(oneLine(pd.Hint)))
	}
}

// verdicts lists the flows that failed, errored and were skipped, one
// line each, linking to the flow's section and to what ended it.
func (r *markdown) verdicts() {
	var failed, errored, skipped, unfinished []string
	var reasons []string
	for _, f := range r.flows {
		if f.finished == nil {
			unfinished = append(unfinished, flowLink(f.id)+": no flow_finished")
			continue
		}
		ff := f.finished.Payload.(*evidence.FlowFinishedData)
		switch ff.Verdict {
		case evidence.VerdictFail:
			failed = append(failed, r.causeLine(f, ff))
		case evidence.VerdictError:
			errored = append(errored, r.causeLine(f, ff))
		case evidence.VerdictSkipped:
			skipped = append(skipped, fmt.Sprintf("%s: %s (%s)", flowLink(f.id), text(cut(oneLine(ff.Reason))), cite(f.finished.Seq)))
			reasons = append(reasons, ff.Reason)
		}
	}
	// A failed pre-flight starts no flow, and an incomplete run may not
	// reach some; run_started names them all.
	unstarted := r.unstarted()
	notStarted := "not started, the run did not finish"
	if r.preflightFailed() {
		notStarted = "pre-flight failed"
	}
	for range unstarted {
		reasons = append(reasons, notStarted)
	}
	r.list("Failed", failed)
	r.list("Errors", errored)
	r.list("Unfinished", unfinished)
	n := len(reasons)
	if n > 1 && len(slices.Compact(slices.Clone(reasons))) == 1 {
		all := fmt.Sprintf("%d flows", n)
		if n == len(r.flows)+len(unstarted) {
			all = "All " + all
		}
		r.p("## Skipped\n\n%s skipped: %s\n\n", all, text(cut(oneLine(reasons[0]))))
		return
	}
	for _, id := range unstarted {
		skipped = append(skipped, text(id)+": "+notStarted)
	}
	r.list("Skipped", skipped)
}

// list writes a section of one-line items, unless it has none.
func (r *markdown) list(title string, items []string) {
	if len(items) == 0 {
		return
	}
	r.p("## %s\n\n", title)
	for _, it := range items {
		r.p("- %s\n", it)
	}
	r.p("\n")
}

// causeLine gives what ended a flow that failed or errored, as one line:
// a failed expectation phrased, or the flow's reason.
func (r *markdown) causeLine(f *flowEvents, ff *evidence.FlowFinishedData) string {
	cause := r.cause(f)
	if cause != nil {
		if ed, ok := cause.Payload.(*evidence.ExpectData); ok && ff.Verdict == evidence.VerdictFail {
			return fmt.Sprintf("%s: %s — %s (%s)", flowLink(f.id), text(ed.Label), text(failedPhrase(ed)), cite(cause.Seq))
		}
	}
	at := f.finished.Seq
	if cause != nil {
		at = cause.Seq
		if cf, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			at = cf.Call
		}
	}
	head := flowLink(f.id)
	if ff.Kind != "" {
		head += " (" + text(string(ff.Kind)) + ")"
	}
	return fmt.Sprintf("%s: %s (%s)", head, text(cut(oneLine(ff.Reason))), cite(at))
}

// phrase is how a report reads a matcher: what holds when it matches,
// and what an author expected of the value, each with and without .not_.
// An empty expected reads as nothing, e.g. "expected 3".
type phrase struct {
	holds, holdsNot, expected, expectedNot string
}

// phrasing gives each matcher of the flow DSL its phrase.
var phrasing = map[string]phrase{
	"to_equal":       {"=", "≠", "", "≠"},
	"to_contain":     {"contains", "does not contain", "to contain", "not to contain"},
	"to_match":       {"matches", "does not match", "to match", "not to match"},
	"to_be_at_least": {"≥", "<", "≥", "<"},
	"to_be_at_most":  {"≤", ">", "≤", ">"},
}

// phraseOf gives the matcher's phrase, with .not_ reflected: holds, and
// what was expected. A matcher without a phrase reads as its name.
func phraseOf(d *evidence.ExpectData) (holds, expected string) {
	ph, ok := phrasing[d.Matcher]
	switch {
	case !ok:
		return matcher(d), matcher(d)
	case d.Negated:
		return ph.holdsNot, ph.expectedNot
	default:
		return ph.holds, ph.expected
	}
}

// failedPhrase gives how a failed expectation failed, e.g.
// "expected ≥ 1000000, got 100", or "differs at N paths" for one with a
// diff.
func failedPhrase(d *evidence.ExpectData) string {
	if n := len(d.Paths) + d.PathsOmitted; n > 0 {
		return fmt.Sprintf("differs at %d path%s", n, plural(n))
	}
	_, want := phraseOf(d)
	if want != "" {
		want += " "
	}
	return fmt.Sprintf("expected %s%s, got %s", want, short(compact(d.Expected)), short(compact(d.Actual)))
}

// short cuts a value to 80 characters for a one-line phrase.
func short(s string) string { return cutTo(s, 80) }

// unit is a part of a flow's section: its setup, the events of verify
// before its first step, one step, or a step not reached.
type unit struct {
	kind   unitKind
	start  *evidence.Event // step_started or step_not_reached
	end    *evidence.Event // step_finished or phase_finished, if any
	events []evidence.Event
}

type unitKind int

const (
	unitSetup unitKind = iota
	unitPreamble
	unitStep
	unitNotReached
)

// units splits a flow's setup and verify events into units, and gives
// its cleanup events apart.
func units(f *flowEvents) (out []unit, cleanup []evidence.Event) {
	var cur *unit
	for _, e := range f.events {
		if e.Type == evidence.Finding {
			continue
		}
		switch e.Phase {
		case "setup":
			if cur == nil || cur.kind != unitSetup {
				out = append(out, unit{kind: unitSetup})
				cur = &out[len(out)-1]
			}
			if e.Type == evidence.PhaseFinished {
				cur.end = &e
			} else if e.Type != evidence.PhaseStarted {
				cur.events = append(cur.events, e)
			}
		case "verify":
			switch e.Type {
			case evidence.PhaseStarted, evidence.PhaseFinished:
			case evidence.StepStarted:
				out = append(out, unit{kind: unitStep, start: &e})
				cur = &out[len(out)-1]
			case evidence.StepFinished:
				if cur != nil && cur.kind == unitStep {
					cur.end = &e
				}
			case evidence.StepNotReached:
				out = append(out, unit{kind: unitNotReached, start: &e})
				cur = &out[len(out)-1]
			default:
				if cur == nil || cur.kind == unitSetup || cur.kind == unitNotReached || cur.kind == unitStep && cur.end != nil {
					out = append(out, unit{kind: unitPreamble})
					cur = &out[len(out)-1]
				}
				cur.events = append(cur.events, e)
			}
		default:
			cleanup = append(cleanup, e)
		}
	}
	return out, cleanup
}

// holds says whether the unit holds the event seq.
func (u unit) holds(seq int64) bool {
	for _, e := range u.events {
		if e.Seq == seq {
			return true
		}
	}
	return false
}

// failing gives the index of the unit a flow that did not pass stopped
// in: the one holding its cause, else the last that ran; or -1.
func failing(us []unit, cause *evidence.Event) int {
	if cause != nil {
		for i, u := range us {
			if u.holds(cause.Seq) {
				return i
			}
		}
	}
	for i := len(us) - 1; i >= 0; i-- {
		if us[i].kind != unitNotReached {
			return i
		}
	}
	return -1
}

func (r *markdown) flow(f *flowEvents) {
	v := f.verdict()
	icon := verdictIcon[v]
	if f.finished == nil {
		icon = "❔"
	}
	us, cleanup := units(f)
	steps := 0
	for _, u := range us {
		if u.kind == unitStep {
			steps++
		}
	}
	head := fmt.Sprintf("## %s%s %s", flowAnchor(f.id), icon, text(f.id))
	var dur []string
	if f.finished != nil && f.finished.DurationMS != nil && v != evidence.VerdictSkipped {
		dur = append(dur, duration(*f.finished.DurationMS))
	}
	if v == evidence.VerdictPass {
		dur = append(dur, fmt.Sprintf("%d step%s", steps, plural(steps)))
	}
	if len(dur) > 0 {
		head += " — " + strings.Join(dur, ", ")
	}
	r.p("%s\n\n", head)
	description := ""
	if f.started != nil {
		if d := f.started.Payload.(*evidence.FlowStartedData).Description; d != "" {
			description = "> " + text(oneLine(d)) + "\n\n"
		}
	}
	switch v {
	case evidence.VerdictPass:
		cleanupOK := r.cleanupOK(cleanup)
		r.p("<details>\n<summary>Steps</summary>\n\n%s", description)
		for _, u := range us {
			r.unit(u, false)
		}
		if cleanupOK {
			r.cleanup(cleanup)
		}
		r.blank()
		r.p("</details>\n\n")
		if !cleanupOK {
			r.cleanup(cleanup)
		}
		return
	case evidence.VerdictSkipped:
		ff := f.finished.Payload.(*evidence.FlowFinishedData)
		r.p("%s%sSkipped: %s (%s)\n\n", description, anchor(f.finished.Seq), text(oneLine(ff.Reason)), cite(f.finished.Seq))
		r.cleanup(cleanup)
		return
	}
	r.p("%s", description)
	cause := r.cause(f)
	at := failing(us, cause)
	var passed []unit
	if at > 0 {
		passed = us[:at]
	}
	if len(passed) > 0 {
		r.p("<details>\n<summary>%s</summary>\n\n", passedTitle(passed))
		for _, u := range passed {
			r.unit(u, false)
		}
		r.blank()
		r.p("</details>\n\n")
	}
	for i := max(at, 0); i < len(us); i++ {
		stopped := i == at && f.finished != nil && (cause == nil || !us[i].holds(cause.Seq))
		r.unit(us[i], stopped)
		if stopped {
			r.reason(f)
		}
	}
	if at < 0 && f.finished != nil {
		r.reason(f)
	}
	r.cleanup(cleanup)
}

// reason writes, on the unit where a flow stopped, its reason in full,
// when no event there gives it.
func (r *markdown) reason(f *flowEvents) {
	ff := f.finished.Payload.(*evidence.FlowFinishedData)
	if ff.Reason == "" {
		return
	}
	r.p("- %s❌ %s (%s)\n\n", anchor(f.finished.Seq), text(oneLine(ff.Reason)), cite(f.finished.Seq))
}

// passedTitle names the units collapsed before a flow's failing one.
func passedTitle(us []unit) string {
	steps, setup := 0, false
	for _, u := range us {
		switch u.kind {
		case unitStep:
			steps++
		case unitSetup:
			setup = true
		}
	}
	n := fmt.Sprintf("%d step%s", steps, plural(steps))
	switch {
	case setup && steps == 0:
		return "Setup passed"
	case setup:
		return "Setup and " + n + " passed"
	}
	return n + " passed"
}

// cleanupOK says whether every cleanup went ok.
func (r *markdown) cleanupOK(events []evidence.Event) bool {
	for _, e := range events {
		if cf, ok := e.Payload.(*evidence.CleanupFinishedData); ok && cf.Outcome != evidence.CleanupOK {
			return false
		}
	}
	return true
}

// unit writes one unit of a flow's section under its heading; stopped
// says the flow's reason follows it.
func (r *markdown) unit(u unit, stopped bool) {
	switch u.kind {
	case unitSetup:
		r.p("### Setup%s\n\n", endDuration(u.end))
	case unitStep:
		title := "Before the first step"
		if !u.start.Payload.(*evidence.StepStartedData).Implicit {
			title = "Step: " + text(oneLine(u.start.Step))
		}
		r.p("### %s%s%s\n\n", anchor(u.start.Seq), title, endDuration(u.end))
		if len(u.events) == 0 && !stopped {
			r.p("Nothing was recorded.\n\n")
		}
	case unitNotReached:
		r.p("### %s~~Step: %s~~ — not reached (%s)\n\n", anchor(u.start.Seq), text(oneLine(u.start.Step)), cite(u.start.Seq))
		return
	}
	r.items(u.events, "")
	r.blank()
}

// endDuration gives " — <duration>" from a step_finished or
// phase_finished, if it has one.
func endDuration(e *evidence.Event) string {
	if e == nil || e.DurationMS == nil {
		return ""
	}
	return " — " + duration(*e.DurationMS)
}

func (r *markdown) cleanup(events []evidence.Event) {
	if len(events) == 0 {
		return
	}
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
		r.p("- %s%s %s %s (registered %s)", anchor(e.Seq), icon, code(name), cf.Outcome, cite(cf.Defer))
		if cf.Error != "" {
			r.p(": %s", text(oneLine(cf.Error)))
		}
		r.p(" (%s)\n", cite(e.Seq))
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
	r.p("%s- %spoll every %s for up to %s", indent, anchor(start.Seq), text(ps.Interval), text(ps.Timeout))
	end := ""
	if fin != nil {
		pf := fin.Payload.(*evidence.PollFinishedData)
		r.p(": %s after %d attempt%s", pf.Outcome, pf.Attempts, plural(pf.Attempts))
		if fin.DurationMS != nil {
			r.p(", %s", duration(*fin.DurationMS))
		}
		if pf.Value != "" {
			r.p(", last value %s", code(pf.Value))
		}
		if pf.Error != "" {
			r.p(": %s", text(oneLine(pf.Error)))
		}
		end = anchor(fin.Seq)
	} else {
		r.p(": did not finish")
	}
	r.p(" (%s%s)\n", end, cite(start.Seq))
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
	r.p("%s- %sattempt %d at %s: %s", indent, anchor(last.Seq), pa.Attempt, duration(pa.ElapsedMS), state)
	if pa.Value != "" {
		r.p(", value %s", code(pa.Value))
	}
	if pa.Failure != "" {
		r.p(", failed: %s", text(oneLine(pa.Failure)))
	}
	r.p(" (%s)\n", cite(last.Seq))
	r.items(events[:len(events)-1], indent+"  ")
}

// item writes one event as a list item.
func (r *markdown) item(e evidence.Event, indent string) {
	if e.Type == evidence.PhaseStarted || e.Type == evidence.PhaseFinished {
		return
	}
	head := indent + "- " + anchor(e.Seq)
	end := " (" + cite(e.Seq) + ")\n"
	switch d := e.Payload.(type) {
	case *evidence.CallStartedData:
		r.call(e, d, head, indent)
	case *evidence.CallFinishedData:
		// Rendered with its call_started, unless that is missing.
		if _, ok := r.events[d.Call].Payload.(*evidence.CallStartedData); !ok {
			r.p("%scall finished without a recorded start%s", head, end)
		}
	case *evidence.ExpectData:
		r.expect(d, head, end, indent)
	case *evidence.LogData:
		r.p("%slog: %s%s", head, text(oneLine(d.Message)), end)
		if d.Data != nil {
			r.details(indent+"  ", "data", block("json", pretty(d.Data)))
		}
	case *evidence.ProblemData:
		r.problem(e, indent)
	case *evidence.UIDData:
		r.p("%suid %s%s", head, code(d.UID), end)
	case *evidence.ClockData:
		r.p("%snow is %s%s", head, d.Time.UTC().Format("2006-01-02 15:04:05.000Z"), end)
	case *evidence.DeferRegisteredData:
		r.p("%scleanup registered: %s with %s%s", head, code(d.Name), code(compact(d.Args)), end)
	default:
		r.p("%s%s%s", head, e.Type, end)
	}
}

// expect writes an expectation as a phrase, e.g. "limit ≥ 1000000"; a
// failed one carries its message, and its differing paths, in full.
func (r *markdown) expect(d *evidence.ExpectData, head, end, indent string) {
	icon := "✅"
	if !d.OK {
		icon = "❌"
	}
	holds, _ := phraseOf(d)
	r.p("%s%s %s %s %s", head, icon, text(d.Label), text(holds), text(short(compact(d.Expected))))
	if !d.OK && d.Message != "" {
		r.p(": %s", text(oneLine(d.Message)))
	}
	r.p("%s", end)
	if !d.OK {
		for _, path := range d.Paths {
			r.p("%s  - %s\n", indent, text(oneLine(path)))
		}
		if d.PathsOmitted > 0 {
			r.p("%s  - … and %d more path%s\n", indent, d.PathsOmitted, plural(d.PathsOmitted))
		}
	}
	r.details(indent+"  ", "actual", block("json", pretty(d.Actual)))
}

// call writes a call as one line, its payload collapsed under it, or a
// reference to the first call with the same payload.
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
	if cs.Args["check"] == false {
		line += ", check=False"
	}
	icon := "✅"
	switch {
	case cf == nil:
		icon, line = "❔", line+": did not finish"
	case cf.Error != "":
		icon, line = "❌", line+": "+text(oneLine(cf.Error))
	}
	r.p("%s%s %s", head, icon, line)
	finAnchor := ""
	if cf != nil {
		if fin.DurationMS != nil {
			r.p(" — %s", duration(*fin.DurationMS))
		}
		finAnchor = anchor(fin.Seq)
	}
	payload := map[string]any{"args": trimArgs(cs.Args)}
	var jsonText string
	if cf != nil {
		if cf.Result != nil {
			payload["result"], jsonText = r.trimResult(cs, cf.Result)
		}
		if cf.Detail != nil {
			payload["detail"] = cf.Detail
		}
		if cf.Error != "" {
			payload["error"] = cf.Error
		}
	}
	key := compact([]any{cs.Surface, cs.Type, cs.Primitive, payload, jsonText})
	if first, seen := r.payloads[key]; seen {
		r.p(", same as %s (%s%s)\n", cite(first), finAnchor, cite(e.Seq))
		return
	}
	r.payloads[key] = e.Seq
	r.p(" (%s%s)\n", finAnchor, cite(e.Seq))
	body := block("json", pretty(payload))
	if jsonText != "" {
		body += "\n" + code("text") + ":\n\n" + block("json", jsonText)
	}
	r.details(indent+"  ", "payload", body)
}

// trimArgs gives a call's args without the engine's timeout=, and
// without check= when it is True.
func trimArgs(args map[string]any) map[string]any {
	out := maps.Clone(args)
	delete(out, "timeout")
	if out["check"] == true {
		delete(out, "check")
	}
	return out
}

// trimResult gives a call's result without the fields its surface type
// marks verbose, and, apart, its text field pretty-printed when that
// holds a JSON object or array.
func (r *markdown) trimResult(cs *evidence.CallStartedData, result any) (any, string) {
	fields, ok := result.(map[string]any)
	if !ok {
		return result, ""
	}
	out := map[string]any{}
	for k, v := range fields {
		if r.verbose == nil || !r.verbose(cs.Type, cs.Primitive, k) {
			out[k] = v
		}
	}
	s, ok := out["text"].(string)
	if !ok {
		return out, ""
	}
	if t := strings.TrimSpace(s); t == "" || t[0] != '{' && t[0] != '[' {
		return out, ""
	}
	var b bytes.Buffer
	if json.Indent(&b, []byte(s), "", "  ") != nil {
		return out, ""
	}
	delete(out, "text")
	return out, b.String()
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

// cut shortens s to 200 characters for a one-line list item; the flow's
// section holds it whole.
func cut(s string) string { return cutTo(s, 200) }

// cutTo shortens s to n characters, marking the cut with "…".
func cutTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// text escapes s for Markdown text, so that nothing in it is taken for
// markup, escaping only what Markdown could misread: a list, quote or
// heading marker at its start, emphasis and strikethrough delimiters that
// could pair, code spans, link brackets, HTML and entities, table pipes,
// math dollars, and a backslash that would escape what follows it.
func text(s string) string {
	rs := []rune(s)
	at := func(i int) rune {
		if i < 0 || i >= len(rs) {
			return ' '
		}
		return rs[i]
	}
	// A leading -, +, > or # would start a list, a quote or a heading,
	// and digits then . or ) an ordered list.
	mark := -1
	if len(rs) > 0 && strings.ContainsRune("-+>#", rs[0]) {
		mark = 0
	} else if n := leadingDigits(s); n > 0 && n < len(s) && (s[n] == '.' || s[n] == ')') {
		mark = n
	}
	dollars := strings.Count(s, "$") > 1
	var b strings.Builder
	for i, c := range rs {
		prev, next := at(i-1), at(i+1)
		esc := i == mark
		switch c {
		case '`', '|':
			esc = true
		case '\\':
			esc = next < 0x80 && unicode.IsPunct(next) || next < 0x80 && unicode.IsSymbol(next)
		case '*', '~':
			// Only a delimiter beside something other than space can open
			// or close.
			esc = !unicode.IsSpace(prev) || !unicode.IsSpace(next)
		case '_':
			// Inside a word, _ never opens or closes emphasis.
			esc = !(isAlnum(prev) && isAlnum(next))
		case ']':
			// [x](y) and [x][y] make links, and [x]: y at the start of a
			// line defines one.
			esc = next == '(' || next == '[' || next == ':' && rs[0] == '['
		case '<':
			esc = next < 0x80 && unicode.IsLetter(next) || next == '/' || next == '!' || next == '?'
		case '&':
			esc = next == '#' || next < 0x80 && unicode.IsLetter(next)
		case '$':
			esc = dollars
		}
		if esc {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

func isAlnum(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }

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
