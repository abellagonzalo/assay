package assay_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// verifyFlow runs one flow whose verify body is body (indented by the
// caller's lines being joined under "def verify(ctx):") and returns its
// verdict and evidence.
func verifyFlow(t *testing.T, body string) (assay.FlowVerdict, []evidence.Event) {
	t.Helper()
	var src strings.Builder
	src.WriteString("\"\"\"A flow under test.\"\"\"\n\ndef verify(ctx):\n")
	for _, line := range strings.Split(strings.Trim(body, "\n"), "\n") {
		src.WriteString("    " + line + "\n")
	}
	root := project(t, map[string]string{
		"config.yaml":     minimalConfig,
		"flows/test.star": src.String(),
	})
	res := run(t, root)
	if len(res.Flows) != 1 {
		t.Fatalf("flows = %+v", res.Flows)
	}
	return res.Flows[0], readEvents(t, res.RunDir)
}

func expects(events []evidence.Event) []*evidence.ExpectData {
	var out []*evidence.ExpectData
	for _, e := range events {
		if e.Type == evidence.Expect {
			out = append(out, e.Payload.(*evidence.ExpectData))
		}
	}
	return out
}

func TestToEqualFailureListsEveryDifferingPathAndKeepsTheFullActual(t *testing.T) {
	v, events := verifyFlow(t, `
ctx.step("Order matches")
order = {"id": "o-1", "total": 41, "lines": [1, 2], "extra": True, "nested": {"a": "x"}}
expect(order, "order").to_equal({"id": "o-1", "total": 42, "lines": [1, 3, 4], "nested": {"a": "y"}})
`)

	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%s), want fail", v.Verdict, v.Reason)
	}
	got := expects(events)
	if len(got) != 1 {
		t.Fatalf("got %d expect events, want 1", len(got))
	}
	wantPaths := []string{
		`$.total: expected 42, got 41`,
		`$.lines[1]: expected 3, got 2`,
		`$.lines[2]: missing, expected 4`,
		`$.nested.a: expected "y", got "x"`,
		`$.extra: unexpected True`,
	}
	if !reflect.DeepEqual(got[0].Paths, wantPaths) {
		t.Errorf("paths = %q, want %q", got[0].Paths, wantPaths)
	}
	if got[0].Message != strings.Join(wantPaths, "\n") {
		t.Errorf("message = %q", got[0].Message)
	}
	wantActual := map[string]any{"id": "o-1", "total": float64(41), "lines": []any{float64(1), float64(2)}, "extra": true, "nested": map[string]any{"a": "x"}}
	if !reflect.DeepEqual(got[0].Actual, wantActual) {
		t.Errorf("actual = %#v, want %#v", got[0].Actual, wantActual)
	}
}

func TestToEqualDiffIsCappedAtTwentyLines(t *testing.T) {
	v, events := verifyFlow(t, `
expect(list(range(30)), "numbers").to_equal([n + 100 for n in range(30)])
`)

	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%s), want fail", v.Verdict, v.Reason)
	}
	e := expects(events)[0]
	if len(e.Paths) != 30 || e.Paths[29] != "$[29]: expected 129, got 29" {
		t.Errorf("event paths = %q, want all 30", e.Paths)
	}
	lines := strings.Split(e.Message, "\n")
	if len(lines) != 20 || lines[18] != "$[18]: expected 118, got 18" || lines[19] != "… and 11 more differing paths" {
		t.Errorf("message = %q, want 19 paths and a count of the rest", lines)
	}
	if len(e.Actual.([]any)) != 30 {
		t.Errorf("actual was not kept in full: %v", e.Actual)
	}
}

func TestMatchersAndTheirNegationsJudgeRepresentativeValues(t *testing.T) {
	cases := []struct {
		expectation string
		want        assay.Verdict
		message     string // of the expect event, when it fails
	}{
		{`expect(3, "n").to_equal(3)`, assay.VerdictPass, ""},
		{`expect(3, "n").not_.to_equal(4)`, assay.VerdictPass, ""},
		{`expect(3, "n").not_.to_equal(3)`, assay.VerdictFail, "expected a value other than 3"},
		{`expect("order o-17 PAID", "s").to_match("o-[0-9]+ PAID")`, assay.VerdictPass, ""},
		{`expect("order o-17 PAID", "s").to_match("^PAID")`, assay.VerdictFail, `expected a match for /^PAID/, got "order o-17 PAID"`},
		{`expect("order o-17", "s").not_.to_match("PAID")`, assay.VerdictPass, ""},
		{`expect("order PAID", "s").not_.to_match("PAID")`, assay.VerdictFail, `expected no match for /PAID/, got "order PAID"`},
		{`expect(5, "n").to_be_at_least(5)`, assay.VerdictPass, ""},
		{`expect(4.5, "n").to_be_at_least(5)`, assay.VerdictFail, "expected at least 5, got 4.5"},
		{`expect(4, "n").not_.to_be_at_least(5)`, assay.VerdictPass, ""},
		{`expect(6, "n").not_.to_be_at_least(5)`, assay.VerdictFail, "expected less than 5, got 6"},
		{`expect(5, "n").to_be_at_most(5.0)`, assay.VerdictPass, ""},
		{`expect(6, "n").to_be_at_most(5)`, assay.VerdictFail, "expected at most 5, got 6"},
		{`expect(6, "n").not_.to_be_at_most(5)`, assay.VerdictPass, ""},
		{`expect(5, "n").not_.to_be_at_most(5)`, assay.VerdictFail, "expected more than 5, got 5"},
	}
	for _, c := range cases {
		t.Run(c.expectation, func(t *testing.T) {
			v, events := verifyFlow(t, c.expectation)
			if v.Verdict != c.want {
				t.Fatalf("verdict = %q (%s), want %q", v.Verdict, v.Reason, c.want)
			}
			got := expects(events)
			if len(got) != 1 {
				t.Fatalf("got %d expect events, want 1", len(got))
			}
			if got[0].OK != (c.want == assay.VerdictPass) || got[0].Message != c.message {
				t.Errorf("expect event = %+v, want message %q", got[0], c.message)
			}
		})
	}
}

