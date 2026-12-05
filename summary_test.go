package assay_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// summaryOf runs the project and gives its summary as decoded JSON.
func summaryOf(t *testing.T, root string) map[string]any {
	t.Helper()
	res := runWith(t, root, assay.RunOptions{})
	s, err := assay.Summarize(res)
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func flowOf(t *testing.T, s map[string]any, id string) map[string]any {
	t.Helper()
	for _, f := range s["flows"].([]any) {
		if f := f.(map[string]any); f["id"] == id {
			return f
		}
	}
	t.Fatalf("no flow %q in %v", id, s["flows"])
	return nil
}

func TestSummaryOfAFailedFlowHoldsEverythingNeededToFixIt(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/greet.star": `"""Greets."""

def verify(ctx, shell):
    ctx.step("Say hi")
    res = shell.run(["echo", "hi"])
    expect(res.stdout, "greeting").to_equal("bye\n")
`,
	})

	s := summaryOf(t, root)

	if s["outcome"] != "completed" || s["run_id"] == "" || s["run_dir"] == "" || s["env"] != "local" {
		t.Errorf("summary header = %v", s)
	}
	f := flowOf(t, s, "greet")
	if f["verdict"] != "fail" || f["reason"] == "" {
		t.Fatalf("flow = %v", f)
	}
	fail := f["failure"].(map[string]any)
	for key, want := range map[string]any{
		"label": "greeting", "matcher": "to_equal", "expected": "bye\n", "actual": "hi\n",
		"file": ".assay/flows/greet.star", "line": float64(6),
	} {
		if !reflect.DeepEqual(fail[key], want) {
			t.Errorf("failure.%s = %#v, want %#v", key, fail[key], want)
		}
	}
	if paths, _ := fail["paths"].([]any); len(paths) == 0 {
		t.Errorf("failure.paths = %v, want the divergent paths", fail["paths"])
	}
	if stack, _ := fail["stack"].([]any); len(stack) != 1 || !strings.Contains(stack[0].(string), "in verify") {
		t.Errorf("failure.stack = %v", fail["stack"])
	}
	call := fail["call"].(map[string]any)
	if call["surface"] != "shell" || call["primitive"] != "run" {
		t.Errorf("failure.call = %v, want the shell.run that produced the value", call)
	}
	if res, _ := call["result"].(map[string]any); res["stdout"] != "hi\n" {
		t.Errorf("failure.call.result = %v, want the exchange inline", call["result"])
	}
}

func TestSummaryOfPassErrorAndSkippedFlows(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  db: { type: sql }
environments:
  local:
    shell: {}
`,
		"flows/ok.star": `"""Passes."""

def verify(ctx):
    ctx.step("One")
    expect(1, "one").to_equal(1)
`,
		"flows/broken.star": `"""Errors."""

def verify(ctx):
    ctx.step("One")
    fail("the environment is down")
`,
		"flows/needs_db.star": `"""Needs a surface the environment lacks."""

def verify(ctx, db):
    ctx.step("One")
    db.query("SELECT 1")
`,
	})
	s := summaryOf(t, root)

	if f := flowOf(t, s, "ok"); f["verdict"] != "pass" || f["failure"] != nil {
		t.Errorf("ok = %v", f)
	}
	if f := flowOf(t, s, "broken"); f["verdict"] != "error" || f["kind"] != "environment" || f["reason"] == "" {
		t.Errorf("broken = %v", f)
	}
	if f := flowOf(t, s, "needs_db"); f["verdict"] != "skipped" || f["reason"] == "" {
		t.Errorf("needs_db = %v", f)
	}
	if s["flows_ran"] != float64(2) {
		t.Errorf("flows_ran = %v, want 2 (pass and error ran; skipped did not)", s["flows_ran"])
	}
}
