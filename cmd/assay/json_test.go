package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shellConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  db: { type: sql }
environments:
  local:
    shell: {}
`

// decode parses stdout as the one JSON document it must hold.
func decode(t *testing.T, r result) map[string]any {
	t.Helper()
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, r.stdout)
	}
	if dec.More() {
		t.Fatalf("stdout holds more than one JSON document:\n%s", r.stdout)
	}
	return out
}

func flowNamed(t *testing.T, s map[string]any, id string) map[string]any {
	t.Helper()
	for _, f := range s["flows"].([]any) {
		if f := f.(map[string]any); f["id"] == id {
			return f
		}
	}
	t.Fatalf("no flow %q in %v", id, s["flows"])
	return nil
}

func mixedProject(t *testing.T) string {
	return writeProject(t, map[string]string{
		".assay/config.yaml":   shellConfig,
		".assay/flows/ok.star": passing,
		".assay/flows/bad.star": `"""Fails."""

def verify(ctx, shell):
    ctx.step("Say hi")
    res = shell.run(["echo", "hi"])
    expect(res.stdout, "greeting").to_equal("bye\n")
`,
		".assay/flows/broken.star": `"""Errors."""

def verify(ctx):
    ctx.step("One")
    fail("the environment is down")
`,
		".assay/flows/needs_db.star": `"""Needs a surface local does not bind."""

def verify(ctx, db):
    ctx.step("One")
    db.query("SELECT 1")
`,
		".assay/flows/leaky.star": `"""Passes, but its cleanup fails."""

def verify(ctx):
    ctx.step("Create")
    ctx.defer(fail, "HTTP 500")
    expect(1, "one").to_equal(1)
`,
	})
}

func TestRunJSONPutsOnlyTheSummaryOnStdoutAndTheLiveConsoleOnStderr(t *testing.T) {
	root := mixedProject(t)

	r := assay(t, root, "run", "--json")

	if r.code != 2 {
		t.Fatalf("exit = %d, want 2 (an error outranks a fail)\nstderr: %s", r.code, r.stderr)
	}
	s := decode(t, r)
	if s["run_id"] == "" || s["run_dir"] == "" || s["outcome"] != "completed" {
		t.Errorf("header = %v", s)
	}
	if !filepath.IsAbs(s["run_dir"].(string)) {
		t.Errorf("run_dir = %v, want an absolute path", s["run_dir"])
	}
	for _, line := range []string{"pass    ok", "fail    bad", "error   broken"} {
		if !strings.Contains(r.stderr, line) {
			t.Errorf("stderr lacks the live line %q:\n%s", line, r.stderr)
		}
	}
	if strings.Contains(r.stdout, "pass    ok") {
		t.Errorf("stdout holds live console output:\n%s", r.stdout)
	}

	if f := flowNamed(t, s, "ok"); f["verdict"] != "pass" {
		t.Errorf("ok = %v", f)
	}
	f := flowNamed(t, s, "bad")
	fail := f["failure"].(map[string]any)
	for _, key := range []string{"label", "matcher", "expected", "actual", "paths", "file", "line", "stack", "call"} {
		if fail[key] == nil {
			t.Errorf("bad.failure.%s is missing: %v", key, fail)
		}
	}
	if f := flowNamed(t, s, "broken"); f["verdict"] != "error" || f["kind"] != "environment" {
		t.Errorf("broken = %v", f)
	}
	if f := flowNamed(t, s, "needs_db"); f["verdict"] != "skipped" || f["reason"] == "" {
		t.Errorf("needs_db = %v", f)
	}
	findings := s["findings"].([]any)
	if len(findings) != 1 || findings[0].(map[string]any)["flow"] != "leaky" {
		t.Errorf("findings = %v, want leaky's failed cleanup", findings)
	}
}

func TestRunJSONOfAFailedPreflightListsTheProblems(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":       "version: 1\n",
		".assay/flows/broken.star": "\"\"\"Broken.\"\"\"\ndef verify(ctx:\n",
	})

	r := assay(t, root, "run", "--json")

	if r.code != 3 {
		t.Fatalf("exit = %d, want 3", r.code)
	}
	s := decode(t, r)
	problems := s["problems"].([]any)
	if len(problems) == 0 || problems[0].(map[string]any)["code"] != "syntax_error" {
		t.Errorf("problems = %v", problems)
	}
	if s["outcome"] != "preflight_failed" {
		t.Errorf("outcome = %v", s["outcome"])
	}
}

func TestCheckJSONGivesTheProblemsInTheSameShape(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":       "version: 1\n",
		".assay/flows/broken.star": "def verify(ctx):\n    pass\n",
	})

	r := assay(t, root, "check", "--json")

	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\nstderr: %s", r.code, r.stderr)
	}
	problems := decode(t, r)["problems"].([]any)
	if len(problems) == 0 {
		t.Fatal("no problems")
	}
	p := problems[0].(map[string]any)
	for _, key := range []string{"code", "severity", "file", "line", "message"} {
		if p[key] == nil {
			t.Errorf("problem.%s is missing: %v", key, p)
		}
	}
}

func TestCheckJSONOfACleanProjectHasAnEmptyList(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	r := assay(t, root, "check", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"problems": []`) {
		t.Errorf("exit = %d, stdout: %s", r.code, r.stdout)
	}
}