func TestNegatedExpectationIsRecordedAsNegated(t *testing.T) {
	_, events := verifyFlow(t, `expect(3, "n").not_.to_equal(4)`)
	e := expects(events)[0]
	if e.Matcher != "to_equal" || !e.Negated {
		t.Errorf("expect event = %+v, want matcher to_equal, negated", e)
	}
}

func TestMatcherMisuseIsAnAuthorError(t *testing.T) {
	cases := []string{
		`expect(42, "n").to_match("4")`,
		`expect("x", "s").to_match("(")`,
		`expect("5", "n").to_be_at_least(1)`,
		`expect("b", "s").to_be_at_least("a")`,
		`expect(None, "n").to_be_at_most(1)`,
	}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			v, events := verifyFlow(t, body)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Errorf("verdict = %q kind %q (%s), want error kind author", v.Verdict, v.Kind, v.Reason)
			}
			if n := len(expects(events)); n != 0 {
				t.Errorf("got %d expect events, want none", n)
			}
		})
	}
}

func TestToContain(t *testing.T) {
	const order = `{"id": "o-1", "status": "PAID", "total": 42, "meta": {"tags": ["a", "b"], "region": "eu"}, "items": [{"sku": "x", "status": "PAID"}, {"sku": "y", "status": "PENDING"}]}`
	cases := []struct {
		name, expectation string
		want              assay.Verdict
		message           string
	}{
		{"substring", `expect("order o-17 PAID", "s").to_contain("o-17")`, assay.VerdictPass, ""},
		{"missing substring", `expect("order o-17", "s").to_contain("PAID")`, assay.VerdictFail, `$: expected a string containing "PAID", got "order o-17"`},
		{"list element", `expect([1, 2, 3], "l").to_contain(2)`, assay.VerdictPass, ""},
		{"no list element", `expect([1, 2, 3], "l").to_contain(4)`, assay.VerdictFail, `$[?]: expected 4, got none of 1, 2, 3`},
		{"list element as a dict partial", `expect([{"a": 1, "b": 2}], "l").to_contain({"a": 1})`, assay.VerdictPass, ""},
		{"dict partial ignores extra keys", `expect(` + order + `, "o").to_contain({"status": "PAID", "meta": {"region": "eu"}})`, assay.VerdictPass, ""},
		{"dict missing key", `expect(` + order + `, "o").to_contain({"refunded": True})`, assay.VerdictFail, `$.refunded: missing, expected True`},
		{"nested scalar exact", `expect(` + order + `, "o").to_contain({"meta": {"region": "us"}})`, assay.VerdictFail, `$.meta.region: expected "us", got "eu"`},
		{"nested scalar exact type", `expect(` + order + `, "o").to_contain({"total": "42"})`, assay.VerdictFail, `$.total: expected "42", got 42`},
		{"nested list any order", `expect(` + order + `, "o").to_contain({"meta": {"tags": ["b", "a"]}, "items": [{"status": "PENDING"}, {"sku": "x"}]})`, assay.VerdictPass, ""},
		{"nested list subset", `expect(` + order + `, "o").to_contain({"meta": {"tags": ["b"]}})`, assay.VerdictPass, ""},
		{"nested list distinct elements", `expect(` + order + `, "o").to_contain({"meta": {"tags": ["a", "a"]}})`, assay.VerdictFail, `$.meta.tags[?]: expected "a", but each matching element already matches another expected element`},
		{"nested list first diverging path", `expect({"items": [{"sku": "x", "status": "PENDING"}]}, "o").to_contain({"items": [{"sku": "x", "status": "PAID"}]})`, assay.VerdictFail, `$.items[?].status: expected "PAID", got "PENDING"`},
		{"list element missing key", `expect([{"sku": "x"}], "l").to_contain({"sku": "x", "refunded": True})`, assay.VerdictFail, `$[?].refunded: missing, expected True`},
		{"negated", `expect([1, 2], "l").not_.to_contain(3)`, assay.VerdictPass, ""},
		{"negated holds", `expect("abc", "s").not_.to_contain("b")`, assay.VerdictFail, `expected a value not containing "b", got "abc"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, events := verifyFlow(t, c.expectation)
			if v.Verdict != c.want {
				t.Fatalf("verdict = %q (%s), want %q", v.Verdict, v.Reason, c.want)
			}
			if got := expects(events); len(got) != 1 || got[0].Message != c.message {
				t.Errorf("expect events = %+v, want one with message %q", got, c.message)
			}
		})
	}
}

func TestToContainMisuseIsAnAuthorError(t *testing.T) {
	for _, body := range []string{
		`expect("abc", "s").to_contain(1)`,
		`expect({"a": 1}, "d").to_contain("a")`,
		`expect(42, "n").to_contain(4)`,
	} {
		t.Run(body, func(t *testing.T) {
			v, _ := verifyFlow(t, body)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Errorf("verdict = %q kind %q (%s), want error kind author", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestLogIsRecordedInTheCurrentStepAndChangesNoVerdict(t *testing.T) {
	v, events := verifyFlow(t, `
ctx.step("Look around")
ctx.log("order created", {"id": "o-1", "lines": [1, 2]})
ctx.log("plain note")
`)

	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	var logs []evidence.Event
	for _, e := range events {
		if e.Type == evidence.Log {
			logs = append(logs, e)
		}
	}
	if len(logs) != 2 {
		t.Fatalf("got %d log events, want 2", len(logs))
	}
	first := logs[0].Payload.(*evidence.LogData)
	if logs[0].Step != "Look around" || logs[0].Phase != "verify" || first.Message != "order created" ||
		!reflect.DeepEqual(first.Data, map[string]any{"id": "o-1", "lines": []any{float64(1), float64(2)}}) {
		t.Errorf("first log = %+v / %+v", logs[0], first)
	}
	if second := logs[1].Payload.(*evidence.LogData); second.Message != "plain note" || second.Data != nil {
		t.Errorf("second log = %+v", second)
	}
}

func TestWorkBeforeTheFirstStepLandsInAnImplicitUntitledStepWithAWarning(t *testing.T) {
	v, events := verifyFlow(t, `
expect(1, "one").to_equal(1)
ctx.log("still untitled")
ctx.step("Titled")
expect(2, "two").to_equal(2)
`)

	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	var got []evidence.Type
	for _, e := range events {
		if e.Phase == "verify" {
			got = append(got, e.Type)
		}
	}
	want := []evidence.Type{
		evidence.PhaseStarted,
		evidence.Problem, evidence.StepStarted, evidence.Expect, evidence.Log, evidence.StepFinished,
		evidence.StepStarted, evidence.Expect, evidence.StepFinished,
		evidence.PhaseFinished,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("verify events = %v, want %v", got, want)
	}
	for _, e := range events {
		switch e.Type {
		case evidence.Problem:
			p := e.Payload.(*evidence.ProblemData)
			if p.Code != "implicit_step" || p.Severity != evidence.SeverityWarning || !strings.Contains(p.Hint, "ctx.step") ||
				p.File != ".assay/flows/test.star" || p.Line != 4 || p.Col == 0 {
				t.Errorf("problem = %+v, want warning implicit_step at .assay/flows/test.star:4 hinting at ctx.step", p)
			}
		case evidence.StepStarted:
			if s, _ := e.Payload.(*evidence.StepStartedData); e.Step == "" && (s == nil || !s.Implicit) {
				t.Errorf("untitled step_started %+v is not marked implicit", e)
			}
		}
	}
}

func TestSurfaceCallBeforeTheFirstStepLandsInTheImplicitStep(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/echo.star": `"""The shell runs."""

def verify(ctx, shell):
    shell.run("true")
`,
	})

	res := run(t, root)

	if res.Flows[0].Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", res.Flows[0].Verdict, res.Flows[0].Reason)
	}
	var got []evidence.Type
	for _, e := range readEvents(t, res.RunDir) {
		if e.Phase == "verify" && e.Type != evidence.PhaseStarted && e.Type != evidence.PhaseFinished {
			got = append(got, e.Type)
		}
	}
	want := []evidence.Type{evidence.Problem, evidence.StepStarted, evidence.CallStarted, evidence.CallFinished, evidence.StepFinished}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("verify events = %v, want %v", got, want)
	}
}

func TestStepsAfterAFailureAreRecordedAsNotReached(t *testing.T) {
	v, events := verifyFlow(t, `
ctx.step("First")
expect(1, "one").to_equal(1)
ctx.step("Second")
expect(1, "one").to_equal(2)
ctx.step("Third")
for n in [1, 2]:
    ctx.step("Fourth")
`)

	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%s), want fail", v.Verdict, v.Reason)
	}
	var notReached []string
	for _, e := range events {
		if e.Type == evidence.StepNotReached {
			if e.Phase != "verify" {
				t.Errorf("step_not_reached outside verify: %+v", e)
			}
			notReached = append(notReached, e.Step)
		}
	}
	if want := []string{"Third", "Fourth"}; !reflect.DeepEqual(notReached, want) {
		t.Errorf("not reached = %q, want %q", notReached, want)
	}
}
