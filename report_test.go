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
	for _, h := range []string{"# QA report: run 20261204-164137-krfr", "> [!WARNING]", "| # | Flow | Goal | Verdict |", "## Findings", "## <a id=\"f1\">", "<sub>Exhibits leave out"} {
		i := strings.Index(got, h)
		if i <= last {
			t.Fatalf("want %q after the sections before it, got it at %d:\n%s", h, i, got)
		}
		last = i
	}
	findings := got[strings.Index(got, "## Findings"):strings.Index(got, "## <a id=\"f1\">")]
	if !strings.Contains(findings, "ord-20261204-164137-krfr-94468f-1") {
		t.Errorf("findings section does not list the leftover:\n%s", findings)
	}
}

// TestEveryFlowIsInTheTableOnceLinkedToItsSection checks each flow
// run_started names has one table row, numbered in its order, linking to
// a section that exists.
func TestEveryFlowIsInTheTableOnceLinkedToItsSection(t *testing.T) {
	for _, name := range []string{"completed", "preflight_failed"} {
		got := renderFixture(t, name)
		run, err := evidence.ReadRun(filepath.Join("testdata", "report", name))
		if err != nil {
			t.Fatal(err)
		}
		for i, id := range run.Events[0].Payload.(*evidence.RunStartedData).Flows {
			n := i + 1
			row := regexp.MustCompile(fmt.Sprintf(`(?m)^\| \[F%d\]\(#f%d\) \| %s \|`, n, n, regexp.QuoteMeta(id)))
			if rows := len(row.FindAllString(got, -1)); rows != 1 {
				t.Errorf("%s: flow %s has %d table rows as F%d, want 1", name, id, rows, n)
			}
			if !strings.Contains(got, fmt.Sprintf(`<a id="f%d"></a>F%d: %s`, n, n, id)) {
				t.Errorf("%s: flow %s has no section F%d to link to", name, id, n)
			}
		}
	}
}

// TestEveryCallIsAnExhibitNamingItsEvent checks every call_started of
// the fixture outside a poll has one exhibit, whose metadata names its
// event, and that no expectation is repeated in the evidence.
func TestEveryCallIsAnExhibitNamingItsEvent(t *testing.T) {
	got := renderFixture(t, "completed")
	run, err := evidence.ReadRun(filepath.Join("testdata", "report", "completed"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range run.Events {
		if e.Type != evidence.CallStarted || e.Attempt > 0 {
			continue
		}
		n++
		exhibit := regexp.MustCompile(`(?m)^#### <a id="f\d+-e\d+"></a>.*\n\n🤖 event #` + fmt.Sprint(e.Seq) + ` · `)
		if len(exhibit.FindAllString(got, -1)) != 1 {
			t.Errorf("call e%d: want exactly one exhibit naming event #%d", e.Seq, e.Seq)
		}
	}
	if n != 3 {
		t.Fatalf("fixture has %d calls outside polls, want 3", n)
	}
	if strings.Contains(got, "✅ stdout contains") {
		t.Errorf("an expectation is repeated in the evidence:\n%s", got)
	}
}

func TestPreflightFailureReportListsTheProblemsAndSkipsEveryFlow(t *testing.T) {
	got := renderFixture(t, "preflight_failed")
	for _, want := range []string{"no_environment", "missing_docstring", "short_secret", "> - ⛔ pre-flight failed", "| [F1](#f1) | x | — | ⏭️ skipped |"} {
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

func TestActualResultCitesTheExhibitOfTheCallThatProducedTheValue(t *testing.T) {
	got := actualResult(t, `"""Greets."""

def verify(ctx, shell):
    ctx.step("Say hi")
    res = shell.run(["echo", "hi"])
    shell.run(["echo", "unrelated"])
    expect(res.stdout, "greeting").to_equal("bye\n")
`)
	if !strings.Contains(got, "([E1](#f1-e1))") || strings.Contains(got, "E2") {
		t.Errorf("Actual result = %s\nwant it to cite E1, the echo hi call, not E2, echo unrelated", got)
	}
}

func TestActualResultCitesNoCallForALiteral(t *testing.T) {
	got := actualResult(t, `"""Greets."""

def setup(ctx, shell):
    return shell.run(["echo", "hi"])

def verify(ctx, shell, data):
    ctx.step("Judge")
    expect("hello", "greeting").to_equal("bye")
`)
	if strings.Contains(got, "[E") {
		t.Errorf("Actual result = %s\nwant no exhibit cited", got)
	}
}
