package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var binary string

func TestMain(m *testing.M) {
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
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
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

func TestUsageErrorsExit64(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":   "version: 1\n",
		".assay/flows/ok.star": passing,
	})
	cases := map[string][]string{
		"no verb":      nil,
		"unknown verb": {"frobnicate"},
		"unknown flag": {"run", "--no-such-flag"},
		"unknown flow": {"run", "does/not_exist"},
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
