package assay_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// terminalConfig declares one Terminal surface, shell, bound in the local
// environment, which is the default.
const terminalConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: {}
`

func runWith(t *testing.T, root string, opts assay.RunOptions) *assay.RunResult {
	t.Helper()
	p, err := assay.Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := p.Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// calls returns the call_started and call_finished payloads of a run, in
// order.
func calls(t *testing.T, runDir string) ([]*evidence.CallStartedData, []*evidence.CallFinishedData) {
	t.Helper()
	var started []*evidence.CallStartedData
	var finished []*evidence.CallFinishedData
	startSeqs := map[int64]bool{}
	for _, e := range readEvents(t, runDir) {
		switch e.Type {
		case evidence.CallStarted:
			started = append(started, e.Payload.(*evidence.CallStartedData))
			startSeqs[e.Seq] = true
		case evidence.CallFinished:
			cf := e.Payload.(*evidence.CallFinishedData)
			if !startSeqs[cf.Call] {
				t.Errorf("call_finished (seq %d) links to %d, which is no call_started", e.Seq, cf.Call)
			}
			finished = append(finished, cf)
		}
	}
	return started, finished
}

func TestShellRunPassesAndRecordsTheExchange(t *testing.T) {
	t.Setenv("ASSAY_TEST_INHERITED", "not-allowlisted")
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/echo.star": `"""The shell echoes its input."""

def verify(ctx, shell):
    ctx.step("Echo")
    res = shell.run(["sh", "-c", "cat; echo err >&2; echo $GREETING"], stdin = "hi ", env = {"GREETING": "hello"})
    expect(res.exit_code, "exit code").to_equal(0)
    expect(res.stdout, "stdout").to_equal("hi hello\n")
    expect(res.stderr, "stderr").to_equal("err\n")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if res.Flows[0].Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", res.Flows[0].Verdict, res.Flows[0].Reason)
	}
	started, finished := calls(t, res.RunDir)
	if len(started) != 1 || len(finished) != 1 {
		t.Fatalf("got %d call_started and %d call_finished, want one of each", len(started), len(finished))
	}
	cs, cf := started[0], finished[0]
	if cs.Surface != "shell" || cs.Primitive != "run" {
		t.Errorf("call_started = %+v, want shell.run", cs)
	}
	if cs.Args["stdin"] != "hi " {
		t.Errorf("recorded stdin = %#v", cs.Args["stdin"])
	}
	wantArgv := []any{"sh", "-c", "cat; echo err >&2; echo $GREETING"}
	if argv, _ := cf.Detail["argv"].([]any); !slices.Equal(argv, wantArgv) {
		t.Errorf("recorded argv = %#v, want %#v", cf.Detail["argv"], wantArgv)
	}
	env, _ := cf.Detail["env"].(map[string]any)
	if env["GREETING"] != "hello" || env["PATH"] == nil {
		t.Errorf("recorded env = %#v, want GREETING and PATH", env)
	}
	if _, leaked := env["ASSAY_TEST_INHERITED"]; leaked {
		t.Errorf("recorded env holds a variable outside the allowlist: %#v", env)
	}
	result, _ := cf.Result.(map[string]any)
	if result["exit_code"] != float64(0) || result["stdout"] != "hi hello\n" || result["stderr"] != "err\n" {
		t.Errorf("recorded result = %#v", cf.Result)
	}
	if cf.Error != "" {
		t.Errorf("call_finished error = %q, want none", cf.Error)
	}
}

