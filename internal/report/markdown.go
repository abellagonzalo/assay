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
	"unicode"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flowdoc"
	"github.com/abellagonzalo/assay/surface"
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
// verification; a table of every flow, numbered F1…Fn in the order
// run_started lists them, with its goal and verdict; the findings; a
// Contents list linking each flow's section; then a section per flow,
// anchored f<n>, giving its steps, what its checks expected, what they
// got, and its evidence grouped to match the steps.
// The evidence is a numbered exhibit, E1…En, anchored f<n>-e<m>, for each
// call, log and poll, and a compact line for anything else; results and
// findings cite the exhibits, and each exhibit names the event it shows.
// A run with no run_finished renders as incomplete, and each of its
// cleanups with no recorded outcome as an "outcome unknown" finding
// listing its leftovers.
//
// summarize gives a call's automatic title, when it has no title=, and
// render its body from its surface type's render hook; a call without one
// shows its args, without the engine's timeout=, title= and a check=True,
// and its result, without the fields verbose names.
func Markdown(run *evidence.Run, summarize Summarize, verbose Verbose, render Render) []byte {
	r := newMarkdown(run, summarize, verbose, render)
	r.title()
	r.header()
	r.warnings()
	r.table()
	r.findings()
	r.contents()
	for _, id := range r.order {
		if f := r.flowByID[id]; f != nil {
			r.flow(f)
		} else {
			r.unstartedFlow(id)
		}
	}
	r.p("<sub>Exhibits leave out the engine's own arguments; the full evidence is in %s, and %s prints event #N.</sub>\n", code(evidence.EventsFile), code("assay show eN"))
	return []byte(r.b.String())
}

// newMarkdown makes a report of run, before any of it is written.
func newMarkdown(run *evidence.Run, summarize Summarize, verbose Verbose, render Render) *markdown {
	r := &markdown{index: newIndex(run), summarize: summarize, verbose: verbose, render: render}
	r.numberFlows()
	r.numberExhibits()
	return r
}

// numberExhibits numbers each flow's exhibits E1…En, running on through
// setup, verify and cleanup: one for each call, log and poll. The calls
// and logs made in a poll's attempts are part of the poll's exhibit. It
// also notes the calls whose exhibits show a failure: a call that
// failed, or that produced the value of a failed expectation.
func (r *markdown) numberExhibits() {
	r.exhibit = map[int64]int{}
	r.failed = map[int64]string{}
	for _, f := range r.flows {
		n, poll := 0, 0
		for _, e := range f.events {
			switch d := e.Payload.(type) {
			case *evidence.CallStartedData, *evidence.LogData, *evidence.PollStartedData:
				if e.Attempt > 0 && poll > 0 {
					r.exhibit[e.Seq] = poll
					continue
				}
				n++
				r.exhibit[e.Seq] = n
				if e.Type == evidence.PollStarted {
					poll = n
				}
			case *evidence.CallFinishedData:
				if d.Error != "" {
					r.failed[d.Call] = "❌ " + text(oneLine(d.Error))
				}
			case *evidence.ExpectData:
				if !d.OK && d.Call != 0 && r.failed[d.Call] == "" {
					r.failed[d.Call] = "❌ " + checkName(d) + " failed"
				}
			}
		}
	}
}

// numberFlows numbers the flows the report has a section for F1…Fn: those
// run_started lists, in its order, then any others in the order they
// started. The numbers belong to the report, not to the flows.
func (r *markdown) numberFlows() {
	r.flowByID = map[string]*flowEvents{}
	rendered := map[string]bool{}
	for _, f := range r.flows {
		r.flowByID[f.id] = f
		rendered[f.id] = true
	}
	for _, id := range r.unstarted() {
		rendered[id] = true
	}
	r.number = map[string]int{}
	add := func(id string) {
		if rendered[id] && r.number[id] == 0 {
			r.order = append(r.order, id)
			r.number[id] = len(r.order)
		}
	}
	if r.started != nil {
		for _, id := range r.started.Payload.(*evidence.RunStartedData).Flows {
			add(id)
		}
	}
	for _, f := range r.flows {
		add(f.id)
	}
}

