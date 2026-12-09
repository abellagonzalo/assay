package assay_test

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

var update = flag.Bool("update", false, "rewrite the golden report.md files under testdata/report/")

// copyDir copies the files of the run directory src into a new temporary
// directory and returns it.
func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// renderFixture renders the fixture run directory testdata/report/<name>
// in a copy and gives the report it wrote.
func renderFixture(t *testing.T, name string) string {
	t.Helper()
	dir := copyDir(t, filepath.Join("testdata", "report", name))
	os.Remove(filepath.Join(dir, assay.ReportFile))
	if err := assay.Render(dir, assay.FormatMarkdown); err != nil {
		t.Fatalf("Render: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, assay.ReportFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestMarkdownReportMatchesItsGoldenFile(t *testing.T) {
	for _, name := range []string{"completed", "preflight_failed"} {
		t.Run(name, func(t *testing.T) {
			got := renderFixture(t, name)
			golden := filepath.Join("testdata", "report", name, "report.golden.md")
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run the test with -update to write it)", err)
			}
			if got != string(want) {
				t.Errorf("report differs from %s (run with -update and review the diff):\n%s", golden, got)
			}
		})
	}
}

func TestReportLeadsWithTheWarningsThenTheTableThenTheFindings(t *testing.T) {
	got := renderFixture(t, "completed")
	last := -1
	for _, h := range []string{"# QA report: run 20261204-164137-krfr", "> [!WARNING]", "| Flow | Goal | Verdict |", "## Findings", "## <a id=\"flow-", "<sub>Payloads are trimmed"} {
		i := strings.Index(got, h)
		if i <= last {
			t.Fatalf("want %q after the sections before it, got it at %d:\n%s", h, i, got)
		}
		last = i
	}
	findings := got[strings.Index(got, "## Findings"):strings.Index(got, "## <a id=\"flow-")]
	if !strings.Contains(findings, "ord-20261204-164137-krfr-94468f-1") {
		t.Errorf("findings section does not list the leftover:\n%s", findings)
	}
}

// TestEveryFlowIsInTheTableOnceLinkedToItsSection checks each flow
// run_started names has one table row, linking to a section that exists.
func TestEveryFlowIsInTheTableOnceLinkedToItsSection(t *testing.T) {
	for _, name := range []string{"completed", "preflight_failed"} {
		got := renderFixture(t, name)
		run, err := evidence.ReadRun(filepath.Join("testdata", "report", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range run.Events[0].Payload.(*evidence.RunStartedData).Flows {
			row := regexp.MustCompile(`(?m)^\| \[` + regexp.QuoteMeta(id) + `\]\(#flow-` + regexp.QuoteMeta(id) + `\) \|`)
			if n := len(row.FindAllString(got, -1)); n != 1 {
				t.Errorf("%s: flow %s has %d table rows, want 1", name, id, n)
			}
			if !strings.Contains(got, `<a id="flow-`+id+`"></a>`) {
				t.Errorf("%s: flow %s has no section to link to", name, id)
			}
		}
	}
}

// TestEveryCallAndExpectationCarriesItsAnchor checks every call_started
// and expect event of the fixture has an anchor and is cited.
func TestEveryCallAndExpectationCarriesItsAnchor(t *testing.T) {
	got := renderFixture(t, "completed")
	run, err := evidence.ReadRun(filepath.Join("testdata", "report", "completed"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range run.Events {
		if e.Type != evidence.CallStarted && e.Type != evidence.Expect {
			continue
		}
		n++
		anchor := fmt.Sprintf(`<a id="e%d"></a>`, e.Seq)
		if strings.Count(got, anchor) != 1 {
			t.Errorf("%s e%d: want exactly one %s in the report", e.Type, e.Seq, anchor)
		}
		line := regexp.MustCompile(regexp.QuoteMeta(anchor) + `[^\n]*\be` + fmt.Sprint(e.Seq) + `\b`)
		if !line.MatchString(got) {
			t.Errorf("%s e%d: its line does not cite e%d", e.Type, e.Seq, e.Seq)
		}
	}
	if n != 7 {
		t.Fatalf("fixture has %d calls and expectations, want 7", n)
	}
}

func TestPreflightFailureReportListsTheProblemsAndSkipsEveryFlow(t *testing.T) {
	got := renderFixture(t, "preflight_failed")
	for _, want := range []string{"no_environment", "missing_docstring", "short_secret", "> - ⛔ pre-flight failed", "| [x](#flow-x) | — | ⏭️ skipped |"} {
		if !strings.Contains(got, want) {
			t.Errorf("report does not mention %q:\n%s", want, got)
		}
	}
}

func TestEveryRunWritesAReportThatRerenderingReproduces(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"completed": {
			"config.yaml": minimalConfig,
			"flows/ok.star": `"""Passes."""

def verify(ctx):
    ctx.step("Sum")
    expect(1 + 1, "sum").to_equal(2)
`,
			"flows/bad.star": `"""Fails."""

def verify(ctx):
    ctx.step("List")
    expect(["a"], "list").to_contain("b")
`,
		},
		"preflight failed": {
			"config.yaml":      minimalConfig,
			"flows/nodoc.star": "def verify(ctx):\n    pass\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := run(t, project(t, files))
			path := filepath.Join(res.RunDir, assay.ReportFile)
			first, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("the run wrote no report: %v", err)
			}
			if !strings.Contains(string(first), res.RunID) {
				t.Errorf("report does not name run %s:\n%s", res.RunID, first)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := assay.Render(res.RunDir, assay.FormatMarkdown); err != nil {
				t.Fatalf("Render: %v", err)
			}
			again, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(again) != string(first) {
				t.Errorf("re-rendered report differs:\n--- written by the run\n%s\n--- re-rendered\n%s", first, again)
			}
		})
	}
}

func TestRenderRefusesAnUnknownFormat(t *testing.T) {
	dir := copyDir(t, filepath.Join("testdata", "report", "completed"))
	if err := assay.Render(dir, "html"); !errors.Is(err, assay.ErrUsage) {
		t.Errorf("Render(html) = %v, want a usage error", err)
	}
}

// actualResult runs a project whose flow greet fails and gives the
// Actual result section of its report.md.
func actualResult(t *testing.T, flowSrc string) string {
	t.Helper()
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/greet.star": flowSrc})
	res := runWith(t, root, assay.RunOptions{})
	b, err := os.ReadFile(filepath.Join(res.RunDir, assay.ReportFile))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "**Actual result**")
	if !ok {
		t.Fatalf("report.md has no Actual result:\n%s", b)
	}
	section, _, _ = strings.Cut(section, "\n**")
	return section
}

func TestActualResultNestsTheCallThatProducedTheValue(t *testing.T) {
	got := actualResult(t, `"""Greets."""

def verify(ctx, shell):
    ctx.step("Say hi")
    res = shell.run(["echo", "hi"])
    shell.run(["echo", "unrelated"])
    expect(res.stdout, "greeting").to_equal("bye\n")
`)
	if !strings.Contains(got, "`shell.run` run [echo hi]") || strings.Contains(got, "unrelated") {
		t.Errorf("Actual result = %s\nwant the echo hi call nested, not echo unrelated", got)
	}
}

func TestActualResultNestsNoCallForALiteral(t *testing.T) {
	got := actualResult(t, `"""Greets."""

def setup(ctx, shell):
    return shell.run(["echo", "hi"])

def verify(ctx, shell, data):
    ctx.step("Judge")
    expect("hello", "greeting").to_equal("bye")
`)
	if strings.Contains(got, "`shell.run`") {
		t.Errorf("Actual result = %s\nwant no call nested", got)
	}
}
