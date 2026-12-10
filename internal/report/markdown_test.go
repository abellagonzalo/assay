package report

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/surface"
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
	want := "| # | Flow | Goal | Verdict |\n|---|---|---|---|\n" +
		"| [F1](#f1) | a/fail | Fails. | ❌ fail |\n" +
		"| [F2](#f2) | a/pass | Passes. | ✅ pass |\n" +
		"| [F3](#f3) | b/err | Errors \\| with a pipe. | ⚠️ error |\n" +
		"| [F4](#f4) | c/skip | Needs the database. | ⏭️ skipped |\n\n"
	if !strings.Contains(got, want) {
		t.Errorf("want the table\n%s\ngot:\n%s", want, got)
	}
	for _, gone := range []string{"## Failed", "## Errors", "## Skipped", "## Unfinished"} {
		if strings.Contains(got, gone) {
			t.Errorf("report still has %q", gone)
		}
	}
}

func TestFlowsAreNumberedInTheOrderRunStartedListsThem(t *testing.T) {
	got := render(t, `{"seq":1,"ts":"2026-12-04T16:41:37Z","type":"run_started","schema":1,"engine_version":"v0.4.0","run_id":"r1","env":"ci","flows":["g/b","g/a"]}`,
		passA, strings.NewReplacer(`"seq":2`, `"seq":4`, `"seq":3`, `"seq":5`, "g/a", "g/b").Replace(passA), finished)
	for _, want := range []string{
		"| [F1](#f1) | g/b | — | ✅ pass |\n| [F2](#f2) | g/a | — | ✅ pass |\n",
		"## <a id=\"f1\"></a>F1: g/b — ✅ pass\n",
		"## <a id=\"f2\"></a>F2: g/a — ✅ pass\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
	if strings.Index(got, "F1: g/b") > strings.Index(got, "F2: g/a") {
		t.Errorf("sections are not in F-number order:\n%s", got)
	}
}

func TestFlowHeadingGivesItsNumberIdGoalAndVerdict(t *testing.T) {
	got := fixture(t, "completed")
	if want := "## <a id=\"f1\"></a>F1: a/fail — Fails. — ❌ fail\n"; !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
}

func TestGoalIsTheDocstringsFirstParagraphAndItsProseFollowsTheHeading(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a","description":"Checks the limit.\n\nMore detail."}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	if !strings.Contains(got, "| [F1](#f1) | g/a | Checks the limit. | ✅ pass |\n") {
		t.Errorf("goal is not the docstring's first line:\n%s", got)
	}
	if !strings.Contains(got, "— Checks the limit. — ✅ pass\n\nMore detail.\n\n") || strings.Contains(got, "> Checks the limit.") {
		t.Errorf("the section does not give the docstring's prose after its goal, unquoted:\n%s", got)
	}
	if !strings.Contains(render(t, started, passA, finished), "| [F1](#f1) | g/a | — | ✅ pass |\n") {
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
		for _, line := range []string{"**Expected result**\n\n1. " + want[0] + "\n", "**Actual result**\n\n1. ❌ " + want[1] + " (event #4)\n"} {
			if !strings.Contains(got, line) {
				t.Errorf("%s: want the line\n%sgot:\n%s", fields, line, got)
			}
		}
	}
	diff := render(t, started, expect(`"matcher":"to_equal","expected":{"a":1,"b":2},"actual":{},"paths":["$.a: missing","$.b: missing"],"paths_omitted":1`), finished)
	if !strings.Contains(diff, "1. ❌ limit: got {} (expected {\"a\":1,\"b\":2}) (event #4)\n   - $.a: missing\n   - $.b: missing\n   - … and 1 more path\n") {
		t.Errorf("a failed diff does not list its paths under it:\n%s", diff)
	}
}

func TestCheckWithoutALabelIsNamedByWhereItIs(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"expect","flow":"g/a","phase":"verify","label":"","matcher":"to_equal","expected":2,"actual":2,"ok":true,"file":".assay/flows/g/a.star","line":7,"col":5}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	for _, want := range []string{"1. = 2 at `.assay/flows/g/a.star:7`\n", "1. ✅ `.assay/flows/g/a.star:7`: 2 (event #4)\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestFailingFlowGivesItsStepsAndExpectedAndActualResults(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="f1">`):strings.Index(got, `<a id="f2">`)]
	want := "F1: a/fail — Fails. — ❌ fail\n\n" +
		"**Steps**\n\n1. _untitled_\n2. Check\n3. ~~Later~~\n\n" +
		"**Expected result**\n\n1. list: contains \"c\"\n\n" +
		"**Actual result**\n\n1. ❌ list: got [\"a\",\"b\"] (expected to contain \"c\") (event #10)\n\n" +
		"   ```json\n   [\n     \"a\",\n     \"b\"\n   ]\n   ```\n\n**Evidence**\n\n"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
}

func TestPassingFlowGivesItsResultsAndItsEvidenceOpen(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="f2">`):strings.Index(got, `<a id="f3">`)]
	want := "F2: a/pass — Passes. — ✅ pass\n\n" +
		"**Requirement:** Echo prints what it is given\n\n" +
		"**Pre-conditions**\n\n1. The shell has echo\n\n" +
		"**Test data**\n\n- The word hello\n- uid `cust` → `cust-20261204-164137-krfr-da8470-1`\n\n" +
		"**Notes:** The poll waits for the health check.\n\n" +
		"**Steps**\n\nSetup: Create the customer\n\n1. Echo\n\n" +
		"**Expected result**\n\n1. stdout: contains \"hello\"\n2. poll every 1ms for up to 30s matches\n\n" +
		"**Actual result**\n\n1. ✅ stdout: \"hello\\n\" ([E2](#f2-e2))\n" +
		"2. ✅ poll: matched on attempt 2, `Response(status = 200, text = \"up\")` ([E4](#f2-e4))\n\n" +
		"**Evidence**\n\n### Setup — 2ms\n\n"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
	if strings.Contains(section, "<summary>Evidence</summary>") {
		t.Errorf("a passing flow's evidence is collapsed:\n%s", section)
	}
}

func TestErroredFlowEndsItsActualResultWithTheErrorCitingTheFailedCall(t *testing.T) {
	got := fixture(t, "completed")
	section := got[strings.Index(got, `<a id="f3">`):strings.Index(got, `<a id="f4">`)]
	want := "**Expected result**\n\n_No checks._\n\n**Actual result**\n\n" +
		"1. ⚠️ error (environment): .assay/flows/b/err.star:5:14: shell.run: connection refused ⏎ in verify ([E1](#f3-e1))\n\n**Evidence**"
	if !strings.Contains(section, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, section)
	}
	if want := "#### <a id=\"f3-e1\"></a>❌ E1: "; !strings.Contains(section, want) {
		t.Errorf("the failed call's exhibit is not marked ❌:\n%s", section)
	}
	if want := " · ❌ connection refused\n"; !strings.Contains(section, want) {
		t.Errorf("the failed call's metadata does not give its error:\n%s", section)
	}
}

func TestFailedCheckLinksToTheCallThatProducedItsValueMarkedFailed(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"call_started","flow":"g/a","phase":"verify","surface":"api","surface_type":"http","primitive":"get","args":{"path":"/x"}}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"call_finished","flow":"g/a","phase":"verify","duration_ms":1,"call":4,"result":{"status":500}}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"expect","flow":"g/a","phase":"verify","label":"status","matcher":"to_equal","expected":200,"actual":500,"ok":false,"call":4}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"fail","reason":"expectation failed"}`, finished)
	want := "1. ❌ status: got 500 (expected 200) ([E1](#f1-e1))\n\n   ```json\n   500\n   ```\n\n**Evidence**"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
	if want := "#### <a id=\"f1-e1\"></a>❌ E1: `api.get`\n\n🤖 event #4 · 16:41:37 · 1ms · ❌ status failed\n"; !strings.Contains(got, want) {
		t.Errorf("want the exhibit\n%s\ngot:\n%s", want, got)
	}
}

func TestFailedPollGivesItsLastAttempt(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"poll_started","flow":"g/a","phase":"verify","timeout":"1s","interval":"10ms","check":true}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"poll_attempt","flow":"g/a","phase":"verify","attempt":3,"poll":4,"elapsed_ms":990,"matched":false,"value":"503","calls":[]}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"poll_finished","flow":"g/a","phase":"verify","duration_ms":1000,"poll":4,"outcome":"exhausted","attempts":3,"value":"503"}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"fail","reason":"poll exhausted"}`, finished)
	for _, want := range []string{"1. poll every 10ms for up to 1s matches\n", "1. ❌ poll: exhausted after 3 attempts, last value `503` ([E1](#f1-e1))\n"} {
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
	for _, h := range []string{"# QA report", "\nlocal · ", "\nFlows from:", "> [!WARNING]", "> - **Insecure TLS:**", "| # | Flow | Goal | Verdict |", "## Findings", `## <a id="f1">`, "<sub>Exhibits leave out"} {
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
	want := "> [!WARNING]\n> - ⚠️ warning: secret \\<pin> is under 6 characters at `.assay/config.yaml` — `short_secret` · event #2\n>   - hint: value redaction skips it\n\n| # |"
	if !strings.Contains(got, want) {
		t.Errorf("want the problem as\n%sgot:\n%s", want, got)
	}
}

func TestFailedPreflightSkipsEveryFlowInTheTable(t *testing.T) {
	got := render(t, started, problem, `{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"run_finished","outcome":"preflight_failed"}`)
	for _, want := range []string{
		"> [!WARNING]\n> - ⛔ pre-flight failed, so no flow ran\n> - ⚠️ warning",
		"| [F1](#f1) | g/a | — | ⏭️ skipped |\n| [F2](#f2) | g/b | — | ⏭️ skipped |\n",
		"## <a id=\"f1\"></a>F1: g/a — ⏭️ skipped\n\nSkipped: pre-flight failed\n",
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

func TestErrorWithoutACauseEventShowsTheReasonOnTheStepItStopped(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"phase_started","flow":"g/a","phase":"verify"}
{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"step_started","flow":"g/a","phase":"verify","step":"One"}
{"seq":5,"ts":"2026-12-04T16:41:37Z","type":"step_finished","flow":"g/a","phase":"verify","step":"One"}
{"seq":6,"ts":"2026-12-04T16:41:37Z","type":"step_started","flow":"g/a","phase":"verify","step":"Two"}
{"seq":7,"ts":"2026-12-04T16:41:37Z","type":"step_finished","flow":"g/a","phase":"verify","step":"Two"}
{"seq":8,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"error","kind":"author","reason":"fail: out of stock\n  in verify"}`, finished)
	want := "### Step 1: One\n\nNothing was recorded.\n\n### Step 2: Two\n\n- ❌ fail: out of stock ⏎ in verify · event #8\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
}

func TestSkippedFlowSectionGivesItsReason(t *testing.T) {
	got := fixture(t, "completed")
	want := "## <a id=\"f4\"></a>F4: c/skip — Needs the database. — ⏭️ skipped\n\nSkipped: surface \"db\" is not bound in environment \"local\" (event #52)\n"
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

func TestACallWithoutARenderHookShowsItsArgsAndResultWithoutVerboseFieldsOrEngineArgs(t *testing.T) {
	got := calls(t, httpVerbose, [2]string{`{"check":true,"path":"/x","timeout":"30s","title":"T"}`, `{"status":200,"headers":{"A":["b"]},"body":"eyJvayI6dHJ1ZX0=","text":"ok"}`})
	want := "```json\n{\n  \"path\": \"/x\"\n}\n```\n\n```json\n{\n  \"status\": 200,\n  \"text\": \"ok\"\n}\n```\n"
	if !strings.Contains(got, want) {
		t.Errorf("want the body\n%s\ngot:\n%s", want, got)
	}
}

func TestIncompleteRunListsItsUnfinishedAndUnstartedFlows(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}`)
	for _, want := range []string{
		"| [F1](#f1) | g/a | — | ❔ unfinished |\n| [F2](#f2) | g/b | — | ⏭️ skipped |\n",
		"## <a id=\"f1\"></a>F1: g/a — ❔ unfinished\n",
		"## <a id=\"f2\"></a>F2: g/b — ⏭️ skipped\n\nSkipped: not started, the run did not finish\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want\n%sgot:\n%s", want, got)
		}
	}
}

func TestEveryLinkedFlowAndExhibitHasItsAnchor(t *testing.T) {
	for _, got := range []string{fixture(t, "completed"), fixture(t, "preflight_failed")} {
		if strings.Contains(got, "(#e") || strings.Contains(got, `id="e`) {
			t.Errorf("the report still has e<seq> anchors:\n%s", got)
		}
		for _, m := range regexp.MustCompile(`\(#(f\d+(?:-e\d+)?)\)`).FindAllStringSubmatch(got, -1) {
			if !strings.Contains(got, `<a id="`+m[1]+`"></a>`) {
				t.Errorf("%s is cited but has no anchor", m[1])
			}
		}
	}
}