type markdown struct {
	*index
	b         strings.Builder
	summarize Summarize
	verbose   Verbose
	render    Render
	// exhibit gives the number of the exhibit that holds each call_started,
	// log and poll_started, by seq; failed gives why the exhibits of the
	// calls that show a failure are marked so.
	exhibit map[int64]int
	failed  map[int64]string
	// order are the ids of the flows the report has a section for, in
	// F-number order; number gives each its F-number.
	order    []string
	number   map[string]int
	flowByID map[string]*flowEvents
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
	if len(r.order) == 0 {
		return
	}
	r.p("| # | Flow | Goal | Verdict |\n|---|---|---|---|\n")
	for _, id := range r.order {
		goal, v := r.summary(id)
		if goal == "" {
			goal = "—"
		} else {
			goal = text(goal)
		}
		r.p("| %s | %s | %s | %s |\n", r.flowLink(id), text(id), goal, verdictWord(v))
	}
	r.p("\n")
}

// contents writes a line per flow linking to its section by its
// F-number, id and goal, followed by its verdict.
func (r *markdown) contents() {
	if len(r.order) == 0 {
		return
	}
	r.p("## Contents\n\n")
	for _, id := range r.order {
		goal, v := r.summary(id)
		label := fmt.Sprintf("F%d: %s", r.number[id], id)
		if goal != "" {
			label += " — " + goal
		}
		r.p("- [%s](#f%d) %s\n", linkText(label), r.number[id], verdictWord(v))
	}
	r.p("\n")
}

// summary gives a flow's goal, cut short and unescaped, or "" when it
// has none, and its verdict; a flow that never started is skipped.
func (r *markdown) summary(id string) (goal string, v evidence.Verdict) {
	f := r.flowByID[id]
	if f == nil {
		return "", evidence.VerdictSkipped
	}
	if g := f.doc().Goal; g != "" {
		goal = cut(g)
	}
	return goal, f.verdict()
}

// docSections writes, under a flow's heading, the prose of its docstring
// after the goal, then its sections: the Requirement, the Pre-conditions
// numbered, the Test data, with each uid setup minted and each clock it
// pinned after the author's items, and the Notes. Sections the author
// left out, and Test data when setup recorded nothing either, are left out.
func (r *markdown) docSections(f *flowEvents, d flowdoc.Doc) {
	for _, p := range d.Prose {
		r.p("%s\n\n", text(p))
	}
	inline := func(label string, s flowdoc.Section) {
		switch {
		case len(s.Items) > 0:
			r.p("**%s**\n\n", label)
			for _, it := range s.Items {
				r.p("- %s\n", text(it))
			}
			r.p("\n")
		case s.Text != "":
			r.p("**%s:** %s\n\n", label, paragraphs(s.Text))
		}
	}
	list := func(label string, items []string, numbered bool) {
		if len(items) == 0 {
			return
		}
		r.p("**%s**\n\n", label)
		for i, it := range items {
			if numbered {
				r.p("%d. %s\n", i+1, it)
			} else {
				r.p("- %s\n", it)
			}
		}
		r.p("\n")
	}
	inline(flowdoc.Requirement, d.Sections[flowdoc.Requirement])
	list(flowdoc.Preconditions, texts(d.Sections[flowdoc.Preconditions]), true)
	data := texts(d.Sections[flowdoc.TestData])
	for _, e := range f.setupRecords() {
		switch p := e.Payload.(type) {
		case *evidence.UIDData:
			data = append(data, "uid "+code(p.Prefix)+" → "+code(p.UID))
		case *evidence.ClockData:
			data = append(data, "clock → "+code(clock(p)))
		}
	}
	list(flowdoc.TestData, data, false)
	inline(flowdoc.Notes, d.Sections[flowdoc.Notes])
}

// clock gives the time a clock event recorded, in UTC to the millisecond.
func clock(d *evidence.ClockData) string {
	return d.Time.UTC().Format("2006-01-02 15:04:05.000Z")
}

