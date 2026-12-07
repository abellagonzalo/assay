package assay_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/teleport"
	"github.com/abellagonzalo/assay/internal/teleport/teleporttest"
)

func TestATeleportDBViaIsAValidBinding(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}", via: { teleport-db: { service: orders, db_user: qa, db_name: orders, proxy: tp.example.com:443, cluster: staging } } }`),
		"flows/a.star": pingFlow,
	})

	if problems := check(t, root); len(problems) != 0 && problemCodes(problems) != "environment_not_checked" {
		t.Errorf("problems = %s, want none", problemCodes(problems))
	}
}

func TestAMalformedTeleportDBViaIsABindingProblem(t *testing.T) {
	for name, via := range map[string]string{
		"missing service": `{ teleport-db: { db_user: qa } }`,
		"missing db_user": `{ teleport-db: { service: orders } }`,
		"reference":       `{ teleport-db: { service: orders, db_user: "${env:DB_USER}" } }`,
		"unknown key":     `{ teleport-db: { service: orders, db_user: qa, port: 5432 } }`,
		"two kinds":       `{ teleport-db: { service: orders, db_user: qa }, k8s-port-forward: { namespace: shop, target: svc/api, port: 80 } }`,
		"not a mapping":   `{ teleport-db: orders }`,
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}", via: ` + via + ` }`),
				"flows/a.star": pingFlow,
			})

			wantProblem(t, check(t, root), "binding_invalid", ".assay/config.yaml", 0, 0)
		})
	}
}

func TestAnUnknownTeleportDBKeyIsReportedWithTheKnownKeys(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}", via: { teleport-db: { service: orders, db_user: qa, port: 5432 } } }`),
		"flows/a.star": pingFlow,
	})

	p := wantProblem(t, check(t, root), "binding_invalid", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "port") || !strings.Contains(p.Message, "cluster, db_name, db_user, proxy, service") {
		t.Errorf("message %q does not name the unknown key and list the known ones", p.Message)
	}
}

func TestTeleportDBViaAndTheEndpointPlaceholderGoTogether(t *testing.T) {
	without := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://localhost:5432", via: { teleport-db: { service: orders, db_user: qa } } }`),
		"flows/a.star": pingFlow,
	})
	wantProblem(t, check(t, without), "endpoint_placeholder", ".assay/config.yaml", 0, 0)

	placeholderOnly := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}" }`),
		"flows/a.star": pingFlow,
	})
	p := wantProblem(t, check(t, placeholderOnly), "endpoint_placeholder", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Hint, "teleport-db") || !strings.Contains(p.Hint, "k8s-port-forward") {
		t.Errorf("hint %q does not name both via kinds", p.Hint)
	}
}

// viaTeleport is an http binding through a teleport-db tunnel to orders.
const viaTeleport = `{ base_url: "http://{endpoint}", via: { teleport-db: { service: orders, db_user: qa } } }`

func TestWithoutTshOnThePathATeleportTunnelFailsPreflight(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "teleport_tsh", ".assay/config.yaml", 0, 0)
	if p.Hint == "" {
		t.Errorf("problem %+v has no hint", p)
	}
}

// orders is a database the fake tsh lists, allowing qa.
var orders = teleporttest.DB{Name: "orders", Allowed: []string{"qa"}}

func TestAFailingOrExpiredTeleportSessionFailsPreflight(t *testing.T) {
	for _, status := range []string{"fail", "expired"} {
		t.Run(status, func(t *testing.T) {
			fake := teleporttest.Install(t, teleporttest.Script{Status: status, DBs: []teleporttest.DB{orders}})
			root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

			p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "teleport_session", ".assay/config.yaml", 0, 0)
			if !strings.Contains(p.Hint, "tsh login") {
				t.Errorf("hint %q does not say to run tsh login", p.Hint)
			}
			if n := len(fake.Proxies()); n != 0 {
				t.Errorf("tsh proxy db ran %d times without a session", n)
			}
		})
	}
}

func TestAnUnlistedTeleportDatabaseFailsPreflight(t *testing.T) {
	teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{{Name: "payments", Allowed: []string{"qa"}}}})
	root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "teleport_database", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "not found") {
		t.Errorf("message %q does not say the database was not found", p.Message)
	}
}

func TestATeleportDatabaseThatDoesNotAllowTheUserFailsPreflight(t *testing.T) {
	teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{{Name: "orders", Allowed: []string{"admin", "reporting"}}}})
	root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "teleport_database", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, `does not allow user "qa"`) || strings.Contains(p.Message, "not found") {
		t.Errorf("message %q does not say the user is not allowed", p.Message)
	}
}