func TestShellRunStringGoesThroughSh(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/pipe.star": `"""A string command runs through sh -c."""

def verify(ctx, shell):
    ctx.step("Pipe")
    res = shell.run("printf '{\"n\": 3}' | cat")
    expect(res.json(), "parsed").to_equal({"n": 3})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if res.Flows[0].Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", res.Flows[0].Verdict, res.Flows[0].Reason)
	}
	_, finished := calls(t, res.RunDir)
	argv, _ := finished[0].Detail["argv"].([]any)
	if len(argv) != 3 || argv[0] != "sh" || argv[1] != "-c" || !strings.Contains(argv[2].(string), "printf") {
		t.Errorf("recorded argv = %#v, want sh -c …", finished[0].Detail["argv"])
	}
}

func TestNonZeroExitFailsUnderCheckAndIsReturnedWithoutIt(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/checked.star": `"""A failing command fails the flow."""

def verify(ctx, shell):
    ctx.step("Fails")
    shell.run("echo nope >&2; exit 3")
    ctx.step("Never reached")
`,
		"flows/unchecked.star": `"""A failing command can be judged with check=False."""

def verify(ctx, shell):
    ctx.step("Exit code is 3")
    res = shell.run("exit 3", check = False)
    expect(res.exit_code, "exit code").to_equal(3)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	checked, unchecked := res.Flows[0], res.Flows[1]
	if checked.Verdict != assay.VerdictFail || !strings.Contains(checked.Reason, "code 3") {
		t.Errorf("checked: verdict %q (%s), want fail naming exit code 3", checked.Verdict, checked.Reason)
	}
	if unchecked.Verdict != assay.VerdictPass {
		t.Errorf("unchecked: verdict %q (%s), want pass", unchecked.Verdict, unchecked.Reason)
	}
	for _, e := range readEvents(t, res.RunDir) {
		if e.Step == "Never reached" && e.Type != evidence.StepNotReached {
			t.Errorf("checked flow went on after the failed call: %+v", e)
		}
		if e.Type == evidence.CallFinished && e.Flow == "checked" {
			cf := e.Payload.(*evidence.CallFinishedData)
			if r, _ := cf.Result.(map[string]any); r["exit_code"] != float64(3) || r["stderr"] != "nope\n" {
				t.Errorf("failed call's result is not recorded in full: %#v", cf.Result)
			}
		}
	}
}

func TestCallTimeoutIsAnEnvironmentErrorNamedAsCallScope(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/slow.star": `"""A hanging command times out."""

def verify(ctx, shell):
    ctx.step("Hangs")
    shell.run("sleep 30", timeout = "200ms")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	got := res.Flows[0]
	if got.Verdict != assay.VerdictError || got.Kind != assay.KindEnvironment {
		t.Fatalf("verdict %q kind %q (%s), want error/environment", got.Verdict, got.Kind, got.Reason)
	}
	if !strings.Contains(got.Reason, "timeout") || !strings.Contains(got.Reason, "call") {
		t.Errorf("reason %q does not name a call-scope timeout", got.Reason)
	}
}

func TestOutputOverTheCapIsAnErrorWithAHintAndNotTruncated(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/loud.star": `"""A command prints too much."""

def verify(ctx, shell):
    ctx.step("Floods stdout")
    shell.run("head -c 5000000 /dev/zero")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	got := res.Flows[0]
	if got.Verdict != assay.VerdictError || !strings.Contains(got.Reason, "hint") {
		t.Fatalf("verdict %q (%s), want error with a hint", got.Verdict, got.Reason)
	}
	_, finished := calls(t, res.RunDir)
	if len(finished) != 1 || finished[0].Result != nil {
		t.Errorf("call_finished holds a (truncated) result: %+v", finished)
	}
}

// twoEnvConfig binds shell only in local, and selects no environment by
// default.
const twoEnvConfig = `version: 1
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: { env: { WHERE: local } }
  staging: {}
`

const whereFlow = `"""Reports where it ran."""

def verify(ctx, shell):
    ctx.step("Where")
    expect(shell.run("echo $WHERE").stdout, "where").to_equal("local\n")
`

func TestFlowUsingAnUnboundSurfaceIsSkippedNamingIt(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": twoEnvConfig, "flows/where.star": whereFlow})

	res := runWith(t, root, assay.RunOptions{Env: "staging"})

	got := res.Flows[0]
	if got.Verdict != assay.VerdictSkipped || !strings.Contains(got.Reason, `"shell"`) || !strings.Contains(got.Reason, "staging") {
		t.Fatalf("verdict %q (%s), want skipped naming surface shell and environment staging", got.Verdict, got.Reason)
	}
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type == evidence.PhaseStarted || e.Type == evidence.CallStarted {
			t.Errorf("skipped flow recorded %s", e.Type)
		}
	}
}

func TestEnvironmentIsChosenByOptionThenVariableThenDefault(t *testing.T) {
	const config = `version: 1
defaults: { environment: a }
surfaces:
  shell: { type: terminal }
environments:
  a: { shell: { env: { WHERE: a } } }
  b: { shell: { env: { WHERE: b } } }
  c: { shell: { env: { WHERE: c } } }
`
	cases := []struct {
		name, option, variable, want string
	}{
		{"option wins", "c", "b", "c"},
		{"variable next", "", "b", "b"},
		{"default last", "", "", "a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(assay.EnvVar, tc.variable)
			root := project(t, map[string]string{
				"config.yaml": config,
				"flows/where.star": `"""Reports where it ran."""

def verify(ctx, shell):
    ctx.step("Where")
    expect(shell.run("printf %s $WHERE").stdout, "where").to_equal("` + tc.want + `")
`,
			})
			res := runWith(t, root, assay.RunOptions{Env: tc.option})
			if res.Env != tc.want || res.Flows[0].Verdict != assay.VerdictPass {
				t.Errorf("env %q, verdict %q (%s); want env %q and pass", res.Env, res.Flows[0].Verdict, res.Flows[0].Reason, tc.want)
			}
		})
	}
}

func TestRunWithoutAnEnvironmentIsAnError(t *testing.T) {
	t.Setenv(assay.EnvVar, "")
	root := project(t, map[string]string{"config.yaml": twoEnvConfig, "flows/where.star": whereFlow})
	p, err := assay.Open(root)
	if err != nil {
		t.Fatal(err)
	}

	_, err = p.Run(context.Background(), assay.RunOptions{})
	if !errors.Is(err, assay.ErrNoEnvironment) {
		t.Errorf("Run error = %v, want ErrNoEnvironment", err)
	}
	_, err = p.Run(context.Background(), assay.RunOptions{Env: "nowhere"})
	if !errors.Is(err, assay.ErrUnknownEnvironment) {
		t.Errorf("Run error = %v, want ErrUnknownEnvironment", err)
	}
}

func TestOnlyAllowlistedAndInheritedVariablesReachTheProcess(t *testing.T) {
	t.Setenv("ASSAY_TEST_SHARED", "shared")
	t.Setenv("ASSAY_TEST_PRIVATE", "private")
	t.Setenv("HOME", "/home/tester")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal, inherit_env: [ASSAY_TEST_SHARED] }
environments:
  local:
    shell: { env: { ADDED: yes } }
`,
		"flows/env.star": `"""Sees only the allowed variables."""

ALLOWED = ["PATH", "HOME", "USER", "LANG", "TMPDIR", "KUBECONFIG", "ASSAY_TEST_SHARED", "ADDED"]

def verify(ctx, shell):
    ctx.step("Env")
    lines = shell.run(["env"]).stdout.splitlines()
    expect([l for l in lines if l.split("=")[0] not in ALLOWED], "variables outside the allowlist").to_equal([])
    expect([l for l in lines if l.split("=")[0] in ["HOME", "ASSAY_TEST_SHARED", "ADDED"]], "allowed variables").to_equal(
        ["ADDED=yes", "ASSAY_TEST_SHARED=shared", "HOME=/home/tester"])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if got := res.Flows[0]; got.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", got.Verdict, got.Reason)
	}
}

func TestFlowNamingAnUndeclaredSurfaceIsRejected(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/typo.star": `"""Uses a surface nobody declared."""

def verify(ctx, shel):
    pass
`,
	})
	p, err := assay.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Run(context.Background(), assay.RunOptions{})
	if err == nil || !strings.Contains(err.Error(), `"shel"`) {
		t.Fatalf("Run error = %v, want one naming the undeclared surface", err)
	}
}
