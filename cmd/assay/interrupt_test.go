package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abellagonzalo/assay/evidence"
)

const terminalConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: {}
`

const waiting = `"""Waits long enough to be interrupted."""

def undo(ctx):
    ctx.log("undone")

def verify(ctx, shell):
    ctx.step("Wait")
    ctx.defer(undo, ctx)
    shell.run("sleep 30")
`

// runEvents reads the events of the only run in root.
func runEvents(t *testing.T, root string) []evidence.Event {
	t.Helper()
	dirs, _ := filepath.Glob(filepath.Join(root, ".assay", "runs", "*"))
	if len(dirs) != 1 {
		t.Fatalf("want one run directory, got %v", dirs)
	}
	r, err := evidence.ReadRun(dirs[0])
	if err != nil {
		t.Fatal(err)
	}
	return r.Events
}

func TestSigintInterruptsTheFlowRunsItsCleanupsSkipsTheRestAndExitsFour(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":     terminalConfig,
		".assay/flows/a.star":    waiting,
		".assay/flows/b_ok.star": passing,
	})
	cmd := exec.Command(binary, "run")
	cmd.Dir = root
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, root)

	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}

	if code := cmd.ProcessState.ExitCode(); code != 4 {
		t.Fatalf("exit %d, want 4\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
	}
	verdicts := map[string]*evidence.FlowFinishedData{}
	var cleanedUp bool
	var finished *evidence.RunFinishedData
	for _, e := range runEvents(t, root) {
		switch d := e.Payload.(type) {
		case *evidence.FlowFinishedData:
			verdicts[e.Flow] = d
		case *evidence.CleanupFinishedData:
			cleanedUp = d.Outcome == evidence.CleanupOK
		case *evidence.RunFinishedData:
			finished = d
		}
	}
	if v := verdicts["a"]; v == nil || v.Verdict != evidence.VerdictError || v.Reason != "interrupted" {
		t.Errorf("a = %+v, want error/interrupted", v)
	}
	if v := verdicts["b_ok"]; v == nil || v.Verdict != evidence.VerdictSkipped {
		t.Errorf("b_ok = %+v, want skipped", v)
	}
	if !cleanedUp {
		t.Error("the interrupted flow's cleanup was not recorded as run")
	}
	if finished == nil || finished.Outcome != evidence.OutcomeAborted {
		t.Errorf("run_finished = %+v, want aborted", finished)
	}
	if !strings.Contains(stdout.String(), "aborted") {
		t.Errorf("stdout does not say the run was aborted:\n%s", stdout.String())
	}
}

// waitForCall waits until the run in root has started a surface call.
func waitForCall(t *testing.T, root string) { t.Helper(); waitForCalls(t, root, 1) }

// waitForCalls waits until the run in root has started n surface calls.
func waitForCalls(t *testing.T, root string, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		files, _ := filepath.Glob(filepath.Join(root, ".assay", "runs", "*", evidence.EventsFile))
		if len(files) == 1 {
			if b, err := os.ReadFile(files[0]); err == nil && strings.Count(string(b), `"type":"call_started"`) >= n {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the run never started a call")
}

func TestRunTimeoutExitsFourAndFlowTimeoutBoundsFlows(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":  terminalConfig,
		".assay/flows/a.star": waiting,
	})

	if r := assay(t, root, "run", "--flow-timeout", "200ms"); r.code != 2 || !strings.Contains(r.stdout, "timeout (scope: flow)") {
		t.Errorf("--flow-timeout: exit %d, want 2 with a flow-scope timeout\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	if r := assay(t, root, "run", "--timeout", "200ms"); r.code != 4 || !strings.Contains(r.stdout, "timeout (scope: run)") {
		t.Errorf("--timeout: exit %d, want 4 with a run-scope timeout\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func TestSecondSigintKillsAssayAtOnce(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml": terminalConfig,
		".assay/flows/a.star": `"""Its cleanup is slow to finish."""

def verify(ctx, shell):
    ctx.step("Wait")
    ctx.defer(shell.run, "sleep 30")
    shell.run("sleep 30")
`,
	})
	cmd := exec.Command(binary, "run")
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, root, 1)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, root, 2) // the cleanup has started
	start := time.Now()
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	if time.Since(start) > 5*time.Second {
		t.Errorf("assay took %s to stop after the second SIGINT", time.Since(start))
	}
	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("process state = %v, want killed by SIGINT", cmd.ProcessState)
	}
}