func TestNoColourWithoutATTYOrWithNoColor(t *testing.T) {
	root := mixedProject(t)
	for name, env := range map[string][]string{"non-TTY": nil, "NO_COLOR": {"NO_COLOR=1", "CLICOLOR_FORCE=1"}} {
		t.Run(name, func(t *testing.T) {
			r := assayEnv(t, root, env, "run")
			if strings.Contains(r.stdout+r.stderr, "\x1b[") {
				t.Errorf("output holds ANSI codes:\n%s\n%s", r.stdout, r.stderr)
			}
		})
	}
}

func TestWhenEveryFlowIsSkippedItSaysZeroFlowsRanAndExitsZero(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml": shellConfig,
		".assay/flows/needs_db.star": `"""Needs a surface local does not bind."""

def verify(ctx, db):
    ctx.step("One")
    db.query("SELECT 1")
`,
	})

	r := assay(t, root, "run")
	if r.code != 0 || !strings.Contains(r.stdout, "0 flows ran") {
		t.Errorf("exit = %d\nstdout: %s", r.code, r.stdout)
	}

	r = assay(t, root, "run", "--json")
	if r.code != 0 || decode(t, r)["flows_ran"] != float64(0) || !strings.Contains(r.stderr, "0 flows ran") {
		t.Errorf("--json: exit = %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestVerboseListsStepsAndCallsAndDebugNeverReachesTheEvidence(t *testing.T) {
	root := mixedProject(t)

	quiet := assay(t, root, "run", "bad")
	if strings.Contains(quiet.stderr, "Say hi") || strings.Contains(quiet.stderr, "shell.run") {
		t.Errorf("the default console shows steps or calls:\n%s", quiet.stderr)
	}

	r := assay(t, root, "run", "-v", "bad")
	for _, want := range []string{"Say hi", "shell.run"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("-v stderr lacks %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "debug:") {
		t.Errorf("-v prints engine diagnostics:\n%s", r.stderr)
	}

	r = assay(t, root, "run", "--debug", "bad")
	if !strings.Contains(r.stderr, "debug:") {
		t.Fatalf("--debug prints no diagnostics:\n%s", r.stderr)
	}
	if strings.Contains(r.stdout, "debug:") {
		t.Errorf("--debug diagnostics reached stdout:\n%s", r.stdout)
	}
	runs, _ := filepath.Glob(filepath.Join(root, ".assay", "runs", "*", "*"))
	for _, f := range runs {
		b, err := os.ReadFile(f)
		if err == nil && strings.Contains(string(b), "debug:") {
			t.Errorf("%s holds a debug diagnostic", f)
		}
	}
}
