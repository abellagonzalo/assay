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

// Markdown renders run as a Markdown report laid out like a QA test
// report: a title naming the run and a short header; a warning box, when
// the run ended abnormally, pre-flight found problems or calls skipped TLS
// verification; a table of every flow with its goal and verdict; the
// findings; then a section per flow in run order, each giving what its
// checks expected, what they got, and the evidence. Every item carries the
// anchor of the event it renders, e<seq>, and ends citing it. A run with
// no run_finished renders as incomplete, and each of its cleanups with no
// recorded outcome as an "outcome unknown" finding listing its leftovers.
//
// Call payloads are trimmed: verbose says which result fields to leave
// out, and the engine's timeout= and a check=True are dropped. render
// gives a call's body from its surface type's render hook.
func Markdown(run *evidence.Run, summarize Summarize, verbose Verbose, render Render) []byte {
	r := newMarkdown(run, summarize, verbose, render)
	r.title()
	r.header()
	r.warnings()
	r.table()
	r.findings()
	for _, f := range r.flows {
		r.flow(f)
	}
	for _, id := range r.unstarted() {
		r.unstartedFlow(id)
	}
	r.p("<sub>Payloads are trimmed here; the full data is in %s.</sub>\n", code(evidence.EventsFile))
	return []byte(r.b.String())
}

// newMarkdown makes a report of run, before any of it is written.
func newMarkdown(run *evidence.Run, summarize Summarize, verbose Verbose, render Render) *markdown {
	return &markdown{index: newIndex(run), summarize: summarize, verbose: verbose, render: render, payloads: map[string]int64{}}
}

type markdown struct {
	*index
	b         strings.Builder
	summarize Summarize
	verbose   Verbose
	render    Render
	// payloads gives the call_started seq of the first call with each
	// trimmed payload.
	payloads map[string]int64
}

// title writes the report's H1, naming the run.
func (r *markdown) title() {
	if r.started == nil {
		r.p("# QA report\n\n")
		return
	}
	r.p("# QA report: run %s\n\n", text(r.started.Payload.(*evidence.RunStartedData).RunID))
}

// warnings writes, in a warning box, how the run ended when not normally,
// the pre-flight problems and any insecure TLS; or nothing when there is
// none of these.
func (r *markdown) warnings() {
	before := r.b.String()
	r.b.Reset()
	switch {
	case r.finished == nil:
		r.p("- ⛔ incomplete: no run_finished\n")
	case r.preflightFailed():
		r.p("- ⛔ pre-flight failed, so no flow ran\n")
	default:
		if fd := r.finished.Payload.(*evidence.RunFinishedData); fd.Outcome == evidence.OutcomeAborted {
			r.p("- ⛔ aborted: %s\n", text(oneLine(fd.Reason)))
		}
	}
	for _, e := range r.problems {
		r.problem(e, "")
	}
	r.insecure()
	box := r.b.String()
	r.b.Reset()
	r.b.WriteString(before)
	if box == "" {
		return
	}
	r.p("> [!WARNING]\n")
	for _, l := range strings.Split(strings.TrimSuffix(box, "\n"), "\n") {
		r.p("%s\n", strings.TrimRight("> "+l, " "))
	}
	r.p("\n")
}

// verdictWord gives a flow's verdict as an icon and a word; "" is a flow
// that did not finish.
func verdictWord(v evidence.Verdict) string {
	switch v {
	case evidence.VerdictPass:
		return "✅ pass"
	case evidence.VerdictFail:
		return "❌ fail"
	case evidence.VerdictError:
		return "⚠️ error"
	case evidence.VerdictSkipped:
		return "⏭️ skipped"
	}
	return "❔ unfinished"
}

// table writes a row per flow of the run: a link to its section, its goal
// and its verdict.
func (r *markdown) table() {
	if len(r.flows) == 0 && len(r.unstarted()) == 0 {
		return
	}
	r.p("| Flow | Goal | Verdict |\n|---|---|---|\n")
	for _, f := range r.flows {
		goal := "—"
		if g := leadLine(f.description()); g != "" {
			goal = text(cut(g))
		}
		r.p("| %s | %s | %s |\n", flowLink(f.id), goal, verdictWord(f.verdict()))
	}
	for _, id := range r.unstarted() {
		r.p("| %s | — | %s |\n", flowLink(id), verdictWord(evidence.VerdictSkipped))
	}
	r.p("\n")
}