func TestAWildcardOrMissingUserListLetsTheTunnelOpen(t *testing.T) {
	for name, db := range map[string]teleporttest.DB{
		"wildcard": {Name: "orders", Allowed: []string{"*"}},
		"no users": {Name: "orders", NoUsers: true},
	} {
		t.Run(name, func(t *testing.T) {
			api := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(api.Close)
			teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{db}, ForwardTo: api.Listener.Addr().String()})
			root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

			res := runPreflight(t, root, assay.RunOptions{})

			if res.Outcome != assay.OutcomeCompleted {
				t.Errorf("outcome %q, problems %s; want completed", res.Outcome, problemCodes(res.Problems))
			}
		})
	}
}

func TestProxyAndClusterArePassedToTsh(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	fake := teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{orders}, ForwardTo: api.Listener.Addr().String()})
	root := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}", via: { teleport-db: { service: orders, db_user: qa, db_name: shop, proxy: "tp.example.com:443", cluster: staging } } }`),
		"flows/a.star": pingFlow,
	})

	if res := runPreflight(t, root, assay.RunOptions{}); res.Outcome != assay.OutcomeCompleted {
		t.Fatalf("outcome %q, problems %s", res.Outcome, problemCodes(res.Problems))
	}

	calls := fake.Calls()
	if len(calls) != 3 {
		t.Fatalf("tsh ran %d times, want 3: %+v", len(calls), calls)
	}
	port := calls[2].Args[4]
	want := [][]string{
		{"status", "--format=json", "--proxy=tp.example.com:443"},
		{"db", "ls", "--format=json", "--proxy=tp.example.com:443", "--cluster=staging"},
		{"proxy", "db", "--tunnel", "--port", port, "--db-user", "qa", "--db-name", "shop", "--proxy=tp.example.com:443", "--cluster=staging", "orders"},
	}
	for i, c := range calls {
		if !slices.Equal(c.Args, want[i]) {
			t.Errorf("call %d: tsh %q, want tsh %q", i, c.Args, want[i])
		}
	}
}

// eightLines is stderr whose last five lines an error quotes.
const eightLines = "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\n"

func TestATeleportTunnelThatDoesNotComeUpFailsPreflightWithTshsStderr(t *testing.T) {
	ready := teleport.ReadyTimeout
	teleport.ReadyTimeout = time.Second
	t.Cleanup(func() { teleport.ReadyTimeout = ready })
	for _, proxy := range []string{"exit", "silent"} {
		t.Run(proxy, func(t *testing.T) {
			fake := teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{orders}, Proxy: proxy, Stderr: eightLines})
			root := project(t, map[string]string{"config.yaml": viaConfig(viaTeleport), "flows/a.star": pingFlow})

			p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "teleport_tunnel", ".assay/config.yaml", 0, 0)
			if !strings.Contains(p.Message, "line 4 | line 5 | line 6 | line 7 | line 8") || strings.Contains(p.Message, "line 3") {
				t.Errorf("message %q does not quote the last five lines of tsh's stderr", p.Message)
			}
			if proxy == "exit" && !strings.Contains(p.Message, "exited with status 1 before it listened") {
				t.Errorf("message %q does not say tsh exited before it listened", p.Message)
			}
			wantNoTshLeft(t, fake)
		})
	}
}

// wantNoTshLeft fails the test if any tsh proxy db the fake ran left a
// process in its process group.
func wantNoTshLeft(t *testing.T, fake *teleporttest.Fake) {
	t.Helper()
	proxies := fake.Proxies()
	if len(proxies) == 0 {
		t.Fatal("tsh proxy db never ran")
	}
	for _, c := range proxies {
		if !teleporttest.WaitGroupGone(c.PID, time.Second) {
			t.Errorf("process group %d of tsh proxy db is still alive", c.PID)
		}
	}
}

func TestASQLFlowRunsThroughATeleportTunnelTheEngineOpensAndCloses(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	fake := teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{orders}, ForwardTo: u.Host})
	u.Host = "{endpoint}"
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  db: { type: sql }
environments:
  local:
    db:
      dsn: "` + strings.Replace(u.String(), "%7Bendpoint%7D", "{endpoint}", 1) + `"
      via: { teleport-db: { service: orders, db_user: qa } }
`,
		"flows/a.star": `"""Orders read back through the tunnel."""

def verify(ctx, db):
    ctx.step("Count")
    expect(db.query("SELECT count(*) AS n FROM orders").rows, "rows").to_equal([{"n": 2}])
