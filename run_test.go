package assay_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// project writes a test repo with an .assay/ directory holding the given
// files (paths relative to .assay/) and returns the repo root.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, ".assay", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// extraTypes are the custom surface types the running test registered.
var extraTypes []*surface.Type

// registerSurfaceType makes ty known to the projects the test opens with
// openProject, until it ends.
func registerSurfaceType(t testing.TB, ty *surface.Type) {
	t.Helper()
	extraTypes = append(extraTypes, ty)
	t.Cleanup(func() { extraTypes = nil })
}

// openWithTypes opens the project at root with the test's custom surface types.
func openWithTypes(root string) (*assay.Project, error) {
	return assay.Open(root, assay.WithSurfaceTypes(extraTypes...))
}

const minimalConfig = "version: 1\n"

func run(t *testing.T, root string) *assay.RunResult {
	t.Helper()
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func readEvents(t *testing.T, runDir string) []evidence.Event {
	t.Helper()
	r, err := evidence.ReadRun(runDir)
	if err != nil {
		t.Fatalf("ReadRun: %v", err)
	}
	return r.Events
}

func types(events []evidence.Event) []evidence.Type {
	var out []evidence.Type
	for _, e := range events {
		out = append(out, e.Type)
	}
	return out
}

func TestPassingFlowCompletesWithPassAndReadableEvidence(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/orders/refund_paid.star": `"""A paid order can be refunded."""

def verify(ctx):
    ctx.step("Totals add up")
    expect(1 + 1, "sum").to_equal(2)
    ctx.step("Names match")
    expect("refund", "name").to_equal("refund")
`,
	})

	res := run(t, root)

	if res.Outcome != assay.OutcomeCompleted {
		t.Errorf("outcome = %q, want %q", res.Outcome, assay.OutcomeCompleted)
	}
	if len(res.Flows) != 1 || res.Flows[0].ID != "orders/refund_paid" || res.Flows[0].Verdict != assay.VerdictPass {
		t.Fatalf("flows = %+v, want one pass for orders/refund_paid", res.Flows)
	}
	if filepath.Dir(res.RunDir) != filepath.Join(root, ".assay", "runs") {
		t.Errorf("run dir %q is not under .assay/runs", res.RunDir)
	}

	events := readEvents(t, res.RunDir)
	want := []evidence.Type{
		evidence.RunStarted,
		evidence.FlowStarted,
		evidence.PhaseStarted,
		evidence.StepStarted, evidence.Expect, evidence.StepFinished,
		evidence.StepStarted, evidence.Expect, evidence.StepFinished,
		evidence.PhaseFinished,
		evidence.FlowFinished,
		evidence.RunFinished,
	}
	if got := types(events); !slices.Equal(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	for i, e := range events {
		if e.Seq != int64(i+1) {
			t.Errorf("event %d has seq %d, want %d", i, e.Seq, i+1)
		}
		if e.TS.IsZero() {
			t.Errorf("event %d has no ts", e.Seq)
		}
	}

	fs := events[1].Payload.(*evidence.FlowStartedData)
	if events[1].Flow != "orders/refund_paid" || fs.Description != "A paid order can be refunded." {
		t.Errorf("flow_started = %+v / %+v", events[1], fs)
	}
	if events[3].Step != "Totals add up" || events[3].Phase != "verify" {
		t.Errorf("first step_started = %+v", events[3])
	}
	for _, e := range events {
		finished := e.Type == evidence.StepFinished || e.Type == evidence.PhaseFinished ||
			e.Type == evidence.FlowFinished || e.Type == evidence.RunFinished
		if finished && e.DurationMS == nil {
			t.Errorf("%s (seq %d) has no duration_ms", e.Type, e.Seq)
		}
	}
	ff := events[10].Payload.(*evidence.FlowFinishedData)
	if ff.Verdict != evidence.VerdictPass {
		t.Errorf("flow_finished verdict = %q", ff.Verdict)
	}
	rf := events[11].Payload.(*evidence.RunFinishedData)
	if rf.Outcome != evidence.OutcomeCompleted {
		t.Errorf("run_finished outcome = %q", rf.Outcome)
	}
}

func TestFailingExpectationEndsVerifyWithFail(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/orders/totals.star": `"""Order totals are right."""

def verify(ctx):
    ctx.step("Total is computed")
    order = {"id": "o-1", "total": 41, "lines": [1, 2, 3]}
    expect(order, "order").to_equal({"id": "o-1", "total": 42, "lines": [1, 2, 3]})
    ctx.step("Never reached")
    expect(1, "unreached").to_equal(1)
`,
	})

	res := run(t, root)

	if res.Outcome != assay.OutcomeCompleted {
		t.Errorf("outcome = %q, want completed", res.Outcome)
	}
	if res.Flows[0].Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%s), want fail", res.Flows[0].Verdict, res.Flows[0].Reason)
	}

	events := readEvents(t, res.RunDir)
	var expects []*evidence.ExpectData
	for _, e := range events {
		if e.Type == evidence.StepStarted && e.Step == "Never reached" {
			t.Errorf("step after the failure was started: %+v", e)
		}
		if e.Type == evidence.Expect {
			expects = append(expects, e.Payload.(*evidence.ExpectData))
		}
	}
	if len(expects) != 1 {
		t.Fatalf("got %d expect events, want 1", len(expects))
	}
	got := expects[0]
	if got.Label != "order" || got.Matcher != "to_equal" || got.OK {
		t.Errorf("expect event = %+v", got)
	}
	wantActual := map[string]any{"id": "o-1", "total": float64(41), "lines": []any{float64(1), float64(2), float64(3)}}
	if !reflect.DeepEqual(got.Actual, wantActual) {
		t.Errorf("actual = %#v, want %#v", got.Actual, wantActual)
	}
	wantExpected := map[string]any{"id": "o-1", "total": float64(42), "lines": []any{float64(1), float64(2), float64(3)}}
	if !reflect.DeepEqual(got.Expected, wantExpected) {
		t.Errorf("expected = %#v, want %#v", got.Expected, wantExpected)
	}

	last := events[len(events)-2] // flow_finished, before run_finished
	if ff := last.Payload.(*evidence.FlowFinishedData); last.Type != evidence.FlowFinished || ff.Verdict != evidence.VerdictFail {
		t.Errorf("flow_finished = %+v", last)
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
