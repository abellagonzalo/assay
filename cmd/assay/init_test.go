package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitThenCheckPassesAndCatalogIsFresh(t *testing.T) {
	root := t.TempDir()

	if r := assay(t, root, "init"); r.code != 0 {
		t.Fatalf("init: exit = %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}

	if r := assay(t, root, "check"); r.code != 0 {
		t.Errorf("check: exit = %d, want 0\n%s%s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "catalog", "--check"); r.code != 0 {
		t.Errorf("catalog --check: exit = %d, want 0\n%s%s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "run"); r.code != 0 {
		t.Errorf("run: exit = %d, want 0 (the starter flow passes)\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestInitWritesTheScaffold(t *testing.T) {
	root := t.TempDir()
	assay(t, root, "init")

	gi, err := os.ReadFile(filepath.Join(root, ".assay", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"config.local.yaml", "runs/"} {
		if !strings.Contains(string(gi), want) {
			t.Errorf(".gitignore lacks %q:\n%s", want, gi)
		}
	}
	for _, d := range []string{"helpers", "resources", "flows"} {
		if info, err := os.Stat(filepath.Join(root, ".assay", d)); err != nil || !info.IsDir() {
			t.Errorf("%s is not a directory (%v)", d, err)
		}
	}
	cfg, err := os.ReadFile(filepath.Join(root, ".assay", "config.yaml"))
	if err != nil || !strings.Contains(string(cfg), "#") {
		t.Errorf("config.yaml is missing or not commented (%v)", err)
	}
}

func TestInitRefusesWhenAssayExistsAndChangesNothing(t *testing.T) {
	root := writeProject(t, map[string]string{".assay/config.yaml": "version: 1\n"})

	r := assay(t, root, "init")

	if r.code == 0 {
		t.Fatalf("exit = 0, want non-zero\n%s%s", r.stdout, r.stderr)
	}
	entries, _ := os.ReadDir(filepath.Join(root, ".assay"))
	if len(entries) != 1 {
		t.Errorf("init changed an existing .assay/: %v", entries)
	}
	if data, _ := os.ReadFile(filepath.Join(root, ".assay", "config.yaml")); string(data) != "version: 1\n" {
		t.Errorf("config.yaml changed: %q", data)
	}
}

func TestInitInASubdirectoryOfAProjectCreatesANestedOne(t *testing.T) {
	root := writeProject(t, map[string]string{".assay/config.yaml": "version: 1\n"})
	sub := filepath.Join(root, "svc")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	if r := assay(t, sub, "init"); r.code != 0 {
		t.Fatalf("exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(sub, ".assay", "config.yaml")); err != nil {
		t.Error(err)
	}
}

func TestVersionPrintsTheEngineVersion(t *testing.T) {
	r := assay(t, t.TempDir(), "version")

	if r.code != 0 {
		t.Fatalf("exit = %d\n%s", r.code, r.stderr)
	}
	if v := strings.TrimSpace(strings.TrimPrefix(r.stdout, "assay ")); !strings.HasPrefix(r.stdout, "assay ") || v == "" || strings.Contains(v, " ") {
		t.Errorf("stdout = %q, want \"assay <version>\"", r.stdout)
	}
}

func TestUnknownVerbExits64(t *testing.T) {
	if r := assay(t, t.TempDir(), "frobnicate"); r.code != 64 {
		t.Errorf("exit = %d, want 64", r.code)
	}
}

func TestDashCWorksForEveryVerb(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	if r := assay(t, elsewhere, "-C", root, "init"); r.code != 0 {
		t.Fatalf("init -C: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, ".assay")); err != nil {
		t.Fatalf("init -C did not write under the directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, ".assay")); err == nil {
		t.Fatal("init -C wrote under the working directory")
	}

	cases := []struct {
		name string
		args []string
		want int
	}{
		{"check", []string{"check"}, 0},
		{"catalog", []string{"catalog"}, 0},
		{"catalog --check", []string{"catalog", "--check"}, 0},
		{"run", []string{"run"}, 0},
		{"report", []string{"report"}, 0},
		{"show", []string{"show", "e1"}, 0},
		{"reference", []string{"reference", "contract"}, 0},
		{"version", []string{"version"}, 0},
	}
	for _, c := range cases {
		for _, form := range [][]string{{"-C", root}, {"-C=" + root}} {
			args := append(append([]string{}, form...), c.args...)
			if r := assay(t, elsewhere, args...); r.code != c.want {
				t.Errorf("%s with %v: exit = %d, want %d\n%s%s", c.name, form, r.code, c.want, r.stdout, r.stderr)
			}
		}
	}
}

func TestDashCAfterTheVerbWorksToo(t *testing.T) {
	root := writeProject(t, map[string]string{".assay/config.yaml": "version: 1\n", ".assay/flows/ok.star": passing})

	if r := assay(t, t.TempDir(), "check", "-C", root); r.code != 0 {
		t.Errorf("exit = %d, want 0\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestDashCToAMissingDirectoryIsAUsageError(t *testing.T) {
	if r := assay(t, t.TempDir(), "-C", "/no/such/dir", "check"); r.code != 64 {
		t.Errorf("exit = %d, want 64\n%s", r.code, r.stderr)
	}
	if r := assay(t, t.TempDir(), "check", "-C"); r.code != 64 {
		t.Errorf("-C without a value: exit = %d, want 64", r.code)
	}
}
