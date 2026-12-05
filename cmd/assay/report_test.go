package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// twoRuns makes a project, runs it twice and gives its root and the run
// directories, oldest first.
func twoRuns(t *testing.T) (root string, runs []string) {
	t.Helper()
	root = writeProject(t, map[string]string{
		".assay/config.yaml":     "version: 1\n",
		".assay/flows/pass.star": passing,
	})
	for range 2 {
		if r := assay(t, root, "run"); r.code != 0 {
			t.Fatalf("run exited %d: %s", r.code, r.stderr)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, ".assay", "runs"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("runs = %v (%v), want 2", entries, err)
	}
	for _, e := range entries {
		runs = append(runs, filepath.Join(root, ".assay", "runs", e.Name()))
	}
	return root, runs
}

func readReport(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "report.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReportRerendersTheNewestRunByDefault(t *testing.T) {
	root, runs := twoRuns(t)
	for _, dir := range runs {
		os.Remove(filepath.Join(dir, "report.md"))
	}
	r := assay(t, filepath.Join(root, ".assay"), "report")
	if r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, filepath.Base(runs[1])) {
		t.Errorf("stdout = %q, want it to name the report it wrote", r.stdout)
	}
	if _, err := os.Stat(filepath.Join(runs[0], "report.md")); err == nil {
		t.Errorf("the older run got a report too")
	}
	if got := readReport(t, runs[1]); !strings.Contains(got, filepath.Base(runs[1])) {
		t.Errorf("report does not name its run:\n%s", got)
	}
}

func TestReportTakesARunID(t *testing.T) {
	root, runs := twoRuns(t)
	want := readReport(t, runs[0])
	os.Remove(filepath.Join(runs[0], "report.md"))
	if r := assay(t, root, "report", filepath.Base(runs[0])); r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	if got := readReport(t, runs[0]); got != want {
		t.Errorf("re-rendered report differs:\n%s\nwant:\n%s", got, want)
	}
}

func TestReportOnACopiedRunDirectoryReproducesTheReport(t *testing.T) {
	_, runs := twoRuns(t)
	want := readReport(t, runs[1])
	elsewhere := t.TempDir()
	copied := filepath.Join(elsewhere, "copy")
	if err := os.CopyFS(copied, os.DirFS(runs[1])); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(copied, "report.md"))
	// No .assay/ directory is anywhere above the copy's parent.
	if r := assay(t, elsewhere, "report", "copy"); r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	if got := readReport(t, copied); got != want {
		t.Errorf("report of the copy differs:\n%s\nwant:\n%s", got, want)
	}
}

func TestReportOnAnUnknownRunIsAUsageError(t *testing.T) {
	root, _ := twoRuns(t)
	for _, ref := range []string{"20200101-000000-abcd", "no/such/dir"} {
		r := assay(t, root, "report", ref)
		if r.code != 64 {
			t.Errorf("report %s exited %d, want 64: %s", ref, r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, ref) {
			t.Errorf("report %s: stderr = %q, want it to name the run", ref, r.stderr)
		}
	}
	empty := writeProject(t, map[string]string{".assay/config.yaml": "version: 1\n"})
	if r := assay(t, empty, "report"); r.code != 64 {
		t.Errorf("report without runs exited %d, want 64: %s", r.code, r.stderr)
	}
}

func TestReportFormatJUnitRerendersJUnitAlone(t *testing.T) {
	root, runs := twoRuns(t)
	path := filepath.Join(runs[1], "junit.xml")
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no junit.xml: %v", err)
	}
	os.Remove(path)
	os.Remove(filepath.Join(runs[1], "report.md"))
	r := assay(t, root, "report", "--format", "junit")
	if r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	// The temporary directory may print through a symlink.
	if want := filepath.Join(filepath.Base(runs[1]), "junit.xml"); !strings.HasSuffix(strings.TrimSpace(r.stdout), want) {
		t.Errorf("stdout = %q, want the path it wrote, ending in %s", r.stdout, want)
	}
	if got, _ := os.ReadFile(path); string(got) != string(want) {
		t.Errorf("re-rendered junit.xml differs:\n%s\nwant:\n%s", got, want)
	}
	if _, err := os.Stat(filepath.Join(runs[1], "report.md")); err == nil {
		t.Errorf("--format junit rendered report.md too")
	}
}

func TestReportOnAnUnknownFormatIsAUsageError(t *testing.T) {
	root, _ := twoRuns(t)
	r := assay(t, root, "report", "--format", "html")
	if r.code != 64 {
		t.Errorf("report --format html exited %d, want 64: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "html") {
		t.Errorf("stderr = %q, want it to name the format", r.stderr)
	}
}