// texts gives a section's items, or its text as one item, escaped for
// Markdown.
func texts(s flowdoc.Section) []string {
	var out []string
	for _, it := range s.Items {
		out = append(out, text(it))
	}
	if len(out) == 0 && s.Text != "" {
		out = append(out, paragraphs(s.Text))
	}
	return out
}

// paragraphs gives text of blank-line separated paragraphs on one line,
// escaped for Markdown, so it can follow a label or start a list item.
func paragraphs(s string) string {
	var out []string
	for _, p := range strings.Split(s, "\n\n") {
		out = append(out, text(p))
	}
	return strings.Join(out, " ")
}

// unstartedFlow writes the section of a flow run_started names that never
// started: skipped by a failed pre-flight, or not reached by an incomplete
// run.
func (r *markdown) unstartedFlow(id string) {
	why := "not started, the run did not finish"
	if r.preflightFailed() {
		why = "pre-flight failed"
	}
	r.p("## %s — %s\n\nSkipped: %s\n\n", r.flowHeading(id), verdictWord(evidence.VerdictSkipped), why)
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
		r.p("- **Insecure TLS:** surface %s skipped certificate verification on %d call%s, first %s.\n", code(s), n, plural(n), r.cite(calls[s][0], ""))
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
		r.p("- ⚠️ %s %s: %s · %s\n", r.flowLink(e.Flow), text(e.Flow), r.finding(fd), event(e.Seq))
		r.leftovers(fd.Leftovers)
	}
	for _, e := range unrecorded {
		dr := e.Payload.(*evidence.DeferRegisteredData)
		r.p("- ⚠️ %s %s: cleanup %s (registered %s) outcome unknown: %s\n", r.flowLink(e.Flow), text(e.Flow), r.cleanupCall(dr), event(e.Seq), text(noOutcome))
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
	line := fmt.Sprintf("cleanup %s (registered %s) %s %s", r.cleanupCall(dr), event(fd.Defer), how, event(fd.Cleanup))
	if cf.Error != "" {
		line += ": " + text(oneLine(cf.Error))
	}
	var cites []string
	for _, call := range r.failedIn(fd.Cleanup) {
		cites = append(cites, r.cite(call, ""))
	}
	if len(cites) > 0 {
		line += " (" + strings.Join(cites, ", ") + ")"
	}
	return line
}