// leadLine gives the first non-blank line of s, trimmed.
func leadLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// docstring writes a flow's docstring in full as a quote, if it has one.
func (r *markdown) docstring(f *flowEvents) {
	d := strings.TrimSpace(f.description())
	if d == "" {
		return
	}
	for _, l := range strings.Split(d, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			r.p(">\n")
		} else {
			r.p("> %s\n", text(l))
		}
	}
	r.p("\n")
}

// unstartedFlow writes the section of a flow run_started names that never
// started: skipped by a failed pre-flight, or not reached by an incomplete
// run.
func (r *markdown) unstartedFlow(id string) {
	why := "not started, the run did not finish"
	if r.preflightFailed() {
		why = "pre-flight failed"
	}
	r.p("## %s%s — %s\n\nSkipped: %s\n\n", flowAnchor(id), text(id), verdictWord(evidence.VerdictSkipped), why)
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
		r.p("- **Insecure TLS:** surface %s skipped certificate verification on %d call%s, first %s.\n", code(s), n, plural(n), cite(calls[s][0]))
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
		r.p("- ⚠️ %s%s: %s (%s)\n", anchor(e.Seq), flowLink(e.Flow), r.finding(fd), cite(e.Seq))
		r.leftovers(fd.Leftovers)
	}
	for _, e := range unrecorded {
		dr := e.Payload.(*evidence.DeferRegisteredData)
		r.p("- ⚠️ %s: cleanup %s (registered %s) outcome unknown: %s\n", flowLink(e.Flow), r.cleanupCall(dr), cite(e.Seq), text(noOutcome))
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

var severityIcon = map[evidence.Severity]string{
	evidence.SeverityError:   "❌",
	evidence.SeverityWarning: "⚠️",
	evidence.SeverityHint:    "💡",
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

// flow writes a flow's section: its verdict and docstring, what its
// checks expected and what they got, then the evidence, closed when the
// flow passed.
func (r *markdown) flow(f *flowEvents) {
	v := f.verdict()
	r.p("## %s%s — %s\n\n", flowAnchor(f.id), text(f.id), verdictWord(v))
	r.docstring(f)
	us, cleanup := units(f)
	if v == evidence.VerdictSkipped {
		ff := f.finished.Payload.(*evidence.FlowFinishedData)
		r.p("%sSkipped: %s (%s)\n\n", anchor(f.finished.Seq), text(oneLine(ff.Reason)), cite(f.finished.Seq))
		r.cleanup(cleanup)
		return
	}
	r.results(f, us)
	if len(us) == 0 && len(cleanup) == 0 {
		return
	}
	if v == evidence.VerdictPass {
		r.p("<details>\n<summary>Evidence</summary>\n\n")
		for _, u := range us {
			r.unit(u, false)
		}
		r.cleanup(cleanup)
		r.blank()
		r.p("</details>\n\n")
		return
	}
	r.p("**Evidence**\n\n")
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

// checks gives a flow's checks in run order: its expectations and polls
// in setup and verify, leaving out those made inside a poll's attempts.
func checks(f *flowEvents) []evidence.Event {
	var out []evidence.Event
	for _, e := range f.events {
		if e.Phase == "" || e.Attempt > 0 {
			continue
		}
		if e.Type == evidence.Expect || e.Type == evidence.PollStarted {
			out = append(out, e)
		}
	}
	return out
}

// results writes the Expected result list, one item per check, and the
// Actual result list in the same numbering, ended by what stopped a flow
// that errored or did not finish; then the steps not reached.
func (r *markdown) results(f *flowEvents, us []unit) {
	cs := checks(f)
	r.p("**Expected result**\n\n")
	if len(cs) == 0 {
		r.p("_No checks._\n\n")
	}
	for i, c := range cs {
		r.p("%d. %s\n", i+1, r.expected(c))
	}
	r.blank()
	r.p("**Actual result**\n\n")
	n := 0
	item := func() (prefix, indent string) {
		n++
		prefix = fmt.Sprintf("%d. ", n)
		return prefix, strings.Repeat(" ", len(prefix))
	}
	failed := false
	for _, c := range cs {
		prefix, indent := item()
		if !r.actual(f, c, prefix, indent) {
			failed = true
		}
	}
	switch v := f.verdict(); {
	case v == evidence.VerdictError, v == evidence.VerdictFail && !failed:
		prefix, indent := item()
		r.stopped(f, prefix, indent)
	case v == "":
		prefix, _ := item()
		r.p("%s❔ unfinished: no flow_finished\n", prefix)
	}
	if n == 0 {
		r.p("_No checks._\n")
	}
	r.blank()
	var skipped []string
	for _, u := range us {
		if u.kind == unitNotReached {
			skipped = append(skipped, fmt.Sprintf("Step: %s (%s)", text(oneLine(u.start.Step)), cite(u.start.Seq)))
		}
	}
	if len(skipped) > 0 {
		r.p("Not reached: %s\n\n", strings.Join(skipped, ", "))
	}
}

// expected words what a check expects: an expectation as its label and
// matcher phrase, or, without a label, its phrase and where it is; a poll
// as what it waits for.
func (r *markdown) expected(c evidence.Event) string {
	switch d := c.Payload.(type) {
	case *evidence.ExpectData:
		holds, _ := phraseOf(d)
		phrase := text(holds) + " " + text(short(compact(d.Expected)))
		if d.Label != "" {
			return text(d.Label) + ": " + phrase
		}
		if loc := expectLocation(d); loc != "" {
			return phrase + " at " + code(loc)
		}
		return phrase
	case *evidence.PollStartedData:
		s := fmt.Sprintf("poll every %s for up to %s matches", text(d.Interval), text(d.Timeout))
		if !d.Check {
			s += " (check=False)"
		}
		return s
	}
	return text(string(c.Type))
}

// expectLocation gives where an expectation is, file:line, or "".
func expectLocation(d *evidence.ExpectData) string {
	if d.File == "" || d.Line <= 0 {
		return d.File
	}
	return fmt.Sprintf("%s:%d", d.File, d.Line)
}

// checkName names an expectation in its actual result: its label, or
// where it is.
func checkName(d *evidence.ExpectData) string {
	if d.Label != "" {
		return text(d.Label)
	}
	if loc := expectLocation(d); loc != "" {
		return code(loc)
	}
	return text(matcher(d))
}

// actual writes what a check got as a list item starting with prefix,
// with what explains a failure nested under it by indent; it says whether
// the check passed.
func (r *markdown) actual(f *flowEvents, c evidence.Event, prefix, indent string) bool {
	switch d := c.Payload.(type) {
	case *evidence.ExpectData:
		if d.OK {
			r.p("%s✅ %s: %s (%s)\n", prefix, checkName(d), text(short(compact(d.Actual))), cite(c.Seq))
			return true
		}
		_, want := phraseOf(d)
		if want != "" {
			want += " "
		}
		want += short(compact(d.Expected))
		r.p("%s❌ %s: got %s (expected %s) (%s)\n", prefix, checkName(d), text(short(compact(d.Actual))), text(want), cite(c.Seq))
		for _, path := range d.Paths {
			r.p("%s- %s\n", indent, text(oneLine(path)))
		}
		if d.PathsOmitted > 0 {
			r.p("%s- … and %d more path%s\n", indent, d.PathsOmitted, plural(d.PathsOmitted))
		}
		r.p("\n")
		for _, l := range strings.Split(strings.TrimSuffix(block("json", pretty(d.Actual)), "\n"), "\n") {
			r.p("%s%s\n", indent, l)
		}
		r.p("\n")
		if fin := f.producer(d); fin != nil {
			r.culpritCall(fin, indent)
		}
		return false
	case *evidence.PollStartedData:
		var pf *evidence.PollFinishedData
		for _, e := range f.events {
			if isPollEnd(e, c.Seq) {
				pf = e.Payload.(*evidence.PollFinishedData)
				break
			}
		}
		switch {
		case pf == nil:
			r.p("%s❔ poll: did not finish (%s)\n", prefix, cite(c.Seq))
			return true
		case pf.Outcome == evidence.PollMatched:
			r.p("%s✅ poll: matched on attempt %d", prefix, pf.Attempts)
			if pf.Value != "" {
				r.p(", %s", code(pf.Value))
			}
			r.p(" (%s)\n", cite(c.Seq))
			return true
		}
		icon := "❌"
		if !d.Check && pf.Outcome == evidence.PollExhausted {
			icon = "➖"
		}
		r.p("%s%s poll: %s after %d attempt%s", prefix, icon, pf.Outcome, pf.Attempts, plural(pf.Attempts))
		if pf.Value != "" {
			r.p(", last value %s", code(pf.Value))
		}
		if pf.Error != "" {
			r.p(": %s", text(oneLine(pf.Error)))
		}
		r.p(" (%s)\n", cite(c.Seq))
		return icon != "❌"
	}
	return true
}

// stopped writes what ended a flow that errored, or failed with no failed
// check, as a list item, with the call that failed nested under it.
func (r *markdown) stopped(f *flowEvents, prefix, indent string) {
	ff := f.finished.Payload.(*evidence.FlowFinishedData)
	cause := r.cause(f)
	at := f.finished.Seq
	var call *evidence.Event
	if cause != nil {
		at = cause.Seq
		if cf, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			at, call = cf.Call, cause
		}
	}
	head := "❌ fail"
	if ff.Verdict == evidence.VerdictError {
		head = "⚠️ error"
		if ff.Kind != "" {
			head += " (" + text(string(ff.Kind)) + ")"
		}
	}
	r.p("%s%s: %s (%s)\n", prefix, head, text(oneLine(ff.Reason)), cite(at))
	if call != nil {
		r.culpritCall(call, indent)
	}
}

// culpritCall writes, nested by indent, the call a call_finished ends:
// its one-line summary, cited, and its payload collapsed.
func (r *markdown) culpritCall(fin *evidence.Event, indent string) {
	cf := fin.Payload.(*evidence.CallFinishedData)
	start, ok := r.events[cf.Call]
	if !ok {
		return
	}
	cs, ok := start.Payload.(*evidence.CallStartedData)
	if !ok {
		return
	}
	v := r.viewCall(start, cs)
	r.p("%s- %s (%s)\n", indent, v.line, cite(start.Seq))
	r.details(indent+"  ", "payload", v.body)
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
	r.p("%s- %sattempt %d at %s: %s", indent, anchor(last.Seq), last.Attempt, duration(pa.ElapsedMS), state)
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

// callView is a call as a report shows it: one line with its outcome,
// the call_finished that ends it, and its trimmed payload, with the key
// that tells calls with the same payload apart.
type callView struct {
	line string
	fin  *evidence.Event
	body string
	key  string
}

// viewCall gives how the report shows the call e starts.
func (r *markdown) viewCall(e evidence.Event, cs *evidence.CallStartedData) callView {
	var cf *evidence.CallFinishedData
	var v callView
	for _, x := range r.after(e) {
		if d, ok := x.Payload.(*evidence.CallFinishedData); ok && d.Call == e.Seq {
			cf, v.fin = d, &x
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
	v.line = icon + " " + line
	if v.fin != nil && v.fin.DurationMS != nil {
		v.line += " — " + duration(*v.fin.DurationMS)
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
	v.key = compact([]any{cs.Surface, cs.Type, cs.Primitive, payload, jsonText})
	v.body = block("json", pretty(payload))
	if jsonText != "" {
		v.body += "\n" + code("text") + ":\n\n" + block("json", jsonText)
	}
	return v
}

// call writes a call as one line, its payload collapsed under it, or a
// reference to the first call with the same payload.
func (r *markdown) call(e evidence.Event, cs *evidence.CallStartedData, head, indent string) {
	v := r.viewCall(e, cs)
	r.p("%s%s", head, v.line)
	finAnchor := ""
	if v.fin != nil {
		finAnchor = anchor(v.fin.Seq)
	}
	if first, seen := r.payloads[v.key]; seen {
		r.p(", same as %s (%s%s)\n", cite(first), finAnchor, cite(e.Seq))
		return
	}
	r.payloads[v.key] = e.Seq
	r.p(" (%s%s)\n", finAnchor, cite(e.Seq))
	r.details(indent+"  ", "payload", v.body)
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
