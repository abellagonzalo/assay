package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func catalogProject(t *testing.T) string {
	return writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\nsurfaces:\n  shell: { type: terminal, description: \"A shell.\" }\nenvironments:\n  local:\n    shell: {}\n",
		".assay/flows/ok.star": passing,
	})
}

func TestCatalogWritesTheCatalogFile(t *testing.T) {
	root := catalogProject(t)

	r := assay(t, root, "catalog")

	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	data, err := os.ReadFile(filepath.Join(root, ".assay", "CATALOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "| `shell` | `terminal` | A shell. |") {
		t.Errorf("CATALOG.md does not list the surface:\n%s", data)
	}
}

func TestCatalogCheckExitsOneWhenMissingAndWritesNothing(t *testing.T) {
	root := catalogProject(t)

	r := assay(t, root, "catalog", "--check")

	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, ".assay", "CATALOG.md")); err == nil {
		t.Error("catalog --check wrote the file")
	}
}

func TestCatalogCheckExitsZeroWhenFreshAndOneAfterAHelperIsAdded(t *testing.T) {
	root := catalogProject(t)
	if r := assay(t, root, "catalog"); r.code != 0 {
		t.Fatalf("catalog: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "catalog", "--check"); r.code != 0 {
		t.Fatalf("fresh: exit = %d, want 0\n%s%s", r.code, r.stdout, r.stderr)
	}
	path := filepath.Join(root, ".assay", "CATALOG.md")
	before, _ := os.ReadFile(path)
	helper := filepath.Join(root, ".assay", "helpers", "h.star")
	if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("def h(ctx):\n    \"\"\"H.\"\"\"\n    return 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := assay(t, root, "catalog", "--check")

	if r.code != 1 {
		t.Fatalf("stale: exit = %d, want 1\n%s%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "assay catalog") {
		t.Errorf("stderr does not say how to refresh it:\n%s", r.stderr)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("catalog --check changed the file")
	}
}

func TestCatalogRejectsArguments(t *testing.T) {
	if r := assay(t, catalogProject(t), "catalog", "extra"); r.code != 64 {
		t.Errorf("exit = %d, want 64", r.code)
	}
}