// failedIn gives the call_started seqs of the calls that failed during
// the cleanup that cleanup_finished at seq ends: those made after the
// cleanup before it ended.
func (r *markdown) failedIn(cleanup int64) []int64 {
	f := r.flowByID[r.events[cleanup].Flow]
	if f == nil {
		return nil
	}
	var calls []int64
	for _, e := range f.events {
		if e.Seq >= cleanup {
			break
		}
		switch d := e.Payload.(type) {
		case *evidence.CleanupFinishedData:
			calls = nil
		case *evidence.CallFinishedData:
			if e.Phase == "" && d.Error != "" {
				calls = append(calls, d.Call)
			}
		}
	}
	return calls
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
	r.p("%s- %s%s: %s", indent, icon, pd.Severity, text(oneLine(pd.Message)))
	if loc := location(pd); loc != "" {
		r.p(" at %s", code(loc))
	}
	r.p(" — %s · %s\n", code(pd.Code), event(e.Seq))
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
				// The engine notes work before verify's first step, then
				// starts the implicit step that holds it.
				if d, ok := e.Payload.(*evidence.StepStartedData); ok && d.Implicit && cur != nil && cur.kind == unitPreamble {
					cur.kind, cur.start = unitStep, &e
					continue
				}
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

// stepTitle gives a step's title as the Steps list and its heading show
// it; the implicit step has none.
func (u unit) stepTitle() string {
	if d, ok := u.start.Payload.(*evidence.StepStartedData); ok && d.Implicit {
		return "_untitled_"
	}
	return text(oneLine(u.start.Step))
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

// flow writes a flow's section: its heading and docstring, its steps,
// what its checks expected and what they got, then its evidence, grouped
// to match the steps.
func (r *markdown) flow(f *flowEvents) {
	v := f.verdict()
	heading := r.flowHeading(f.id)
	d := f.doc()
	if d.Goal != "" {
		heading += " — " + text(cut(d.Goal))
	}
	r.p("## %s — %s\n\n", heading, verdictWord(v))
	r.docSections(f, d)
	us, cleanup := units(f)
	if v == evidence.VerdictSkipped {
		ff := f.finished.Payload.(*evidence.FlowFinishedData)
		r.p("Skipped: %s (%s)\n\n", text(oneLine(ff.Reason)), event(f.finished.Seq))
		r.cleanup(f, cleanup)
		return
	}
	r.steps(us)
	r.results(f)
	if len(us) == 0 && len(cleanup) == 0 {
		return
	}
	r.p("**Evidence**\n\n")
	cause := r.cause(f)
	at := -1
	if v != evidence.VerdictPass {
		at = failing(us, cause)
	}
	step := 0
	for i, u := range us {
		if u.kind == unitStep || u.kind == unitNotReached {
			step++
		}
		stopped := i == at && f.finished != nil && (cause == nil || !u.holds(cause.Seq))
		r.unit(f, u, step, stopped)
		if stopped {
			r.reason(f)
		}
	}
	if at < 0 && v != evidence.VerdictPass && f.finished != nil {
		r.reason(f)
	}
	r.cleanup(f, cleanup)
}

// steps writes the Steps list: a line naming what setup did, then the
// titles of verify's steps, numbered, those not reached struck through.
func (r *markdown) steps(us []unit) {
	var setup []string
	hasSetup := false
	var list []string
	for _, u := range us {
		switch u.kind {
		case unitSetup:
			hasSetup = true
			for _, e := range u.events {
				if _, ok := r.exhibit[e.Seq]; ok && e.Attempt == 0 {
					setup = append(setup, r.exhibitTitle(e))
				}
			}
		case unitStep:
			list = append(list, fmt.Sprintf("%d. %s", len(list)+1, u.stepTitle()))
		case unitNotReached:
			list = append(list, fmt.Sprintf("%d. ~~%s~~", len(list)+1, u.stepTitle()))
		}
	}
	if !hasSetup && len(list) == 0 {
		return
	}
	r.p("**Steps**\n\n")
	if hasSetup {
		did := "no calls"
		if len(setup) > 0 {
			did = strings.Join(setup, "; ")
		}
		r.p("Setup: %s\n\n", did)
	}
	if len(list) > 0 {
		r.p("%s\n\n", strings.Join(list, "\n"))
	}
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
// that errored or did not finish.
func (r *markdown) results(f *flowEvents) {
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
		prefix, _ := item()
		r.stopped(f, prefix)
	case v == "":
		prefix, _ := item()
		r.p("%s❔ unfinished: no flow_finished\n", prefix)
	}
	if n == 0 {
		r.p("_No checks._\n")
	}
	r.blank()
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

// expectCite cites what backs an expectation: the exhibit of the call
// that produced the value it judged, or the expectation's own event.
func (r *markdown) expectCite(c evidence.Event, d *evidence.ExpectData) string {
	if _, ok := r.exhibit[d.Call]; ok {
		return r.cite(d.Call, c.Flow)
	}
	return event(c.Seq)
}

// actual writes what a check got as a list item starting with prefix,
// with what explains a failure nested under it by indent; it says whether
// the check passed.
func (r *markdown) actual(f *flowEvents, c evidence.Event, prefix, indent string) bool {
	switch d := c.Payload.(type) {
	case *evidence.ExpectData:
		if d.OK {
			r.p("%s✅ %s: %s (%s)\n", prefix, checkName(d), text(short(compact(d.Actual))), r.expectCite(c, d))
			return true
		}
		_, want := phraseOf(d)
		if want != "" {
			want += " "
		}
		want += short(compact(d.Expected))
		r.p("%s❌ %s: got %s (expected %s) (%s)\n", prefix, checkName(d), text(short(compact(d.Actual))), text(want), r.expectCite(c, d))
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
		return false
	case *evidence.PollStartedData:
		pf := r.pollEnd(f, c.Seq)
		switch {
		case pf == nil:
			r.p("%s❔ poll: did not finish (%s)\n", prefix, r.cite(c.Seq, f.id))
			return true
		case pf.Outcome == evidence.PollMatched:
			r.p("%s✅ poll: matched on attempt %d", prefix, pf.Attempts)
			if pf.Value != "" {
				r.p(", %s", code(pf.Value))
			}
			r.p(" (%s)\n", r.cite(c.Seq, f.id))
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
		r.p(" (%s)\n", r.cite(c.Seq, f.id))
		return icon != "❌"
	}
	return true
}

// pollEnd gives the poll_finished of the poll started at seq, or nil.
func (r *markdown) pollEnd(f *flowEvents, seq int64) *evidence.PollFinishedData {
	for _, e := range f.events {
		if isPollEnd(e, seq) {
			return e.Payload.(*evidence.PollFinishedData)
		}
	}
	return nil
}

// stopped writes what ended a flow that errored, or failed with no failed
// check, as a list item citing the exhibit of the call that failed.
func (r *markdown) stopped(f *flowEvents, prefix string) {
	ff := f.finished.Payload.(*evidence.FlowFinishedData)
	cause := r.cause(f)
	at := f.finished.Seq
	if cause != nil {
		at = cause.Seq
		if cf, ok := cause.Payload.(*evidence.CallFinishedData); ok {
			at = cf.Call
		}
	}
	head := "❌ fail"
	if ff.Verdict == evidence.VerdictError {
		head = "⚠️ error"
		if ff.Kind != "" {
			head += " (" + text(string(ff.Kind)) + ")"
		}
	}
	r.p("%s%s: %s (%s)\n", prefix, head, text(oneLine(ff.Reason)), r.cite(at, f.id))
}

// reason writes, on the unit where a flow stopped, its reason in full,
// when no event there gives it.
func (r *markdown) reason(f *flowEvents) {
	ff := f.finished.Payload.(*evidence.FlowFinishedData)
	if ff.Reason == "" {
		return
	}
	r.p("- ❌ %s · %s\n\n", text(oneLine(ff.Reason)), event(f.finished.Seq))
}

// unit writes one unit of a flow's evidence under its heading, numbered
// step when it is a step; stopped says the flow's reason follows it.
func (r *markdown) unit(f *flowEvents, u unit, step int, stopped bool) {
	r.blank()
	switch u.kind {
	case unitSetup:
		r.p("### Setup%s\n\n", endDuration(u.end))
	case unitPreamble:
		r.p("### Verify\n\n")
	case unitStep:
		r.p("### Step %d: %s%s\n\n", step, u.stepTitle(), endDuration(u.end))
	case unitNotReached:
		r.p("### ~~Step %d: %s~~ — not reached\n\n", step, u.stepTitle())
		return
	}
	before := r.b.Len()
	r.items(f, u.events)
	if r.b.Len() == before && !stopped {
		if len(u.events) == 0 {
			r.p("Nothing was recorded.\n\n")
		} else {
			r.p("Only checks, given under Actual result.\n\n")
		}
	}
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

// cleanup writes a flow's cleanups: the exhibits of each, then a line
// with its outcome.
func (r *markdown) cleanup(f *flowEvents, events []evidence.Event) {
	if len(events) == 0 {
		return
	}
	var took int64
	timed := false
	for _, e := range events {
		if e.Type == evidence.CleanupFinished && e.DurationMS != nil {
			took += *e.DurationMS
			timed = true
		}
	}
	r.blank()
	r.p("### Cleanup")
	if timed {
		r.p(" — %s", duration(took))
	}
	r.p("\n\n")
	r.items(f, events)
	r.blank()
}

// items writes a unit's events: an exhibit for each call, log and poll,
// a compact line for each other event, and nothing for its expectations,
// which its Actual result gives.
func (r *markdown) items(f *flowEvents, events []evidence.Event) {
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
			r.poll(e, events[i+1:end], fin)
			i = end
			continue
		}
		r.item(e, true)
	}
}

func isPollEnd(e evidence.Event, poll int64) bool {
	pf, ok := e.Payload.(*evidence.PollFinishedData)
	return ok && pf.Poll == poll
}

// exhibitHead writes the heading of the exhibit of the event seq, titled
// title, marked ❌ when failed; or, inside a poll's exhibit, where seq
// has no number of its own, title as a bold line.
func (r *markdown) exhibitHead(seq int64, title string, failed, numbered bool) {
	mark := ""
	if failed {
		mark = "❌ "
	}
	r.blank()
	if !numbered {
		r.p("**%s%s**\n\n", mark, title)
		return
	}
	fn, n := r.number[r.events[seq].Flow], r.exhibit[seq]
	r.p("#### <a id=\"f%d-e%d\"></a>%sE%d: %s\n\n", fn, n, mark, n, title)
}

// meta writes an exhibit's metadata line.
func (r *markdown) meta(e evidence.Event, facts ...string) {
	head := []string{"🤖 " + event(e.Seq), e.TS.UTC().Format("15:04:05")}
	var all []string
	for _, s := range append(head, facts...) {
		if s != "" {
			all = append(all, s)
		}
	}
	r.p("%s\n\n", strings.Join(all, " · "))
}

// poll writes a poll as one exhibit: its last attempt in full, the
// earlier ones collapsed.
func (r *markdown) poll(start evidence.Event, inner []evidence.Event, fin *evidence.Event) {
	ps := start.Payload.(*evidence.PollStartedData)
	title := r.exhibitTitle(start)
	var facts []string
	failed := false
	if fin != nil {
		pf := fin.Payload.(*evidence.PollFinishedData)
		title += fmt.Sprintf(": %s after %d attempt%s", pf.Outcome, pf.Attempts, plural(pf.Attempts))
		failed = pf.Outcome != evidence.PollMatched && ps.Check
		if fin.DurationMS != nil {
			facts = append(facts, duration(*fin.DurationMS))
		}
		if pf.Value != "" {
			facts = append(facts, "last value "+code(pf.Value))
		}
		if pf.Error != "" {
			facts = append(facts, "❌ "+text(oneLine(pf.Error)))
		}
	} else {
		title += ": did not finish"
	}
	if !ps.Check {
		facts = append(facts, "check=False")
	}
	r.exhibitHead(start.Seq, title, failed, true)
	r.meta(start, facts...)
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
	if len(attempts) > 1 {
		earlier := attempts[:len(attempts)-1]
		r.p("<details>\n<summary>%d earlier attempt%s</summary>\n\n", len(earlier), plural(len(earlier)))
		for _, a := range earlier {
			r.attempt(a)
		}
		r.blank()
		r.p("</details>\n\n")
	}
	r.attempt(attempts[len(attempts)-1])
}

// attempt writes one poll attempt and, under it, the events made during it.
func (r *markdown) attempt(events []evidence.Event) {
	last := events[len(events)-1]
	pa, ok := last.Payload.(*evidence.PollAttemptData)
	if !ok {
		for _, e := range events {
			r.item(e, false)
		}
		return
	}
	state := "not matched"
	if pa.Matched {
		state = "matched"
	}
	r.blank()
	r.p("_Attempt %d_ at %s: %s", last.Attempt, duration(pa.ElapsedMS), state)
	if pa.Value != "" {
		r.p(", value %s", code(pa.Value))
	}
	if pa.Failure != "" {
		r.p(", failed: %s", text(oneLine(pa.Failure)))
	}
	r.p(" · %s\n\n", event(last.Seq))
	for _, e := range events[:len(events)-1] {
		r.item(e, false)
	}
}

// item writes one event: a call or a log as an exhibit, numbered unless
// it is inside a poll's exhibit, an expectation as nothing, and anything
// else as a compact line.
func (r *markdown) item(e evidence.Event, numbered bool) {
	switch d := e.Payload.(type) {
	case *evidence.CallStartedData:
		r.callExhibit(e, d, numbered)
		return
	case *evidence.LogData:
		r.exhibitHead(e.Seq, r.exhibitTitle(e), false, numbered)
		r.meta(e)
		if d.Data != nil {
			r.p("%s\n", block("json", pretty(d.Data)))
		}
		return
	case *evidence.ExpectData:
		return
	}
	if e.Type == evidence.PhaseStarted || e.Type == evidence.PhaseFinished {
		return
	}
	end := " · " + event(e.Seq) + "\n"
	switch d := e.Payload.(type) {
	case *evidence.CallFinishedData:
		// Rendered with its call_started, unless that is missing.
		if _, ok := r.events[d.Call].Payload.(*evidence.CallStartedData); !ok {
			r.p("- call finished without a recorded start%s", end)
		}
	case *evidence.ProblemData:
		r.problem(e, "")
	case *evidence.UIDData:
		r.p("- uid %s%s", code(d.UID), end)
	case *evidence.ClockData:
		r.p("- now is %s%s", clock(d), end)
	case *evidence.DeferRegisteredData:
		r.p("- cleanup registered: %s%s", r.cleanupCall(d), end)
	case *evidence.CleanupFinishedData:
		icon := "✅"
		if d.Outcome != evidence.CleanupOK {
			icon = "❌"
		}
		call := "?"
		if dr, ok := r.events[d.Defer].Payload.(*evidence.DeferRegisteredData); ok {
			call = r.cleanupCall(dr)
		}
		r.p("- %s cleanup %s %s", icon, call, d.Outcome)
		if d.Error != "" {
			r.p(": %s", text(oneLine(d.Error)))
		}
		r.p(" · registered %s%s", event(d.Defer), end)
	default:
		r.p("- %s%s", e.Type, end)
	}
}

// callExhibit writes a call as an exhibit: its title, its metadata line
// and its body as its surface type renders it.
func (r *markdown) callExhibit(e evidence.Event, cs *evidence.CallStartedData, numbered bool) {
	var fin *evidence.Event
	for _, x := range r.after(e) {
		if d, ok := x.Payload.(*evidence.CallFinishedData); ok && d.Call == e.Seq {
			fin = &x
		}
	}
	body := r.callBody(e)
	failure := r.failed[e.Seq]
	r.exhibitHead(e.Seq, r.exhibitTitle(e), failure != "", numbered)
	facts := slices.Clone(body.Meta)
	for i := range facts {
		facts[i] = text(oneLine(facts[i]))
	}
	switch {
	case fin == nil:
		facts = append(facts, "did not finish")
	case fin.DurationMS != nil:
		facts = append(facts, duration(*fin.DurationMS))
	}
	if cs.Args["check"] == false {
		facts = append(facts, "check=False")
	}
	if failure != "" {
		facts = append(facts, failure)
	}
	for _, a := range body.Artifacts {
		facts = append(facts, fmt.Sprintf("[%s](%s)", text(a), a))
	}
	r.meta(e, facts...)
	r.body(body.Blocks, failure != "")
}

// exhibitTitle gives the title of the exhibit of the event e: a call's
// title=, else its one-line summary, else its surface and primitive; a
// poll's or a log's as their exhibits give it.
func (r *markdown) exhibitTitle(e evidence.Event) string {
	switch d := e.Payload.(type) {
	case *evidence.CallStartedData:
		if t, ok := d.Args["title"].(string); ok && strings.TrimSpace(t) != "" {
			return text(oneLine(t))
		}
		if r.summarize != nil {
			var result any
			for _, x := range r.after(e) {
				if cf, ok := x.Payload.(*evidence.CallFinishedData); ok && cf.Call == e.Seq {
					result = cf.Result
				}
			}
			if s := r.summarize(d.Type, d.Primitive, d.Args, result); s != "" {
				return text(oneLine(s))
			}
		}
		return code(d.Surface + "." + d.Primitive)
	case *evidence.PollStartedData:
		return fmt.Sprintf("poll every %s for up to %s", text(d.Interval), text(d.Timeout))
	case *evidence.LogData:
		if m := oneLine(d.Message); m != "" {
			return text(cut(m))
		}
		return "log"
	}
	return text(string(e.Type))
}

// bodyLines is how many lines an exhibit's body may have before it is
// cut to its first shownLines, the rest collapsed.
const (
	bodyLines  = 60
	shownLines = 20
)

// body writes an exhibit's blocks; a long body shows its first lines and
// collapses the rest, unless open.
func (r *markdown) body(blocks []surface.Block, open bool) {
	linesOf := func(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }
	total := 0
	for _, b := range blocks {
		total += len(linesOf(b.Text))
	}
	if open || total <= bodyLines {
		for _, b := range blocks {
			r.p("%s\n", block(b.Lang, b.Text))
		}
		return
	}
	budget := shownLines
	var rest []surface.Block
	for i, b := range blocks {
		ls := linesOf(b.Text)
		if len(ls) <= budget {
			r.p("%s\n", block(b.Lang, b.Text))
			budget -= len(ls)
			continue
		}
		if budget > 0 {
			r.p("%s\n", block(b.Lang, strings.Join(ls[:budget], "\n")))
		}
		rest = append(append(rest, surface.Block{Lang: b.Lang, Text: strings.Join(ls[budget:], "\n")}), blocks[i+1:]...)
		break
	}
	r.p("<details>\n<summary>%d more line%s</summary>\n\n", total-shownLines, plural(total-shownLines))
	for _, b := range rest {
		r.p("%s\n", block(b.Lang, b.Text))
	}
	r.p("</details>\n\n")
}

// trimArgs gives a call's args without the engine's timeout= and title=,
// and without check= when it is True.
func trimArgs(args map[string]any) map[string]any {
	out := maps.Clone(args)
	delete(out, "timeout")
	delete(out, "title")
	if out["check"] == true {
		delete(out, "check")
	}
	return out
}

// trimResult gives a call's result without the fields its surface type
// marks verbose.
func (r *markdown) trimResult(cs *evidence.CallStartedData, result any) any {
	fields, ok := result.(map[string]any)
	if !ok || r.verbose == nil {
		return result
	}
	out := map[string]any{}
	for k, v := range fields {
		if !r.verbose(cs.Type, cs.Primitive, k) {
			out[k] = v
		}
	}
	return out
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

// event names the event seq in plain text, as assay show takes it.
func event(seq int64) string { return fmt.Sprintf("event #%d", seq) }

// cite links to the exhibit that holds the event seq, labelled E<n> from
// inside the exhibit's flow, from, and F<m> E<n> from anywhere else; or
// names the event when no exhibit holds it.
func (r *markdown) cite(seq int64, from string) string {
	n, ok := r.exhibit[seq]
	if !ok {
		return event(seq)
	}
	flow := r.events[seq].Flow
	fn := r.number[flow]
	label := fmt.Sprintf("E%d", n)
	if flow != from {
		label = fmt.Sprintf("F%d E%d", fn, n)
	}
	return fmt.Sprintf("[%s](#f%d-e%d)", label, fn, n)
}

// flowHeading gives the start of a flow's section heading: its anchor,
// F-number and id.
func (r *markdown) flowHeading(id string) string {
	n := r.number[id]
	return fmt.Sprintf(`<a id="f%d"></a>F%d: %s`, n, n, text(id))
}

// flowLink links to a flow's section by its F-number, or gives its id
// when the report has no section for it.
func (r *markdown) flowLink(id string) string {
	n, ok := r.number[id]
	if !ok {
		return text(id)
	}
	return fmt.Sprintf("[F%d](#f%d)", n, n)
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

// linkText escapes s like text, and also every bracket that text leaves
// bare, so that none of them ends a link's text early.
func linkText(s string) string {
	var b strings.Builder
	slashes := 0
	for _, c := range text(s) {
		if (c == '[' || c == ']') && slashes%2 == 0 {
			b.WriteByte('\\')
		}
		if c == '\\' {
			slashes++
		} else {
			slashes = 0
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
