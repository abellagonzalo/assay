package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const showConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: {}
`

const callingFlow = `"""Calls."""

def verify(ctx, shell):
    ctx.step("Big output")
    res = shell.run(["sh", "-c", "head -c 70000 /dev/zero | tr '\\0' x; echo marker-end"])
    expect(res.exit_code, "exit").to_equal(0)
`

// showRun runs the calling flow and gives its root, run directory and the
// seqs of the first call_started, its call_finished and the expect event.
func showRun(t *testing.T) (root, dir string, started, finished, expect int64) {
	t.Helper()
	root = writeProject(t, map[string]string{
		".assay/config.yaml":     showConfig,
		".assay/flows/call.star": callingFlow,
	})
	if r := assay(t, root, "run"); r.code != 0 {
		t.Fatalf("run exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	runs, _ := os.ReadDir(filepath.Join(root, ".assay", "runs"))
	dir = filepath.Join(root, ".assay", "runs", runs[0].Name())
	f, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(f)), "\n") {
		var e struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case "call_started":
			started = e.Seq
		case "call_finished":
			finished = e.Seq
		case "expect":
			expect = e.Seq
		}
	}
	if started == 0 || finished == 0 || expect == 0 {
		t.Fatalf("missing events: %d %d %d", started, finished, expect)
	}
	return
}

func seqArg(n int64) string { return "e" + strconv.FormatInt(n, 10) }

func TestShowACallPrintsBothHalvesWithTheArtifactBodyInlined(t *testing.T) {
	root, _, started, finished, _ := showRun(t)
	for _, seq := range []int64{started, finished} {
		r := assay(t, root, "show", seqArg(seq))
		if r.code != 0 {
			t.Fatalf("show exited %d: %s", r.code, r.stderr)
		}
		for _, want := range []string{"call_started", "call_finished", strings.Repeat("x", 70000) + "marker-end"} {
			if !strings.Contains(r.stdout, want) {
				t.Errorf("show e%d lacks %.40q", seq, want)
			}
		}
	}
}

func TestShowANonCallEventPrintsThatEvent(t *testing.T) {
	root, _, _, _, expect := showRun(t)
	r := assay(t, root, "show", seqArg(expect))
	if r.code != 0 {
		t.Fatalf("show exited %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "expect") || !strings.Contains(r.stdout, "exit") || strings.Contains(r.stdout, "call_started") {
		t.Errorf("stdout = %s", r.stdout)
	}
}

func TestShowJSONPrintsTheRawEvents(t *testing.T) {
	root, dir, started, finished, expect := showRun(t)
	raw, _ := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")

	r := assay(t, root, "show", "--json", seqArg(started))
	if r.code != 0 {
		t.Fatalf("show exited %d: %s", r.code, r.stderr)
	}
	want := lines[started-1] + "\n" + lines[finished-1] + "\n"
	if r.stdout != want {
		t.Errorf("stdout = %.200s\nwant      %.200s", r.stdout, want)
	}
	r = assay(t, root, "show", "--json", seqArg(expect))
	if r.stdout != lines[expect-1]+"\n" {
		t.Errorf("single event: stdout = %s", r.stdout)
	}
}

func TestShowTakesARunIDOrPathAndDefaultsToTheNewest(t *testing.T) {
	root, dir, _, _, expect := showRun(t)
	if r := assay(t, root, "run"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	for _, ref := range []string{filepath.Base(dir), dir} {
		r := assay(t, root, "show", "--run", ref, seqArg(expect))
		if r.code != 0 || !strings.Contains(r.stdout, "expect") {
			t.Errorf("--run %s: exit %d: %s%s", ref, r.code, r.stdout, r.stderr)
		}
	}
}

func TestShowUnknownSeqOrRunIsAUsageError(t *testing.T) {
	root, _, _, _, _ := showRun(t)
	for _, args := range [][]string{
		{"show", "e99999"},
		{"show", "banana"},
		{"show"},
		{"show", "e1", "--run", "nope"},
	} {
		r := assay(t, root, args...)
		if r.code != 64 || r.stderr == "" {
			t.Errorf("%v: exit %d, stderr %q, want 64 and a message", args, r.code, r.stderr)
		}
	}
}
