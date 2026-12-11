package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

const showConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: {}
`

// showRun runs a flow whose call prints more than the text limit, and
// gives its root, run directory and the seqs of the call_started, its
// call_finished and the expect event.
func showRun(t *testing.T) (root, dir string, started, finished, expect int64) {
	t.Helper()
	return runCallingFlow(t, "head -c 70000 /dev/zero | tr '\\0' x; echo marker-end")
}

// runCallingFlow runs a flow whose one terminal call runs script under sh
// and expects it to exit 0. It gives the root, the run directory and the
// seqs of the call_started, its call_finished and the expect event.
func runCallingFlow(t *testing.T, script string) (root, dir string, started, finished, expect int64) {
	t.Helper()
	root = writeProject(t, map[string]string{
		".assay/config.yaml": showConfig,
		".assay/flows/call.star": `"""Calls."""

def verify(ctx, shell):
    ctx.step("Call")
    res = shell.run(["sh", "-c", ` + strconv.Quote(script) + `])
    expect(res.exit_code, "exit").to_equal(0)
`,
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

// assertShowJSONPrintsTheCall checks that show --json on either half of a
// call prints both its lines of events.jsonl, byte for byte.
func assertShowJSONPrintsTheCall(t *testing.T, root, dir string, started, finished int64) {
	t.Helper()
	lines := eventLines(t, dir)
	want := lines[started-1] + "\n" + lines[finished-1] + "\n"
	for _, seq := range []int64{started, finished} {
		r := assay(t, root, "show", "--json", seqArg(seq))
		if r.code != 0 {
			t.Fatalf("show exited %d: %s", r.code, r.stderr)
		}
		if r.stdout != want {
			t.Errorf("show --json e%d: stdout = %.200q\nwant %.200q", seq, r.stdout, want)
		}
	}
}

func eventLines(t *testing.T, dir string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestShowJSONPrintsTheRawEvents(t *testing.T) {
	root, dir, started, finished, expect := showRun(t)
	assertShowJSONPrintsTheCall(t, root, dir, started, finished)
	if r := assay(t, root, "show", "--json", seqArg(expect)); r.stdout != eventLines(t, dir)[expect-1]+"\n" {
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

func TestShowEscapesControlCharactersInAnInlinedBody(t *testing.T) {
	// The padding pushes stdout past the text limit, into an artifact.
	root, dir, started, finished, _ := runCallingFlow(t,
		`head -c 70000 /dev/zero | tr '\0' x; printf '\033]0;owned\007\033[2Jline1\r\nhéllo ✓\tend\n'`)
	r := assay(t, root, "show", seqArg(finished))
	if r.code != 0 {
		t.Fatalf("show exited %d: %s", r.code, r.stderr)
	}
	for _, bad := range []string{"\x1b", "\x07", "\r"} {
		if strings.Contains(r.stdout, bad) {
			t.Errorf("stdout holds raw %q", bad)
		}
	}
	for _, want := range []string{`\x1b]0;owned\x07\x1b[2Jline1\x0d` + "\n", "héllo ✓\tend\n"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	assertShowJSONPrintsTheCall(t, root, dir, started, finished)
}

func TestShowDoesNotInlineABodyThatIsNotUTF8(t *testing.T) {
	root, dir, started, finished, _ := runCallingFlow(t,
		`head -c 300 /dev/urandom; printf '\377\376'`)
	r := assay(t, root, "show", seqArg(finished))
	if r.code != 0 {
		t.Fatalf("show exited %d: %s", r.code, r.stderr)
	}
	if !utf8.ValidString(r.stdout) {
		t.Errorf("stdout is not valid UTF-8: %q", r.stdout)
	}
	bins, _ := filepath.Glob(filepath.Join(dir, "artifacts", "*.bin"))
	if len(bins) != 1 {
		t.Fatalf("artifacts = %v, want one .bin", bins)
	}
	header := "--- artifacts/" + filepath.Base(bins[0]) + " (302 bytes) ---\n(binary, not shown"
	if !strings.Contains(r.stdout, header) {
		t.Errorf("stdout lacks %q:\n%s", header, r.stdout)
	}
	assertShowJSONPrintsTheCall(t, root, dir, started, finished)
}
