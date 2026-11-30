package assay_test

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// runFlowDir runs the flow src alone and gives its verdict, its evidence and
// the run directory.
func runFlowDir(t *testing.T, src string) (assay.FlowVerdict, []evidence.Event, string) {
	t.Helper()
	res := run(t, project(t, map[string]string{"config.yaml": minimalConfig, "flows/flow.star": src}))
	if len(res.Flows) != 1 {
		t.Fatalf("flows = %+v", res.Flows)
	}
	return res.Flows[0], readEvents(t, res.RunDir), res.RunDir
}

// longestLine gives the length of the longest line in a run's
// events.jsonl.
func longestLine(t *testing.T, runDir string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(runDir, evidence.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	longest := 0
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, len(data)+1)
	for sc.Scan() {
		longest = max(longest, len(sc.Text()))
	}
	return longest
}

// smallLine is more than any event line needs once large values are out
// of it.
const smallLine = 16 << 10

func TestAFailedComparisonOfLargeValuesQuotesThemShort(t *testing.T) {
	v, events, runDir := runFlowDir(t, `"""Compare large text."""

def verify(ctx):
    ctx.step("Compare")
    expect("y" * 100000, "text").to_equal("z" * 100000)
`)
	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%.300s), want fail", v.Verdict, v.Reason)
	}
	e := expects(events)[0]
	want := `$: expected "` + strings.Repeat("z", 199) + `…, got "` + strings.Repeat("y", 199) + `…`
	if e.Message != want || len(e.Paths) != 1 || e.Paths[0] != want {
		t.Errorf("message = %.300q, paths = %.300q, want each value cut to 200 characters", e.Message, e.Paths)
	}
	if !strings.Contains(v.Reason, want) {
		t.Errorf("reason = %.300q, want the short message", v.Reason)
	}
	if _, ok := e.Actual.(evidence.Artifact); !ok {
		t.Errorf("actual = %T, want the whole value as an artifact", e.Actual)
	}
	if n := longestLine(t, runDir); n > smallLine {
		t.Errorf("longest event line = %d bytes, want at most %d", n, smallLine)
	}
}

func TestAFailedComparisonOfLongListsListsAHundredPathsAndCountsTheRest(t *testing.T) {
	v, events, _ := runFlowDir(t, `"""Compare long lists."""

def verify(ctx):
    ctx.step("Compare")
    expect(list(range(100000)), "numbers").to_equal([n + 1 for n in range(100000)])
`)
	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%.300s), want fail", v.Verdict, v.Reason)
	}
	e := expects(events)[0]
	if len(e.Paths) != 100 || e.Paths[99] != "$[99]: expected 100, got 99" || e.PathsOmitted != 99900 {
		t.Errorf("%d paths (last %q), %d omitted; want the first 100 and a count of the other 99900", len(e.Paths), e.Paths[max(len(e.Paths)-1, 0):], e.PathsOmitted)
	}
	if n := len(strings.Join(e.Paths, "\n")) + len(e.Message) + len(v.Reason); n > smallLine {
		t.Errorf("paths, message and reason take %d bytes, want at most %d", n, smallLine)
	}
}

// checkCut checks that s keeps the start of whole and names the artifact
// in runDir that holds all of it.
func checkCut(t *testing.T, runDir, what, s, whole string) {
	t.Helper()
	m := regexp.MustCompile(`^(.*)… \[(\d+) bytes in all, stored whole in (artifacts/[0-9a-f]{64}\.txt)\]$`).FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("%s = %.300q…, want a prefix and the artifact holding the whole text", what, s)
	}
	if len(m[1]) != 4096 || !strings.HasPrefix(whole, m[1]) || m[2] != strconv.Itoa(len(whole)) {
		t.Errorf("%s keeps %d bytes of the start and says %s bytes in all, want 4096 bytes and %d", what, len(m[1]), m[2], len(whole))
	}
	got, err := os.ReadFile(filepath.Join(runDir, m[3]))
	if err != nil || string(got) != whole {
		t.Errorf("%s: %s holds %d bytes (%v), want the whole %d", what, m[3], len(got), err, len(whole))
	}
}

func TestLargeTextInAMessageIsCutAndStoredWhole(t *testing.T) {
	v, events, runDir := runFlowDir(t, `"""Log and fail with large text."""

def verify(ctx):
    ctx.step("Log")
    ctx.log("x" * 100000)
    fail("y" * 100000)
`)
	if v.Verdict != assay.VerdictError {
		t.Fatalf("verdict = %q, want error", v.Verdict)
	}
	for _, e := range events {
		switch p := e.Payload.(type) {
		case *evidence.LogData:
			checkCut(t, runDir, "log message", p.Message, strings.Repeat("x", 100000))
		case *evidence.FlowFinishedData:
			if !strings.Contains(p.Reason, strings.Repeat("y", 4000)) {
				t.Errorf("reason = %.300q, want the start of the failure", p.Reason)
			}
		}
	}
	if n := longestLine(t, runDir); n > smallLine {
		t.Errorf("longest event line = %d bytes, want at most %d", n, smallLine)
	}
}