// renderWith renders evidence given as events.jsonl lines in dir, with
// summarize and render as the surface types' hooks.
func renderWith(t *testing.T, dir string, summarize Summarize, hook Render, lines ...string) string {
	t.Helper()
	events, err := evidence.ReadEvents(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return string(Markdown(&evidence.Run{Dir: dir, Events: events}, summarize, nil, hook))
}

// httpHook renders an http call as its method and path, with its status
// as meta.
func httpHook(_, _ string, rec surface.Recorded) (surface.Rendering, bool) {
	out := surface.Rendering{Blocks: []surface.Block{{Lang: "http", Text: fmt.Sprintf("%v %v", rec.Args["method"], rec.Args["path"])}}}
	if res, ok := rec.Result.(map[string]any); ok {
		out.Meta = []string{fmt.Sprint(res["status"])}
	}
	return out, true
}

func httpSummary(_, _ string, args map[string]any, result any) string {
	return fmt.Sprintf("%v %v", args["method"], args["path"])
}

// ev gives an event line of flow g/a at seq.
func ev(seq int, rest string) string {
	return fmt.Sprintf(`{"seq":%d,"ts":"2026-12-04T16:41:37Z","flow":"g/a",%s}`, seq, rest)
}

// httpCall gives a call_started and call_finished pair at seq and seq+1.
func httpCall(seq int, where, args, finished string) []string {
	return []string{
		ev(seq, `"type":"call_started",`+where+`"surface":"api","surface_type":"http","primitive":"get","args":`+args),
		ev(seq+1, `"type":"call_finished",`+where+`"duration_ms":2,"call":`+fmt.Sprint(seq)+`,`+finished),
	}
}

func lines(groups ...any) []string {
	var out []string
	for _, g := range groups {
		switch g := g.(type) {
		case string:
			out = append(out, g)
		case []string:
			out = append(out, g...)
		}
	}
	return out
}

func TestEvidenceGivesEveryCallANumberedExhibitInItsGroup(t *testing.T) {
	got := renderWith(t, t.TempDir(), httpSummary, httpHook, lines(started,
		ev(2, `"type":"flow_started"`),
		ev(3, `"type":"phase_started","phase":"setup"`),
		httpCall(4, `"phase":"setup",`, `{"method":"POST","path":"/orders","title":"Create the order","timeout":"30s","check":true}`, `"result":{"status":201}`),
		ev(6, `"type":"phase_finished","phase":"setup","duration_ms":2`),
		ev(7, `"type":"phase_started","phase":"verify"`),
		ev(8, `"type":"step_started","phase":"verify","step":"Read it"`),
		httpCall(9, `"phase":"verify",`, `{"method":"GET","path":"/orders/1","check":false}`, `"result":{"status":200}`),
		ev(11, `"type":"step_finished","phase":"verify","step":"Read it","duration_ms":3`),
		ev(12, `"type":"step_not_reached","phase":"verify","step":"Later"`),
		ev(13, `"type":"phase_finished","phase":"verify","duration_ms":3`),
		ev(14, `"type":"flow_finished","verdict":"pass"`),
		finished)...)
	want := "**Steps**\n\nSetup: Create the order\n\n1. Read it\n2. ~~Later~~\n\n" +
		"**Expected result**"
	if !strings.Contains(got, want) {
		t.Errorf("want the steps\n%s\ngot:\n%s", want, got)
	}
	want = "**Evidence**\n\n" +
		"### Setup — 2ms\n\n" +
		"#### <a id=\"f1-e1\"></a>E1: Create the order\n\n" +
		"🤖 event #4 · 16:41:37 · 201 · 2ms\n\n" +
		"```http\nPOST /orders\n```\n\n" +
		"### Step 1: Read it — 3ms\n\n" +
		"#### <a id=\"f1-e2\"></a>E2: GET /orders/1\n\n" +
		"🤖 event #9 · 16:41:37 · 200 · 2ms · check=False\n\n" +
		"```http\nGET /orders/1\n```\n\n" +
		"### ~~Step 2: Later~~ — not reached\n\n"
	if !strings.Contains(got, want) {
		t.Errorf("want the evidence\n%s\ngot:\n%s", want, got)
	}
	if strings.Contains(got, "<details>") {
		t.Errorf("a passing flow's evidence is collapsed:\n%s", got)
	}
}

func TestUIDsClocksAndRegisteredCleanupsAreCompactLinesWithoutANumber(t *testing.T) {
	got := renderWith(t, t.TempDir(), nil, nil, lines(started,
		ev(2, `"type":"flow_started"`),
		ev(3, `"type":"phase_started","phase":"verify"`),
		ev(4, `"type":"step_started","phase":"verify","step":"Make"`),
		ev(5, `"type":"uid","phase":"verify","uid":"ord-1","prefix":"ord"`),
		ev(6, `"type":"clock","phase":"verify","time":"2026-12-04T16:41:37Z"`),
		ev(7, `"type":"defer_registered","phase":"verify","name":"drop","args":["ord-1"]`),
		ev(8, `"type":"step_finished","phase":"verify","step":"Make","duration_ms":0`),
		ev(9, `"type":"flow_finished","verdict":"pass"`),
		finished)...)
	want := "### Step 1: Make — 0ms\n\n" +
		"- uid `ord-1` · event #5\n" +
		"- now is 2026-12-04 16:41:37.000Z · event #6\n" +
		"- cleanup registered: `drop(\"ord-1\")` · event #7\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
}

func TestTitleIsLeftOutOfTheBodyAHookRenders(t *testing.T) {
	var args map[string]any
	renderWith(t, t.TempDir(), nil, func(_, _ string, rec surface.Recorded) (surface.Rendering, bool) {
		args = rec.Args
		return surface.Rendering{}, false
	}, lines(started, ev(2, `"type":"flow_started"`), ev(3, `"type":"phase_started","phase":"verify"`),
		httpCall(4, `"phase":"verify",`, `{"path":"/x","title":"T"}`, `"result":{"status":200}`),
		ev(6, `"type":"flow_finished","verdict":"pass"`), finished)...)
	if _, ok := args["title"]; ok || args["path"] != "/x" {
		t.Errorf("hook got args %v, want them without title", args)
	}
}

// longHook renders a call as n numbered lines.
func longHook(n int) Render {
	return func(_, _ string, rec surface.Recorded) (surface.Rendering, bool) {
		var ls []string
		for i := 1; i <= n; i++ {
			ls = append(ls, fmt.Sprintf("line %d", i))
		}
		return surface.Rendering{Blocks: []surface.Block{{Lang: "console", Text: strings.Join(ls, "\n")}}}, true
	}
}

func TestALongBodyShowsItsFirst20LinesAndCollapsesTheRest(t *testing.T) {
	call := func(outcome string) string {
		return renderWith(t, t.TempDir(), nil, longHook(61), lines(started, ev(2, `"type":"flow_started"`), ev(3, `"type":"phase_started","phase":"verify"`),
			httpCall(4, `"phase":"verify",`, `{"path":"/x"}`, outcome), ev(6, `"type":"flow_finished","verdict":"pass"`), finished)...)
	}
	got := call(`"result":{}`)
	want := "```console\nline 1\n"
	if !strings.Contains(got, want) || !strings.Contains(got, "line 20\n```\n\n<details>\n<summary>41 more lines</summary>\n\n```console\nline 21\n") {
		t.Errorf("want the first 20 lines shown and 41 collapsed, got:\n%s", got)
	}
	failed := call(`"result":{},"error":"boom"`)
	if strings.Contains(failed, "<details>") || !strings.Contains(failed, "line 20\nline 21\n") {
		t.Errorf("a failed call's body is collapsed:\n%s", failed)
	}
	if short := renderWith(t, t.TempDir(), nil, longHook(60), lines(started, ev(2, `"type":"flow_started"`), ev(3, `"type":"phase_started","phase":"verify"`),
		httpCall(4, `"phase":"verify",`, `{"path":"/x"}`, `"result":{}`), ev(6, `"type":"flow_finished","verdict":"pass"`), finished)...); strings.Contains(short, "<details>") {
		t.Errorf("a 60-line body is collapsed:\n%s", short)
	}
}

func TestAnExhibitWhoseBodyCameFromAnArtifactLinksToIt(t *testing.T) {
	dir := t.TempDir()
	a := writeArtifact(t, dir, "out.txt", []byte("long stdout"), `"text":true`)
	got := renderWith(t, dir, nil, nil, lines(started, ev(2, `"type":"flow_started"`), ev(3, `"type":"phase_started","phase":"verify"`),
		httpCall(4, `"phase":"verify",`, `{"path":"/x"}`, `"result":{"stdout":`+a+`}`), ev(6, `"type":"flow_finished","verdict":"pass"`), finished)...)
	if want := "🤖 event #4 · 16:41:37 · 2ms · [artifacts/out.txt](artifacts/out.txt)\n"; !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
}

func TestFindingsCiteTheirFlowByNumber(t *testing.T) {
	got := fixture(t, "completed")
	if want := "- ⚠️ [F1](#f1) a/fail: cleanup `boom(\"ord-20261204-164137-krfr-94468f-1\")` (registered event #7) failed at event #14"; !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
	if want := "first [F2 E1](#f2-e1)."; !strings.Contains(got, want) {
		t.Errorf("the insecure TLS warning does not cite the exhibit as %s:\n%s", want, got)
	}
}

func TestALogIsAnExhibitTitledByItsMessage(t *testing.T) {
	got := fixture(t, "completed")
	if want := "#### <a id=\"f2-e3\"></a>E3: done\n\n🤖 event #29 · 16:41:37\n\n```json\n{\n  \"x\": 1\n}\n```\n"; !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
}

func TestAPollIsOneExhibitWithItsEarlierAttemptsCollapsed(t *testing.T) {
	got := fixture(t, "completed")
	poll := got[strings.Index(got, `<a id="f2-e4">`):strings.Index(got, "### Cleanup — 0ms\n\n#### <a id=\"f2-e5\">")]
	if !strings.Contains(poll, "<details>\n<summary>1 earlier attempt</summary>\n\n_Attempt 1_") ||
		!strings.Contains(poll, "</details>\n\n_Attempt 2_ at 1ms: matched") ||
		strings.Contains(poll, "#### ") {
		t.Errorf("want one exhibit with attempt 1 collapsed and attempt 2 open:\n%s", poll)
	}
}

func TestACleanupFindingCitesTheExhibitOfTheCallThatFailedInIt(t *testing.T) {
	got := renderWith(t, t.TempDir(), nil, nil, lines(started,
		ev(2, `"type":"flow_started"`),
		ev(3, `"type":"phase_started","phase":"verify"`),
		ev(4, `"type":"defer_registered","phase":"verify","name":"drop","args":[]`),
		ev(5, `"type":"phase_finished","phase":"verify","duration_ms":0`),
		httpCall(6, ``, `{"path":"/x"}`, `"result":{"status":500},"error":"HTTP 500"`),
		ev(8, `"type":"cleanup_finished","duration_ms":2,"defer":4,"outcome":"cleanup_failed","error":"HTTP 500"`),
		ev(9, `"type":"finding","message":"cleanup failed","defer":4,"cleanup":8,"outcome":"cleanup_failed"`),
		ev(10, `"type":"flow_finished","verdict":"pass"`),
		finished)...)
	if want := "failed at event #8: HTTP 500 ([F1 E1](#f1-e1)) · event #9\n"; !strings.Contains(got, want) {
		t.Errorf("want the finding to end\n%sgot:\n%s", want, got)
	}
}

func TestContentsListsEveryFlowWithItsGoalAndVerdictAfterTheFindings(t *testing.T) {
	got := fixture(t, "completed")
	want := "## Contents\n\n" +
		"- [F1: a/fail — Fails.](#f1) ❌ fail\n" +
		"- [F2: a/pass — Passes.](#f2) ✅ pass\n" +
		"- [F3: b/err — Errors \\| with a pipe.](#f3) ⚠️ error\n" +
		"- [F4: c/skip — Needs the database.](#f4) ⏭️ skipped\n\n"
	if !strings.Contains(got, want) {
		t.Fatalf("want\n%sgot:\n%s", want, got)
	}
	if strings.Index(got, "## Findings") > strings.Index(got, "## Contents") || strings.Index(got, "## Contents") > strings.Index(got, `## <a id="f1">`) {
		t.Errorf("Contents is not between Findings and the first flow:\n%s", got)
	}
	pre := fixture(t, "preflight_failed")
	if !strings.Contains(pre, "|\n\n## Contents\n\n- [F1: x](#f1) ⏭️ skipped\n- [F2: y/z](#f2) ⏭️ skipped\n\n## ") {
		t.Errorf("without findings or goals, Contents follows the table and names each flow by id:\n%s", pre)
	}
}

func TestContentsEscapesBracketsInItsLinkText(t *testing.T) {
	got := render(t, started, `{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a","description":"Keeps [a] and a\\[b, x](y)."}
{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"flow_finished","flow":"g/a","verdict":"pass"}`, finished)
	if want := "- [F1: g/a — Keeps \\[a\\] and a\\\\\\[b, x\\](y).](#f1) ✅ pass\n"; !strings.Contains(got, want) {
		t.Errorf("want\n%sgot:\n%s", want, got)
	}
}

func TestNoContentsWithoutFlows(t *testing.T) {
	if got := render(t, `{"seq":1,"ts":"2026-12-04T16:41:37Z","type":"run_started","schema":1,"engine_version":"v0.4.0","run_id":"r1","flows":[]}`, finished); strings.Contains(got, "## Contents") {
		t.Errorf("a run without flows has Contents:\n%s", got)
	}
}
