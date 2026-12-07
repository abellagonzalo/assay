package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/internal/teleport/teleporttest"
)

var binary string

func TestMain(m *testing.M) {
	teleporttest.Main()
	dir, err := os.MkdirTemp("", "assay-bin-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "assay")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic("building assay: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	code           int
	stdout, stderr string
}

func assay(t *testing.T, dir string, args ...string) result {
	t.Helper()
	return assayEnv(t, dir, nil, args...)
}

// assayEnv runs assay in dir with env added to an environment that has no
// ASSAY_ENV of its own.
func assayEnv(t *testing.T, dir string, env []string, args ...string) result {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ASSAY_ENV=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("running assay: %v", err)
	}
	return result{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const passing = `"""Passes."""

def verify(ctx):
    ctx.step("One is one")
    expect(1, "one").to_equal(1)
`

const failing = `"""Fails."""

def verify(ctx):
    ctx.step("One is two")
    expect(1, "one").to_equal(2)
`

func TestRunFromSubdirectoryExitsZeroWhenAllPass(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":      "version: 1\n",
		".assay/flows/ok.star":    passing,
		"src/deep/placeholder.go": "package deep\n",
	})

	r := assay(t, filepath.Join(root, "src", "deep"), "run")

	if r.code != 0 {
		t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "ok") || !strings.Contains(r.stdout, "pass") {
		t.Errorf("stdout does not report the flow's verdict:\n%s", r.stdout)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".assay", "runs"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("want one run directory under .assay/runs, got %v (%v)", entries, err)
	}
}

func TestRunExitsOneWhenAFlowFails(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":    "version: 1\n",
		".assay/flows/ok.star":  passing,
		".assay/flows/bad.star": failing,
	})

	r := assay(t, root, "run")

	if r.code != 1 {
		t.Fatalf("exit %d, want 1\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunSelectsFlowsById(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":     "version: 1\n",
		".assay/flows/a/ok.star": passing,
		".assay/flows/bad.star":  failing,
	})

	if r := assay(t, root, "run", "a/ok"); r.code != 0 {
		t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunSelectsByGlobPathAndTag(t *testing.T) {
	smoke := strings.Replace(passing, "\n\ndef", "\n\nflow(tags = [\"smoke\"])\n\ndef", 1)
	money := strings.Replace(passing, "\n\ndef", "\n\nflow(tags = [\"money\"])\n\ndef", 1)
	root := writeProject(t, map[string]string{
		".assay/config.yaml":                "version: 1\n",
		".assay/flows/checkout/pay.star":    smoke,
		".assay/flows/checkout/tax.star":    money,
		".assay/flows/checkout/eu/vat.star": passing,
		".assay/flows/bad.star":             failing,
	})
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"glob", []string{"checkout/*"}, []string{"checkout/pay", "checkout/tax"}},
		{"recursive glob", []string{"checkout/**"}, []string{"checkout/eu/vat", "checkout/pay", "checkout/tax"}},
		{"path", []string{".assay/flows/checkout/eu/vat.star"}, []string{"checkout/eu/vat"}},
		{"tags or", []string{"--tag", "smoke", "--tag", "money"}, []string{"checkout/pay", "checkout/tax"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := assay(t, root, append([]string{"run"}, c.args...)...)
			if r.code != 0 {
				t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
			}
			for _, id := range c.want {
				if !strings.Contains(r.stdout, "pass    "+id+"\n") {
					t.Errorf("stdout does not show %s passing:\n%s", id, r.stdout)
				}
			}
			if got := strings.Count(r.stdout, "pass    "); got != len(c.want) {
				t.Errorf("%d flows passed, want %d:\n%s", got, len(c.want), r.stdout)
			}
		})
	}
}

func TestUsageErrorsExit64(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	cases := map[string][]string{
		"no verb":               nil,
		"unknown verb":          {"frobnicate"},
		"unknown flag":          {"run", "--no-such-flag"},
		"unknown flow":          {"run", "does/not_exist"},
		"glob matching nothing": {"run", "orders/*"},
		"tag matching nothing":  {"run", "--tag", "nightly"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			r := assay(t, root, args...)
			if r.code != 64 {
				t.Fatalf("exit %d, want 64\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
			}
			if r.stderr == "" {
				t.Error("no usage message on stderr")
			}
		})
	}
}

