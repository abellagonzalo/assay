//go:build k8s

package assay_test

// The opt-in port-forward suite: flows reach workloads in a local cluster
// (kind or similar) through tunnels. Run it with
//
//	ASSAY_K8S_KUBECONFIG=<kubeconfig of a throwaway cluster> go test -tags k8s -run Cluster .
//
// It applies testdata/k8s/workloads.yaml to that cluster, and never reads
// any other kubeconfig.

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
)

var (
	clusterOnce sync.Once
	// clusterFailed is why the workloads did not come up, for every test.
	clusterFailed error
)

// cluster points KUBECONFIG at the test cluster and waits for the
// workloads, applied once per test binary, to be ready.
func cluster(t *testing.T) {
	t.Helper()
	kubeconfig := os.Getenv("ASSAY_K8S_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("set ASSAY_K8S_KUBECONFIG to a throwaway cluster's kubeconfig to run the port-forward suite")
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	clusterOnce.Do(func() {
		for _, args := range [][]string{
			{"apply", "-f", "testdata/k8s/workloads.yaml"},
			{"-n", "assay-test", "rollout", "status", "deploy/web", "deploy/db", "--timeout=180s"},
		} {
			if out, err := exec.Command("kubectl", args...).CombinedOutput(); err != nil {
				clusterFailed = &clusterError{args, string(out)}
				return
			}
		}
	})
	if clusterFailed != nil {
		t.Fatal(clusterFailed)
	}
}

type clusterError struct {
	args []string
	out  string
}

func (e *clusterError) Error() string {
	return "kubectl " + strings.Join(e.args, " ") + ": " + e.out
}

const clusterConfig = `version: 1
defaults: { environment: kind }
surfaces:
  web: { type: http }
  db: { type: sql }
  shell: { type: terminal }
environments:
  kind:
    web:
      base_url: "http://{endpoint}"
      timeout: 20s
      via: { k8s-port-forward: { namespace: assay-test, target: svc/web, port: 8080 } }
    db:
      dsn: "postgres://qa:qa-password@{endpoint}/shop?sslmode=disable"
      via: { k8s-port-forward: { namespace: assay-test, target: svc/db, port: 5432 } }
    shell: {}
`

func TestClusterHTTPAndSQLFlowsRunThroughAPortForward(t *testing.T) {
	cluster(t)
	root := project(t, map[string]string{
		"config.yaml": clusterConfig,
		"flows/web.star": `"""The web server answers through the tunnel."""

def verify(ctx, web):
    ctx.step("Get the index")
    expect(web.get("/").status, "status").to_equal(200)
`,
		"flows/db.star": `"""The database answers through the tunnel."""

def verify(ctx, db):
    ctx.step("Select")
    rows = db.query("SELECT 41 + 1 AS n")
    expect(rows.rows[0]["n"], "n").to_equal(42)
`,
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomeCompleted {
		t.Fatalf("outcome %q, problems %+v", res.Outcome, res.Problems)
	}
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictPass {
			t.Errorf("%s: %s (%s), want pass", f.ID, f.Verdict, f.Reason)
		}
	}
}

func TestClusterKillingTheTargetPodMidRunGivesATransportError(t *testing.T) {
	cluster(t)
	root := project(t, map[string]string{
		"config.yaml": clusterConfig,
		"flows/kill.star": `"""A call after the tunnel's pod dies is an error, not a hang."""

def verify(ctx, web, shell):
    ctx.step("Get the index")
    expect(web.get("/").status, "status").to_equal(200)
    ctx.step("Kill the pod")
    shell.run(["kubectl", "-n", "assay-test", "delete", "pod", "-l", "app=web", "--grace-period=1", "--wait=true"])
    ctx.step("Get the index again")
    web.get("/")
`,
	})

	start := time.Now()
	res := runPreflight(t, root, assay.RunOptions{})
	took := time.Since(start)

	if len(res.Flows) != 1 {
		t.Fatalf("outcome %q, flows %+v, problems %+v", res.Outcome, res.Flows, res.Problems)
	}
	f := res.Flows[0]
	t.Logf("verdict %s, kind %s, reason %q, took %s", f.Verdict, f.Kind, f.Reason, took)
	if f.Verdict != assay.VerdictError || f.Kind != assay.KindEnvironment || strings.Contains(f.Reason, "timeout") || !strings.Contains(f.Reason, "port-forward to service/web:8080 in namespace assay-test dropped") {
		t.Errorf("verdict %s, kind %s, reason %q; want an environment error that is not a timeout", f.Verdict, f.Kind, f.Reason)
	}
	if took > 15*time.Second {
		t.Errorf("the run took %s; a dropped tunnel must fail fast, not wait out the call timeout", took)
	}
	// Leave the next test a Ready pod to forward to.
	_ = exec.CommandContext(context.Background(), "kubectl", "-n", "assay-test", "rollout", "status", "deploy/web", "--timeout=120s").Run()
}
