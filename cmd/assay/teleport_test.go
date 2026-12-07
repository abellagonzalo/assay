package main_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/abellagonzalo/assay/internal/teleport/teleporttest"
)

func TestSecondSigintKillsTheTeleportTunnelBeforeAssayExits(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	fake := teleporttest.Install(t, teleporttest.Script{
		DBs:       []teleporttest.DB{{Name: "orders", Allowed: []string{"qa"}}},
		ForwardTo: api.Listener.Addr().String(),
	})
	root := writeProject(t, map[string]string{
		".assay/config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  shell: { type: terminal }
environments:
  local:
    api: { base_url: "http://{endpoint}", via: { teleport-db: { service: orders, db_user: qa } } }
    shell: {}
`,
		".assay/flows/a.star": `"""Its cleanup is slow to finish."""

def verify(ctx, api, shell):
    ctx.step("Wait")
    api.get("/x", check = False)
    ctx.defer(shell.run, "sleep 30")
    shell.run("sleep 30")
`,
	})
	cmd := exec.Command(binary, "run")
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, root, 2)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, root, 3) // the cleanup has started
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("process state = %v, want killed by SIGINT", cmd.ProcessState)
	}
	proxies := fake.Proxies()
	if len(proxies) != 1 {
		t.Fatalf("tsh proxy db ran %d times, want 1", len(proxies))
	}
	if !teleporttest.WaitGroupGone(proxies[0].PID, 500*time.Millisecond) {
		_ = syscall.Kill(-proxies[0].PID, syscall.SIGKILL)
		t.Errorf("tsh proxy db's process group outlived assay")
	}
}