const envConfig = `version: 1
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: { env: { WHERE: local } }
  staging:
    shell: { env: { WHERE: staging } }
`

const whereFlow = `"""Runs in staging."""

def verify(ctx, shell):
    ctx.step("Where")
    expect(shell.run("printf %s $WHERE").stdout, "where").to_equal("staging")
`

func TestRunEnvSelectsTheEnvironment(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":      envConfig,
		".assay/flows/where.star": whereFlow,
	})

	if r := assay(t, root, "run", "--env", "staging"); r.code != 0 {
		t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "run", "--env", "local"); r.code != 1 {
		t.Fatalf("exit %d, want 1\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunWithoutAnEnvironmentExitsThree(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":      envConfig,
		".assay/flows/where.star": whereFlow,
	})

	r := assay(t, root, "run")

	if r.code != 3 || !strings.Contains(r.stderr, "--env") {
		t.Fatalf("exit %d, want 3 with a hint naming --env\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunIDReplaysAndRefusesAnExistingRun(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	const id = "20260101-120000-ab12"

	if r := assay(t, root, "run", "--run-id", id); r.code != 0 || !strings.Contains(r.stdout, "run "+id) {
		t.Fatalf("exit %d, want 0 and run %s\nstdout: %s\nstderr: %s", r.code, id, r.stdout, r.stderr)
	}
	events := filepath.Join(root, ".assay", "runs", id, "events.jsonl")
	before, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}

	r := assay(t, root, "run", "--run-id", id)
	if r.code != 64 || !strings.Contains(r.stderr, id) {
		t.Fatalf("exit %d, want 64 naming the run\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if after, _ := os.ReadFile(events); string(after) != string(before) {
		t.Error("the refused replay changed the existing run's evidence")
	}
	if entries, _ := os.ReadDir(filepath.Join(root, ".assay", "runs")); len(entries) != 1 {
		t.Errorf("runs/ holds %d entries, want 1", len(entries))
	}

	if r := assay(t, root, "run", "--run-id", "latest"); r.code != 64 {
		t.Fatalf("malformed run id: exit %d, want 64\nstderr: %s", r.code, r.stderr)
	}
}

func TestFindingsDoNotChangeTheExitCode(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml": "version: 1\n",
		".assay/flows/leaky.star": `"""Passes, but its cleanup fails."""

def verify(ctx):
    ctx.step("Create")
    ctx.defer(fail, "HTTP 500")
    expect(1, "one").to_equal(1)
`,
	})
	if r := assay(t, root, "run"); r.code != 0 {
		t.Errorf("exit code = %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunByTagWithABrokenFlowFailsPreflightWithEvidence(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":       "version: 1\n",
		".assay/flows/smoke.star":  "\"\"\"Smoke.\"\"\"\nflow(tags = [\"smoke\"])\ndef verify(ctx):\n    pass\n",
		".assay/flows/broken.star": "\"\"\"Broken.\"\"\"\ndef verify(ctx:\n",
	})

	r := assay(t, root, "run", "--tag", "smoke")
	if r.code != 3 || !strings.Contains(r.stderr, "syntax_error") || !strings.Contains(r.stdout, "preflight_failed") {
		t.Fatalf("exit %d, want 3 with the syntax error and a preflight_failed run\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if runs, _ := os.ReadDir(filepath.Join(root, ".assay", "runs")); len(runs) != 1 {
		t.Errorf("got %d run directories, want 1", len(runs))
	}

	if r := assay(t, root, "run", "smoke"); r.code != 0 {
		t.Errorf("run smoke: exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestRunOutPlacesTheRunAndRefusesToOverwrite(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})

	r := assay(t, root, "run", "--out", "artifacts/run")
	if r.code != 0 {
		t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts", "run", "events.jsonl")); err != nil {
		t.Errorf("no evidence where --out points: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(root, ".assay", "runs")); len(entries) > 0 {
		t.Errorf(".assay/runs holds %d runs, want none with --out", len(entries))
	}

	if r := assay(t, root, "run", "--out", "artifacts/run"); r.code != 64 || !strings.Contains(r.stderr, "not empty") {
		t.Errorf("--out to a recorded run: exit %d, stderr %q; want 64 saying it is not empty", r.code, r.stderr)
	}
}
