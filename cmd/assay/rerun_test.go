package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rerunConfig = `version: 1
environments:
  local: {}
  other: {}
`

func rerunProject(t *testing.T) string {
	return writeProject(t, map[string]string{
		".assay/config.yaml":     rerunConfig,
		".assay/flows/ok.star":   passing,
		".assay/flows/bad.star":  failing,
		".assay/flows/boom.star": "\"\"\"Errors.\"\"\"\n\ndef verify(ctx):\n    ctx.step(\"One\")\n    fail(\"the environment is down\")\n",
	})
}

// treeBytes reads every file under dir, keyed by its relative path.
func treeBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRerunFailedRunsOnlyTheFailedAndErroredFlowsAsANewLinkedRun(t *testing.T) {
	root := rerunProject(t)
	first := decode(t, assay(t, root, "run", "--env", "other", "--json"))
	firstDir := first["run_dir"].(string)
	before := treeBytes(t, firstDir)

	r := assay(t, root, "run", "--rerun-failed", "--json")

	if r.code != 2 {
		t.Fatalf("exit = %d, want 2 (the error is still there)\nstderr: %s", r.code, r.stderr)
	}
	s := decode(t, r)
	if s["run_id"] == first["run_id"] {
		t.Errorf("the rerun kept the earlier run's identity")
	}
	var ids []string
	for _, f := range s["flows"].([]any) {
		ids = append(ids, f.(map[string]any)["id"].(string))
	}
	if strings.Join(ids, ",") != "bad,boom" {
		t.Errorf("flows rerun = %v, want bad and boom", ids)
	}
	if s["env"] != "other" {
		t.Errorf("env = %v, want the earlier run's environment", s["env"])
	}
	if s["rerun_of"] != first["run_id"] {
		t.Errorf("summary rerun_of = %v, want %v", s["rerun_of"], first["run_id"])
	}
	events, err := os.ReadFile(filepath.Join(s["run_dir"].(string), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		RerunOf string `json:"rerun_of"`
	}
	line, _, _ := strings.Cut(string(events), "\n")
	if err := json.Unmarshal([]byte(line), &started); err != nil || started.RerunOf != first["run_id"] {
		t.Errorf("run_started.rerun_of = %q (%v), want %v\n%s", started.RerunOf, err, first["run_id"], line)
	}
	after := treeBytes(t, firstDir)
	if len(after) != len(before) {
		t.Errorf("the earlier run's files changed: %d before, %d after", len(before), len(after))
	}
	for name, content := range before {
		if after[name] != content {
			t.Errorf("the earlier run's %s changed", name)
		}
	}
}

func TestRerunFailedTakesTheRunToRerunAndLetsEnvOverride(t *testing.T) {
	root := rerunProject(t)
	older := decode(t, assay(t, root, "run", "--env", "other", "--json"))
	assay(t, root, "run", "--env", "local", "ok") // a newer, all-pass run

	r := assay(t, root, "run", "--env", "local", "--json", "--rerun-failed", older["run_id"].(string))

	s := decode(t, r)
	if s["rerun_of"] != older["run_id"] || s["env"] != "local" {
		t.Errorf("rerun_of = %v, env = %v", s["rerun_of"], s["env"])
	}
	if n := len(s["flows"].([]any)); n != 2 {
		t.Errorf("%d flows rerun, want 2", n)
	}
}

func TestRerunFailedWithASelectorOrTagIsAUsageError(t *testing.T) {
	root := rerunProject(t)
	assay(t, root, "run", "--env", "local")

	for _, args := range [][]string{
		{"run", "--rerun-failed", "bad"},
		{"run", "--rerun-failed", "--tag", "smoke"},
		{"run", "--rerun-failed", "a", "b"},
	} {
		if r := assay(t, root, args...); r.code != 64 {
			t.Errorf("%v: exit = %d, want 64\nstderr: %s", args, r.code, r.stderr)
		}
	}
}

func TestRerunFailedWithNothingToRerunIsAUsageError(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	assay(t, root, "run")

	if r := assay(t, root, "run", "--rerun-failed"); r.code != 64 {
		t.Errorf("exit = %d, want 64\nstderr: %s", r.code, r.stderr)
	}
}
