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

func TestCheckHintsAtTheEnvironmentItDidNotCheck(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\nenvironments:\n  local: {}\n  staging: {}\n",
		".assay/flows/ok.star": passing,
	})
	r := assayEnv(t, root, []string{"ASSAY_ENV=staging"}, "check")
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	for _, want := range []string{"hint environment_not_checked:", `"staging"`, "ASSAY_ENV", "--env staging", "0 errors, 0 warnings, 1 hints"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout does not contain %q:\n%s", want, r.stdout)
		}
	}
}

func TestCheckHintsOnlyWhenARunWouldPickAnEnvironment(t *testing.T) {
	const envs = "environments:\n  local: {}\n  staging: {}\n"
	const invalid = "def verify(ctx):\n    pass\n"
	cases := map[string]struct {
		config, flow string
		env, args    []string
		code         int
		want, avoid  []string
	}{
		"defaults.environment": {
			config: "version: 1\ndefaults: { environment: local }\n" + envs, flow: passing,
			want: []string{".assay/config.yaml: hint environment_not_checked: defaults.environment", `"local"`, "--env local", "1 hints"},
		},
		"ASSAY_ENV over defaults.environment": {
			config: "version: 1\ndefaults: { environment: local }\n" + envs, flow: passing,
			env:   []string{"ASSAY_ENV=staging"},
			want:  []string{"hint environment_not_checked: ASSAY_ENV", `"staging"`, "1 hints"},
			avoid: []string{`"local"`, "defaults.environment names"},
		},
		"an environment the config lacks": {
			config: "version: 1\n" + envs, flow: passing,
			env:  []string{"ASSAY_ENV=prod"},
			want: []string{"hint environment_not_checked:", `"prod"`},
		},
		"explicit --env": {
			config: "version: 1\ndefaults: { environment: local }\n" + envs, flow: passing,
			env: []string{"ASSAY_ENV=staging"}, args: []string{"--env", "local"},
			want: []string{"no problems"}, avoid: []string{"environment_not_checked"},
		},
		"neither set": {
			config: "version: 1\n" + envs, flow: passing,
			want: []string{"no problems\n"}, avoid: []string{"environment_not_checked"},
		},
		"a blocking error": {
			config: "version: 1\n" + envs, flow: invalid, code: 1,
			env:  []string{"ASSAY_ENV=staging"},
			want: []string{"error missing_docstring", "hint environment_not_checked", "1 errors, 0 warnings, 1 hints"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeProject(t, map[string]string{".assay/config.yaml": tc.config, ".assay/flows/f.star": tc.flow})
			r := assayEnv(t, root, tc.env, append([]string{"check"}, tc.args...)...)
			if r.code != tc.code {
				t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", r.code, tc.code, r.stdout, r.stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("stdout does not contain %q:\n%s", want, r.stdout)
				}
			}
			for _, avoid := range tc.avoid {
				if strings.Contains(r.stdout, avoid) {
					t.Errorf("stdout contains %q:\n%s", avoid, r.stdout)
				}
			}
		})
	}
}

func TestCheckExitsZeroWhenLintsAreTheOnlyProblems(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":     "version: 1\n",
		".assay/flows/lint.star": "\"\"\"Names a host.\"\"\"\n\ndef verify(ctx):\n    ctx.step(\"s\")\n    x = \"https://example.com\"\n",
	})
	r := assay(t, root, "check")
	if r.code != 0 || !strings.Contains(r.stdout, "url_literal") {
		t.Fatalf("exit = %d, want 0 with a url_literal warning\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}
