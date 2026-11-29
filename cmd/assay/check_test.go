package main_test

import (
	"strings"
	"testing"
)

func TestCheckExitsZeroOnACleanProject(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	r := assay(t, root, "check")
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestCheckExitsOneAndListsEveryProblem(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":    "version: 1\n",
		".assay/flows/ok.star":  passing,
		".assay/flows/a.star":   "def verify(ctx):\n    pass\n",
		".assay/flows/b.star":   "\"\"\"Uses Python.\"\"\"\n\ndef verify(ctx):\n    assert True\n",
		".assay/flows/c/d.star": "\"\"\"No verify.\"\"\"\n",
	})
	r := assay(t, root, "check")
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	for _, want := range []string{
		".assay/flows/a.star:1:1: error missing_docstring:",
		".assay/flows/b.star:4:5: error python_assert:",
		"hint: use expect(",
		".assay/flows/c/d.star:1:1: error missing_verify:",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout does not contain %q:\n%s", want, r.stdout)
		}
	}
}

func TestCheckTakesSelectors(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":    "version: 1\n",
		".assay/flows/ok.star":  passing,
		".assay/flows/bad.star": "def verify(ctx):\n    pass\n",
	})
	if r := assay(t, root, "check", "ok"); r.code != 0 {
		t.Errorf("check ok: exit = %d, want 0\n%s%s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "check", "nope"); r.code != 64 {
		t.Errorf("check nope: exit = %d, want 64\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestCheckEnvChecksTheEnvironment(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\nsurfaces:\n  api: { type: http }\nenvironments:\n  local: {}\n",
		".assay/flows/ok.star": "\"\"\"Calls the API.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"s\")\n    api.get(\"/\")\n",
	})
	if r := assay(t, root, "check", "--env", "missing"); r.code != 1 || !strings.Contains(r.stdout, "unknown_environment") {
		t.Errorf("check --env missing: exit = %d, want 1 with unknown_environment\n%s%s", r.code, r.stdout, r.stderr)
	}
	r := assay(t, root, "check", "--env", "local")
	if r.code != 0 || !strings.Contains(r.stdout, "warning unbound_surface") {
		t.Errorf("check --env local: exit = %d, want 0 with an unbound_surface warning\n%s%s", r.code, r.stdout, r.stderr)
	}
}
