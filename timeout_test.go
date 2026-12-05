package assay_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// cleanupLogs gives the messages logged by cleanups, which run after the
// phases and so carry no phase.
func cleanupLogs(events []evidence.Event) []string {
	var out []string
	for _, e := range events {
		if e.Type == evidence.Log && e.Phase == "" {
			out = append(out, e.Payload.(*evidence.LogData).Message)
		}
	}
	return out
}

func TestFlowExceedingItsHeaderTimeoutIsATimeoutErrorAndStillCleansUp(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/slow.star": `"""Waits longer than its timeout allows."""

flow(timeout = "300ms")

def undo(ctx):
    ctx.log("undone")

def verify(ctx, shell):
    ctx.step("Wait")
    ctx.defer(undo, ctx)
    shell.run("sleep 5")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment {
		t.Errorf("verdict = %q kind %q (%s), want error/environment", v.Verdict, v.Kind, v.Reason)
	}
	if !strings.HasPrefix(v.Reason, "timeout (scope: flow)") || !strings.Contains(v.Reason, "300ms") {
		t.Errorf("reason = %q, want a flow-scope timeout naming 300ms", v.Reason)
	}
	if res.Outcome != assay.OutcomeCompleted {
		t.Errorf("outcome = %q, want completed", res.Outcome)
	}
	if got := cleanupLogs(readEvents(t, res.RunDir)); len(got) != 1 || got[0] != "undone" {
		t.Errorf("cleanup logs = %q, want the cleanup to run", got)
	}
}

func TestBusyStarlarkLoopIsStoppedByTheFlowTimeout(t *testing.T) {
	v, _ := runFlow(t, `"""Spins without making a call."""

flow(timeout = "100ms")

def verify(ctx):
    ctx.step("Spin")
    xs = list(range(200000))
    for i in range(300):
        sorted(xs, reverse = i % 2 == 0)
`)

	if v.Verdict != assay.VerdictError || !strings.HasPrefix(v.Reason, "timeout (scope: flow)") {
		t.Errorf("verdict = %q (%s), want error with a flow-scope timeout", v.Verdict, v.Reason)
	}
}

func TestFlowTimeoutOptionBoundsFlowsAndTheHeaderOverridesIt(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/bounded.star": `"""Has no header, so the run's flow timeout bounds it."""

def verify(ctx, shell):
    ctx.step("Wait")
    shell.run("sleep 5")
`,
		"flows/own.star": `"""Sets a longer timeout than the run's."""

flow(timeout = "10s")

def verify(ctx, shell):
    ctx.step("Wait briefly")
    shell.run("sleep 0.5")
`,
	})

	res := runWith(t, root, assay.RunOptions{FlowTimeout: 200 * time.Millisecond})

	verdicts := map[string]assay.FlowVerdict{}
	for _, v := range res.Flows {
		verdicts[v.ID] = v
	}
	if v := verdicts["bounded"]; v.Verdict != assay.VerdictError || v.Reason != "timeout (scope: flow): did not finish within 200ms" {
		t.Errorf("bounded = %q (%s), want a 200ms flow-scope timeout", v.Verdict, v.Reason)
	}
	if v := verdicts["own"]; v.Verdict != assay.VerdictPass {
		t.Errorf("own = %q (%s), want pass under its own header timeout", v.Verdict, v.Reason)
	}
}

func TestRunTimeoutAbortsTheRunAndSkipsTheRemainingFlows(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/a_slow.star": `"""Outlasts the run."""

def undo(ctx):
    ctx.log("undone")

def verify(ctx, shell):
    ctx.step("Wait")
    ctx.defer(undo, ctx)
    shell.run("sleep 5")
`,
		"flows/b_later.star": `"""Would run after the slow one."""

def verify(ctx):
    ctx.step("Never")
    expect(1, "one").to_equal(1)
`,
	})

	res := runWith(t, root, assay.RunOptions{Timeout: 300 * time.Millisecond})

	if res.Outcome != assay.OutcomeAborted {
		t.Errorf("outcome = %q, want aborted", res.Outcome)
	}
	want := []assay.FlowVerdict{
		{ID: "a_slow", Verdict: assay.VerdictError, Reason: "timeout (scope: run): did not finish within 300ms", Kind: assay.KindEnvironment},
		{ID: "b_later", Verdict: assay.VerdictSkipped, Reason: "run aborted: timeout (scope: run): did not finish within 300ms"},
	}
	if !reflect.DeepEqual(res.Flows, want) {
		t.Errorf("flows = %+v\nwant    %+v", res.Flows, want)
	}
	events := readEvents(t, res.RunDir)
	if got := cleanupLogs(events); len(got) != 1 {
		t.Errorf("cleanup logs = %q, want the slow flow's cleanup to run", got)
	}
	last := events[len(events)-1]
	if rf, ok := last.Payload.(*evidence.RunFinishedData); !ok || rf.Outcome != evidence.OutcomeAborted || rf.Reason != "timeout (scope: run): did not finish within 300ms" {
		t.Errorf("last event = %+v %+v, want run_finished aborted naming the run timeout", last, last.Payload)
	}
}

func TestCleanupsOverTheGraceBudgetAreRecordedAsNotFinishedWithFindings(t *testing.T) {
	assay.SetCleanupGrace(t, 300*time.Millisecond)
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/slow_cleanup.star": `"""Its cleanups outlast the grace budget."""

def undo(ctx, what):
    ctx.log("undo " + what)

def wait(shell, id):
    shell.run("sleep 5")

def verify(ctx, shell):
    ctx.step("Create")
    ctx.defer(undo, ctx, "first")
    ctx.defer(wait, shell, ctx.uid("ord"))
    expect(1, "one").to_equal(1)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass: cleanups never change it", v.Verdict, v.Reason)
	}
	events := readEvents(t, res.RunDir)
	var outcomes []evidence.CleanupOutcome
	for _, e := range events {
		if cf, ok := e.Payload.(*evidence.CleanupFinishedData); ok {
			outcomes = append(outcomes, cf.Outcome)
			if !strings.Contains(cf.Error, "timeout (scope: cleanup): did not finish within 300ms") {
				t.Errorf("cleanup error = %q, want the grace timeout", cf.Error)
			}
		}
	}
	if want := []evidence.CleanupOutcome{evidence.CleanupNotFinished, evidence.CleanupNotRun}; !reflect.DeepEqual(outcomes, want) {
		t.Errorf("cleanup outcomes = %q, want %q", outcomes, want)
	}
	if len(res.Findings) != 2 || len(res.Findings[0].Leftovers) != 1 {
		t.Errorf("findings = %+v, want one per unfinished cleanup, the first naming its uid", res.Findings)
	}
	if got := cleanupLogs(events); len(got) != 0 {
		t.Errorf("cleanup logs = %q, want none: the budget ran out before undo", got)
	}
}