`,
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), problems %s; want pass", v.Verdict, v.Reason, problemCodes(res.Problems))
	}
	wantNoTshLeft(t, fake)
}

func TestATeleportBindingNoSelectedFlowUsesRunsNoTsh(t *testing.T) {
	fake := teleporttest.Install(t, teleporttest.Script{Status: "fail"})
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  shell: { type: terminal }
environments:
  local:
    api: ` + viaTeleport + `
    shell: {}
`,
		"flows/a.star": "\"\"\"Runs true.\"\"\"\ndef verify(ctx, shell):\n    ctx.step(\"Run\")\n    shell.run([\"true\"])\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomeCompleted || len(res.Problems) != 0 {
		t.Errorf("outcome %q, problems %+v; want completed without problems", res.Outcome, res.Problems)
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Errorf("tsh ran %+v; a via binding no flow uses runs no tsh", calls)
	}
}

// teleportShellConfig binds api through a teleport-db tunnel, and shell.
const teleportShellConfig = `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  shell: { type: terminal }
environments:
  local:
    api: ` + viaTeleport + `
    shell: {}
`

func TestKillingTshMidRunGivesAnEnvironmentErrorNamingTheTunnel(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	fake := teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{orders}, ForwardTo: api.Listener.Addr().String(), Stderr: "Started DB proxy\n"})
	pidFile := filepath.Join(t.TempDir(), "pid")
	root := project(t, map[string]string{
		"config.yaml": teleportShellConfig,
		"flows/kill.star": `"""A call after tsh dies is an error, not a hang."""

def verify(ctx, api, shell):
    ctx.step("Call")
    api.get("/x", check = False)
    ctx.step("Kill tsh")
    shell.run(["sh", "-c", "kill -9 $(cat ` + pidFile + `)"])
    ctx.step("Call again")
    api.get("/x", check = False)
`,
	})
	// The flow reads the pid of tsh proxy db once pre-flight has run it.
	opts := assay.RunOptions{OnEvent: func(e evidence.Event) {
		if e.Type == evidence.FlowStarted {
			if p := fake.Proxies(); len(p) == 1 {
				_ = os.WriteFile(pidFile, []byte(strconv.Itoa(p[0].PID)), 0o644)
			}
		}
	}}

	start := time.Now()
	res := runPreflight(t, root, opts)
	took := time.Since(start)

	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, `Teleport tunnel to database "orders" as "qa" dropped`) || !strings.Contains(v.Reason, "Started DB proxy") {
		t.Errorf("verdict %s, kind %s, reason %q; want an environment error naming the dropped Teleport tunnel and quoting tsh's stderr", v.Verdict, v.Kind, v.Reason)
	}
	if took > 15*time.Second {
		t.Errorf("the run took %s; a dropped tunnel must fail fast", took)
	}
	wantNoTshLeft(t, fake)
}

func TestNoTshIsLeftAfterAnAbortedRunOrAFailedPreflight(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	sleeps := "\"\"\"Sleeps.\"\"\"\ndef verify(ctx, api, shell):\n    ctx.step(\"Sleep\")\n    shell.run([\"sleep\", \"30\"])\n"
	for name, tc := range map[string]struct {
		flow       string
		abort      bool
		want       assay.Outcome
		ignoreTerm bool
	}{
		"aborted":                       {flow: sleeps, abort: true, want: assay.OutcomeAborted},
		"aborted, tsh ignoring SIGTERM": {flow: sleeps, abort: true, want: assay.OutcomeAborted, ignoreTerm: true},
		"failed pre-flight":             {flow: "\"\"\"No verify.\"\"\"\ndef setup(ctx, api):\n    pass\n", want: assay.OutcomePreflightFailed},
	} {
		t.Run(name, func(t *testing.T) {
			fake := teleporttest.Install(t, teleporttest.Script{DBs: []teleporttest.DB{orders}, ForwardTo: api.Listener.Addr().String(), IgnoreTerm: tc.ignoreTerm})
			root := project(t, map[string]string{"config.yaml": teleportShellConfig, "flows/a.star": tc.flow})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opts := assay.RunOptions{OnEvent: func(e evidence.Event) {
				if tc.abort && e.Type == evidence.CallStarted {
					cancel()
				}
			}}
			p, err := openWithTypes(root)
			if err != nil {
				t.Fatal(err)
			}

			res, err := p.Run(ctx, opts)

			if err != nil || res.Outcome != tc.want {
				t.Fatalf("outcome %q, problems %s, error %v; want %q", res.Outcome, problemCodes(res.Problems), err, tc.want)
			}
			wantNoTshLeft(t, fake)
		})
	}
}
