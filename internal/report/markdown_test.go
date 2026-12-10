package report

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flow"
)

// fixture renders the run directory testdata/report/<name> at the repo root.
func fixture(t *testing.T, name string) string {
	t.Helper()
	run, err := evidence.ReadRun(filepath.Join("..", "..", "testdata", "report", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(Markdown(run, nil, nil, nil))
}

// render renders evidence given as events.jsonl lines.
func render(t *testing.T, lines ...string) string {
	t.Helper()
	events, err := evidence.ReadEvents(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return string(Markdown(&evidence.Run{Dir: t.TempDir(), Events: events}, nil, nil, nil))
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

func TestReportOpensWithTheRunID(t *testing.T) {
	if got, want := firstLine(fixture(t, "completed")), "# QA report: run 20261204-164137-krfr"; got != want {
		t.Errorf("first line = %q, want %q", got, want)
	}
}

const (
	started = `{"seq":1,"ts":"2026-12-04T16:41:37Z","type":"run_started","schema":1,"engine_version":"v0.4.0","run_id":"r1","env":"ci","flows":["g/a","g/b"]}`
	passA   = `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","duration_ms":5,"verdict":"pass"}`
	finished = `{"seq":99,"ts":"2026-12-04T16:41:38Z","type":"run_finished","duration_ms":1000,"outcome":"completed"}`
)

func TestWarningBoxLeadsWithHowARunEndedAbnormally(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"aborted": {[]string{started, passA, `{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/b"}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/b","verdict":"skipped","reason":"run aborted: interrupted"}`,
			`{"seq":6,"ts":"2026-12-04T16:41:38Z","type":"run_finished","outcome":"aborted","reason":"interrupted"}`},
			"> - ⛔ aborted: interrupted\n"},
		"incomplete": {[]string{started, passA}, "> - ⛔ incomplete: no run_finished\n"},
		"pre-flight failed": {[]string{started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"run_finished","outcome":"preflight_failed"}`},
			"> - ⛔ pre-flight failed, so no flow ran\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := render(t, tc.lines...); !strings.Contains(got, "> [!WARNING]\n"+tc.want) {
				t.Errorf("want the warning box to open with %q, got:\n%s", tc.want, got)
			}
		})
	}
	if got := render(t, started, passA, finished); strings.Contains(got, "[!WARNING]") {
		t.Errorf("a clean run has a warning box:\n%s", got)
	}
}

func TestHeaderGivesTheRunOnOneLineThenWhereTheFlowsCameFrom(t *testing.T) {
	got := fixture(t, "completed")
	want := "# QA report: run 20261204-164137-krfr\n\n" +
		"local · 1.3s · 2026-12-04 16:41:37Z · run 20261204-164137-krfr · assay v0.4.0\n\n" +
		"Flows from: `8489a7e2c1f0b9d3a4e5f60718293a4b5c6d7e8f` (local checkout, uncommitted changes)\n\n" +
		"> [!WARNING]\n"
	if !strings.HasPrefix(got, want) {
		t.Errorf("report does not start with\n%s\ngot:\n%s", want, got)
	}
	clean := render(t, `{"seq":1,"ts":"2026-12-04T16:41:37Z","type":"run_started","schema":1,"engine_version":"v0.4.0","run_id":"r1","git":{"commit":"abc"},"flows":[]}`, finished)
	if !strings.Contains(clean, "\nFlows from: `abc` (local checkout)\n") {
		t.Errorf("a clean checkout's commit line is wrong:\n%s", clean)
	}
}

func TestSummaryTableListsEveryFlowOnceWithItsGoalAndVerdict(t *testing.T) {
	got := fixture(t, "completed")
	want := "| Flow | Goal | Verdict |\n|---|---|---|\n" +
		"| [a/fail](#flow-a/fail) | Fails. | ❌ fail |\n" +
		"| [a/pass](#flow-a/pass) | Passes. | ✅ pass |\n" +
		"| [b/err](#flow-b/err) | Errors \\| with a pipe. | ⚠️ error |\n" +
		"| [c/skip](#flow-c/skip) | Needs the database. | ⏭️ skipped |\n\n"
	if !strings.Contains(got, want) {
		t.Errorf("want the table\n%s\ngot:\n%s", want, got)
	}
	for _, gone := range []string{"## Failed", "## Errors", "## Skipped", "## Unfinished"} {
		if strings.Contains(got, gone) {
			t.Errorf("report still has %q", gone)
		}
	}
}

func TestSummaryTableGoalIsTheDocstringsFirstLine(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a","description":"Checks the limit.\n\nMore detail."}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	if !strings.Contains(got, "| [g/a](#flow-g/a) | Checks the limit. | ✅ pass |\n") {
		t.Errorf("goal is not the docstring's first line:\n%s", got)
	}
	if !strings.Contains(got, "> Checks the limit.\n>\n> More detail.\n") {
		t.Errorf("the section does not give the full docstring:\n%s", got)
	}
	if !strings.Contains(render(t, started, passA, finished), "| [g/a](#flow-g/a) | — | ✅ pass |\n") {
		t.Errorf("a flow without a docstring has no — goal")
	}
}

func TestFailedCheckIsPhrasedAsWhatItGotAndExpected(t *testing.T) {
	expect := func(fields string) string {
		return `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"expect","flow":"g/a","phase":"verify","label":"limit","ok":false,` + fields + `}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"fail","reason":"expectation failed"}`
	}
	for fields, want := range map[string][2]string{
		`"matcher":"to_be_at_least","expected":1000000,"actual":100`:          {"limit: ≥ 1000000", "limit: got 100 (expected ≥ 1000000)"},
		`"matcher":"to_be_at_least","negated":true,"expected":1,"actual":100`: {"limit: < 1", "limit: got 100 (expected < 1)"},
		`"matcher":"to_equal","expected":3,"actual":4`:                        {"limit: = 3", "limit: got 4 (expected 3)"},
		`"matcher":"to_shine","expected":3,"actual":4`:                        {"limit: to_shine 3", "limit: got 4 (expected to_shine 3)"},
		`"matcher":"to_shine","negated":true,"expected":3,"actual":4`:         {`limit: not\_.to_shine 3`, `limit: got 4 (expected not\_.to_shine 3)`},
	} {
		got := render(t, started, expect(fields), finished)
		for _, line := range []string{"**Expected result**\n\n1. " + want[0] + "\n", "**Actual result**\n\n1. ❌ " + want[1] + " ([e4](#e4))\n"} {
			if !strings.Contains(got, line) {
				t.Errorf("%s: want the line\n%sgot:\n%s", fields, line, got)
			}
		}
	}
	diff := render(t, started, expect(`"matcher":"to_equal","expected":{"a":1,"b":2},"actual":{},"paths":["$.a: missing","$.b: missing"],"paths_omitted":1`), finished)
	if !strings.Contains(diff, "1. ❌ limit: got {} (expected {\"a\":1,\"b\":2}) ([e4](#e4))\n   - $.a: missing\n   - $.b: missing\n   - … and 1 more path\n") {
		t.Errorf("a failed diff does not list its paths under it:\n%s", diff)
	}
}

func TestCheckWithoutALabelIsNamedByWhereItIs(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"expect","flow":"g/a","phase":"verify","label":"","matcher":"to_equal","expected":2,"actual":2,"ok":true,"file":".assay/flows/g/a.star","line":7,"col":5}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	for _, want := range []string{"1. = 2 at `.assay/flows/g/a.star:7`\n", "1. ✅ `.assay/flows/g/a.star:7`: 2 ([e4](#e4))\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestFailingFlowGivesExpectedAndActualResults(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="flow-a/fail">`):strings.Index(got, `<a id="flow-a/pass">`)]
	want := "a/fail — ❌ fail\n\n> Fails.\n\n" +
		"**Expected result**\n\n1. list: contains \"c\"\n\n" +
		"**Actual result**\n\n1. ❌ list: got [\"a\",\"b\"] (expected to contain \"c\") ([e10](#e10))\n\n" +
		"   ```json\n   [\n     \"a\",\n     \"b\"\n   ]\n   ```\n\n" +
		"Not reached: Step: Later ([e12](#e12))\n\n**Evidence**\n\n"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
}

func TestPassingFlowGivesItsResultsAndClosesItsEvidence(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="flow-a/pass">`):strings.Index(got, `<a id="flow-b/err">`)]
	want := "a/pass — ✅ pass\n\n> Passes.\n\n" +
		"**Expected result**\n\n1. stdout: contains \"hello\"\n2. poll every 1ms for up to 30s matches\n\n" +
		"**Actual result**\n\n1. ✅ stdout: \"hello\\n\" ([e28](#e28))\n" +
		"2. ✅ poll: matched on attempt 2, `Response(status = 200, text = \"up\")` ([e30](#e30))\n\n" +
		"<details>\n<summary>Evidence</summary>\n\n### Setup"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
	if !strings.HasSuffix(section, "</details>\n\n## ") {
		t.Errorf("the evidence does not close at the end of the section:\n%s", section)
	}
}

func TestErroredFlowEndsItsActualResultWithTheErrorAndTheFailingCall(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="flow-b/err">`):strings.Index(got, `<a id="flow-c/skip">`)]
	want := "**Expected result**\n\n_No checks._\n\n**Actual result**\n\n" +
		"1. ⚠️ error (environment): .assay/flows/b/err.star:5:14: shell.run: connection refused ⏎ in verify ([e46](#e46))\n" +
		"   - ❌ `shell.run`: connection refused — 2ms ([e46](#e46))\n" +
		"     <details><summary>payload</summary>\n"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
}

func TestFailedCheckNestsTheCallThatProducedItsValue(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"call_started","flow":"g/a","phase":"verify","surface":"api","surface_type":"http","primitive":"get","args":{"path":"/x"}}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"call_finished","flow":"g/a","phase":"verify","duration_ms":1,"call":4,"result":{"status":500}}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"expect","flow":"g/a","phase":"verify","label":"status","matcher":"to_equal","expected":200,"actual":500,"ok":false,"call":4}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"fail","reason":"expectation failed"}`, finished)
	want := "1. ❌ status: got 500 (expected 200) ([e6](#e6))\n\n   ```json\n   500\n   ```\n\n" +
		"   - ✅ `api.get` — 1ms ([e4](#e4))\n     <details><summary>payload</summary>\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
	if n := strings.Count(got, `<a id="e4"></a>`); n != 1 {
		t.Errorf("the culprit call's anchor appears %d times, want once:\n%s", n, got)
	}
}

func TestFailedPollGivesItsLastAttempt(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"poll_started","flow":"g/a","phase":"verify","timeout":"1s","interval":"10ms","check":true}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"poll_attempt","flow":"g/a","phase":"verify","attempt":3,"poll":4,"elapsed_ms":990,"matched":false,"value":"503","calls":[]}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"poll_finished","flow":"g/a","phase":"verify","duration_ms":1000,"poll":4,"outcome":"exhausted","attempts":3,"value":"503"}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"fail","reason":"poll exhausted"}`, finished)
	for _, want := range []string{"1. poll every 10ms for up to 1s matches\n", "1. ❌ poll: exhausted after 3 attempts, last value `503` ([e4](#e4))\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestEveryMatcherHasAPhrasing(t *testing.T) {
	for _, m := range flow.Matchers() {
		if _, ok := phrasing[m]; !ok {
			t.Errorf("matcher %s has no phrasing", m)
		}
	}
}

func TestTextEscapesOnlyWhatMarkdownWouldMisread(t *testing.T) {
	for in, want := range map[string]string{
		"my_group":              "my_group",
		"limit >= 1":            "limit >= 1",
		"a && b, x - y, 1. two": "a && b, x - y, 1. two",
		"$[?] and [a]":          "$[?] and [a]",
		"$[?]: x":               "$[?]: x",
		"[a]: b":                `[a\]: b`,
		"- item":                `\- item`,
		"+ item":                `\+ item`,
		"> quote":               `\> quote`,
		"# heading":             `\# heading`,
		"1. first":              `1\. first`,
		"2) second":             `2\) second`,
		"*bold* and _it_":       `\*bold\* and \_it\_`,
		"a * b":                 "a * b",
		"~~gone~~":              `\~\~gone\~\~`,
		"a | b":                 `a \| b`,
		"<b>hi</b> & a < b":     `\<b>hi\</b> & a < b`,
		"&amp; &#38;":           `\&amp; \&#38;`,
		"`code`":                "\\`code\\`",
		"[link](x) ![i][r]":     `[link\](x) ![i\][r]`,
		`C:\dir \* x`:           `C:\dir \\\* x`,
		"cost $1 to $2":         `cost \$1 to \$2`,
	} {
		if got := text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindingsAreOmittedWhenThereAreNone(t *testing.T) {
	got := render(t, started, passA, finished)
	if strings.Contains(got, "Findings") || strings.Contains(got, "None.") {
		t.Errorf("a run without findings has a Findings section:\n%s", got)
	}
}

func TestTopOfTheReportComesInOrder(t *testing.T) {
	got := fixture(t, "completed")
	last := -1
	for _, h := range []string{"# QA report", "\nlocal · ", "\nFlows from:", "> [!WARNING]", "> - **Insecure TLS:**", "| Flow | Goal | Verdict |", "## Findings", `## <a id="flow-a/fail">`, "<sub>Payloads are trimmed here"} {
		i := strings.Index(got, h)
		if i <= last {
			t.Fatalf("%q is at %d, want it after %d:\n%s", h, i, last, got)
		}
		last = i
	}
}

const problem = `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"preflight_problem","code":"short_secret","severity":"warning","file":".assay/config.yaml","message":"secret <pin> is under 6 characters","hint":"value redaction skips it"}`

func TestPreflightProblemsGoInTheWarningBox(t *testing.T) {
	got := render(t, started, problem, strings.ReplaceAll(passA, `"seq":2,`, `"seq":5,`), finished)
	want := "> [!WARNING]\n> - <a id=\"e2\"></a>⚠️ warning: secret \\<pin> is under 6 characters at `.assay/config.yaml` — `short_secret` ([e2](#e2))\n>   - hint: value redaction skips it\n\n| Flow |"
	if !strings.Contains(got, want) {
		t.Errorf("want the problem as\n%sgot:\n%s", want, got)
	}
}

func TestFailedPreflightSkipsEveryFlowInTheTable(t *testing.T) {
	got := render(t, started, problem, `{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"run_finished","outcome":"preflight_failed"}`)
	for _, want := range []string{
		"> [!WARNING]\n> - ⛔ pre-flight failed, so no flow ran\n> - <a id=\"e2\"></a>⚠️ warning",
		"| [g/a](#flow-g/a) | — | ⏭️ skipped |\n| [g/b](#flow-g/b) | — | ⏭️ skipped |\n",
		"## <a id=\"flow-g/a\"></a>g/a — ⏭️ skipped\n\nSkipped: pre-flight failed\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestNoLineStartsWithAnEventID(t *testing.T) {
	got := fixture(t, "completed")
	if regexp.MustCompile(`\*\*e\d+\*\*`).MatchString(got) {
		t.Errorf("report still leads lines with **eN**:\n%s", got)
	}
}

func TestFailingFlowShowsItsFailingStepOpen(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="flow-a/fail">`):strings.Index(got, `<a id="flow-a/pass">`)]
	collapsed := "<details>\n<summary>1 step passed</summary>\n\n"
	step := `### <a id="e9"></a>Step: Check`
	c, s := strings.Index(section, collapsed), strings.Index(section, step)
	if c < 0 || s < 0 || s < c || !strings.Contains(section[c:s], "</details>") {
		t.Errorf("want the earlier steps collapsed before the open failing step:\n%s", section)
	}
	if !strings.Contains(section, "### <a id=\"e12\"></a>~~Step: Later~~ — not reached ([e12](#e12))\n") {
		t.Errorf("an unreached step is not one line:\n%s", section)
	}
}

func TestErrorWithoutACauseEventShowsTheReasonOnTheStepItStopped(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"step_started","flow":"g/a","phase":"verify","step":"One"}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"step_finished","flow":"g/a","phase":"verify","step":"One"}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"step_started","flow":"g/a","phase":"verify","step":"Two"}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"step_finished","flow":"g/a","phase":"verify","step":"Two"}
{"seq":8,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"error","kind":"author","reason":"fail: out of stock\n  in verify"}`, finished)
	want := "### <a id=\"e6\"></a>Step: Two\n\n- <a id=\"e8\"></a>❌ fail: out of stock ⏎ in verify ([e8](#e8))\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
	if !strings.Contains(got, "<summary>1 step passed</summary>") {
		t.Errorf("step One is not collapsed:\n%s", got)
	}
}

func TestSkippedFlowSectionGivesItsReason(t *testing.T) {
	got := fixture(t, "completed")
	want := "## <a id=\"flow-c/skip\"></a>c/skip — ⏭️ skipped\n\n> Needs the database.\n\n<a id=\"e52\"></a>Skipped: surface \"db\" is not bound in environment \"local\" ([e52](#e52))\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
}

// calls gives a passing flow with the call_started and call_finished
// pairs given as (args, result) JSON, from seq 10 up.
func calls(t *testing.T, verbose Verbose, pairs ...[2]string) string {
	t.Helper()
	lines := []string{started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}`,
		`{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}`,
		`{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"step_started","flow":"g/a","phase":"verify","step":"Call"}`}
	for i, p := range pairs {
		s := 10 + 2*i
		lines = append(lines,
			fmt.Sprintf(`{"seq":%d,"ts":"2026-12-04T16:41:37Z","type":"call_started","flow":"g/a","phase":"verify","surface":"api","surface_type":"http","primitive":"get","args":%s}`, s, p[0]),
			fmt.Sprintf(`{"seq":%d,"ts":"2026-12-04T16:41:37Z","type":"call_finished","flow":"g/a","phase":"verify","duration_ms":1,"call":%d,"result":%s}`, s+1, s, p[1]))
	}
	lines = append(lines, `{"seq":90,"ts":"2026-12-04T16:41:37Z","type":"step_finished","flow":"g/a","phase":"verify","step":"Call"}`,
		`{"seq":91,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	events, err := evidence.ReadEvents(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return string(Markdown(&evidence.Run{Dir: t.TempDir(), Events: events}, nil, verbose, nil))
}

func httpVerbose(typ, primitive, field string) bool {
	return typ == "http" && (field == "headers" || field == "body")
}

func TestCallPayloadLeavesOutVerboseFieldsAndEngineArgs(t *testing.T) {
	got := calls(t, httpVerbose, [2]string{`{"check":true,"path":"/x","timeout":"30s"}`, `{"status":200,"headers":{"A":["b"]},"body":"eyJvayI6dHJ1ZX0=","text":"{\"ok\":true,\"n\":[1]}"}`})
	for _, gone := range []string{"headers", "body", "timeout", `"check"`} {
		if strings.Contains(got, gone) {
			t.Errorf("payload holds %s:\n%s", gone, got)
		}
	}
	want := "  `text`:\n\n  ```json\n  {\n    \"ok\": true,\n    \"n\": [\n      1\n    ]\n  }\n  ```"
	if !strings.Contains(got, want) {
		t.Errorf("JSON text is not pretty-printed as\n%s\ngot:\n%s", want, got)
	}
}

func TestCallWithCheckFalseSaysSoOnItsLine(t *testing.T) {
	got := calls(t, nil, [2]string{`{"check":false,"path":"/x"}`, `{"status":404}`})
	if !regexp.MustCompile(`<a id="e10"></a>✅ ` + "`api.get`" + `[^\n]*check=False`).MatchString(got) {
		t.Errorf("call line does not say check=False:\n%s", got)
	}
}

func TestRepeatedCallRefersToItsFirstOccurrence(t *testing.T) {
	same := [2]string{`{"check":true,"path":"/x","timeout":"30s"}`, `{"status":200,"headers":{"Date":["1"]}}`}
	again := [2]string{`{"path":"/x","timeout":"5s"}`, `{"status":200,"headers":{"Date":["2"]}}`}
	got := calls(t, httpVerbose, same, [2]string{`{"path":"/y"}`, `{"status":200}`}, again)
	if !regexp.MustCompile(`<a id="e14"></a>[^\n]*same as \[e10\]\(#e10\)`).MatchString(got) {
		t.Errorf("repeated call does not refer to e10:\n%s", got)
	}
	if n := strings.Count(got, "<summary>payload</summary>"); n != 2 {
		t.Errorf("want 2 payloads, got %d:\n%s", n, got)
	}
}

func TestIncompleteRunListsItsUnfinishedAndUnstartedFlows(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}`)
	for _, want := range []string{
		"| [g/a](#flow-g/a) | — | ❔ unfinished |\n| [g/b](#flow-g/b) | — | ⏭️ skipped |\n",
		"## <a id=\"flow-g/a\"></a>g/a — ❔ unfinished\n",
		"## <a id=\"flow-g/b\"></a>g/b — ⏭️ skipped\n\nSkipped: not started, the run did not finish\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestEveryCitedEventHasItsAnchor(t *testing.T) {
	for _, got := range []string{fixture(t, "completed"), fixture(t, "preflight_failed")} {
		for _, m := range regexp.MustCompile(`\(#(e\d+)\)`).FindAllStringSubmatch(got, -1) {
			if !strings.Contains(got, `<a id="`+m[1]+`"></a>`) {
				t.Errorf("%s is cited but has no anchor", m[1])
			}
		}
	}
}