func TestInterruptingTheRunEndsTheCurrentFlowAndSkipsTheRest(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/a_waits.star": `"""Is interrupted while it waits."""

def undo(ctx):
    ctx.log("undone")

def verify(ctx, shell):
    ctx.step("Wait")
    ctx.defer(undo, ctx)
    poll(lambda: shell.run("sleep 5"), until = lambda r: True)
`,
		"flows/b_later.star": `"""Would run after the interrupted one."""

def verify(ctx):
    ctx.step("Never")
    expect(1, "one").to_equal(1)
`,
	})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	res, err := p.Run(ctx, assay.RunOptions{OnEvent: func(e evidence.Event) {
		if e.Type == evidence.CallStarted {
			cancel()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Outcome != assay.OutcomeAborted || res.Reason != "interrupted" {
		t.Errorf("outcome = %q (%s), want aborted/interrupted", res.Outcome, res.Reason)
	}
	want := []assay.FlowVerdict{
		{ID: "a_waits", Verdict: assay.VerdictError, Reason: "interrupted", Kind: assay.KindEnvironment},
		{ID: "b_later", Verdict: assay.VerdictSkipped, Reason: "run aborted: interrupted"},
	}
	if !reflect.DeepEqual(res.Flows, want) {
		t.Errorf("flows = %+v\nwant    %+v", res.Flows, want)
	}
	events := readEvents(t, res.RunDir)
	if got := cleanupLogs(events); len(got) != 1 {
		t.Errorf("cleanup logs = %q, want the interrupted flow's cleanup to run", got)
	}
	for _, e := range events {
		switch d := e.Payload.(type) {
		case *evidence.ExpectData:
			t.Errorf("poll recorded an attempt judgement %+v; the interrupted attempt is not a non-match", d)
		case *evidence.PollFinishedData:
			if d.Outcome != evidence.PollError || d.Error != "interrupted" {
				t.Errorf("poll_finished = %+v, want error/interrupted", d)
			}
		case *evidence.CallFinishedData:
			if d.Error != "interrupted" {
				t.Errorf("call_finished error = %q, want interrupted", d.Error)
			}
		}
	}
}
