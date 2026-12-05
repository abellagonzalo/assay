package assay_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// runPreflight runs every flow of the project at root with opts and
// returns the result, failing the test if Run returns an error.
func runPreflight(t *testing.T, root string, opts assay.RunOptions) *assay.RunResult {
	t.Helper()
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := p.Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// preflightCodes gives the codes of the preflight_problem events in a run.
func preflightCodes(t *testing.T, runDir string) []string {
	t.Helper()
	var codes []string
	for _, e := range readEvents(t, runDir) {
		if e.Type == evidence.PreflightProblem {
			codes = append(codes, e.Payload.(*evidence.ProblemData).Code)
		}
	}
	return codes
}

const passingFlow = "\"\"\"Passes.\"\"\"\ndef verify(ctx):\n    pass\n"

func TestFailedPreflightSkipsEveryFlowAndRunsNone(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  minimalConfig,
		"flows/a.star": passingFlow,
		"flows/b.star": "\"\"\"No verify.\"\"\"\ndef setup(ctx):\n    pass\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomePreflightFailed {
		t.Errorf("outcome = %q, want preflight_failed", res.Outcome)
	}
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictSkipped || f.Reason != "preflight" {
			t.Errorf("%s: %s (%s), want skipped/preflight", f.ID, f.Verdict, f.Reason)
		}
	}
	if len(res.Flows) != 2 {
		t.Errorf("got %d flow verdicts, want 2", len(res.Flows))
	}
	events := readEvents(t, res.RunDir)
	for _, e := range events {
		if e.Flow != "" {
			t.Errorf("event %d %s belongs to flow %s; a failed pre-flight runs no flow", e.Seq, e.Type, e.Flow)
		}
	}
	if got := preflightCodes(t, res.RunDir); !slices.Equal(got, []string{"missing_verify"}) {
		t.Errorf("preflight problems = %q, want [missing_verify]", got)
	}
	last := events[len(events)-1]
	if fin, ok := last.Payload.(*evidence.RunFinishedData); !ok || fin.Outcome != evidence.OutcomePreflightFailed {
		t.Errorf("last event = %s %+v, want run_finished preflight_failed", last.Type, last.Payload)
	}
}

// preflightFailure runs the project at root with opts, fails the test
// unless its pre-flight failed, and gives the problems it failed on.
func preflightFailure(t *testing.T, root string, opts assay.RunOptions) assay.Problems {
	t.Helper()
	res := runPreflight(t, root, opts)
	if res.Outcome != assay.OutcomePreflightFailed {
		t.Fatalf("outcome = %q (flows %+v), want preflight_failed", res.Outcome, res.Flows)
	}
	return res.Problems
}

func TestPreflightReportsConfigStaticAndReachabilityProblemsTogether(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  old: { type: telnet }
environments:
  local:
    api: { base_url: "` + url + `" }
`,
		"flows/call.star":   pingFlow,
		"flows/broken.star": "\"\"\"No verify.\"\"\"\ndef setup(ctx):\n    pass\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	want := []string{"surface_type", "missing_verify", "surface_unreachable"}
	if got := preflightCodes(t, res.RunDir); !slices.Equal(got, want) || res.Outcome != assay.OutcomePreflightFailed {
		t.Errorf("outcome %q, preflight problems %q; want preflight_failed with %q in check order", res.Outcome, got, want)
	}
}

func TestHTTPReachabilityOnlyConnects(t *testing.T) {
	var conns, requests atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	root := project(t, map[string]string{
		"config.yaml":     httpConfig(srv.URL, ""),
		"flows/idle.star": "\"\"\"Uses the API without calling it.\"\"\"\ndef verify(ctx, api):\n    pass\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if conns.Load() == 0 || requests.Load() != 0 {
		t.Errorf("server saw %d connections and %d requests, want a connection and no request", conns.Load(), requests.Load())
	}
}

// probe is a test-only surface type that records the lifecycle of its
// instances: which surfaces were opened, pinged and closed. A binding
// with down: true fails its Ping.
type probe struct {
	mu                     sync.Mutex
	opened, pinged, closed []string
}

type probeConfig struct {
	Down bool `assay:"down"`
}

type probeInstance struct {
	p    *probe
	name string
	down bool
}

func (i *probeInstance) Ping(context.Context) error {
	i.p.note(&i.p.pinged, i.name)
	if i.down {
		return errors.New("probe is down")
	}
	return nil
}

func (i *probeInstance) Close() error {
	i.p.note(&i.p.closed, i.name)
	return nil
}

func (p *probe) note(list *[]string, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	*list = append(*list, name)
	slices.Sort(*list)
}

func newProbe(t *testing.T) *probe {
	p := &probe{}
	registerSurfaceType(t, &surface.Type{
		Name:   "probe",
		Config: probeConfig{},
		Open: func(_ context.Context, b surface.Binding) (surface.Instance, error) {
			p.note(&p.opened, b.Surface)
			return &probeInstance{p: p, name: b.Surface, down: b.Config.(probeConfig).Down}, nil
		},
	})
	return p
}

const probeConfigYAML = `version: 1
defaults: { environment: local }
surfaces:
  a: { type: probe }
  b: { type: probe }
  unused: { type: probe }
environments:
  local:
    a: {}
    b: { down: %v }
    unused: {}
`

func TestPreflightOpensAndPingsOnlyTheSurfacesTheFlowsUseAndClosesThem(t *testing.T) {
	for _, down := range []bool{false, true} {
		t.Run(fmt.Sprintf("b down %v", down), func(t *testing.T) {
			p := newProbe(t)
			root := project(t, map[string]string{
				"config.yaml":  fmt.Sprintf(probeConfigYAML, down),
				"flows/x.star": "\"\"\"Uses a.\"\"\"\ndef verify(ctx, a):\n    pass\n",
				"flows/y.star": "\"\"\"Uses a and b.\"\"\"\ndef setup(ctx, b):\n    pass\ndef verify(ctx, a):\n    pass\n",
			})

			res := runPreflight(t, root, assay.RunOptions{})

			want := []string{"a", "b"}
			if !slices.Equal(p.opened, want) || !slices.Equal(p.pinged, want) || !slices.Equal(p.closed, want) {
				t.Errorf("opened %q, pinged %q, closed %q; want each %q", p.opened, p.pinged, p.closed, want)
			}
			wantOutcome := assay.OutcomeCompleted
			if down {
				wantOutcome = assay.OutcomePreflightFailed
			}
			if res.Outcome != wantOutcome {
				t.Errorf("outcome %q (%v), want %q", res.Outcome, res.Problems, wantOutcome)
			}
		})
	}
}

// brokenTagProject holds a smoke-tagged flow and an unrelated flow that
// does not parse.
func brokenTagProject(t *testing.T) string {
	return project(t, map[string]string{
		"config.yaml":       minimalConfig,
		"flows/smoke.star":  "\"\"\"Smoke.\"\"\"\nflow(tags = [\"smoke\"])\ndef verify(ctx):\n    pass\n",
		"flows/broken.star": "\"\"\"Broken.\"\"\"\ndef verify(ctx:\n",
	})
}

func TestTagSelectionKeepsAFlowWhoseHeaderCannotBeRead(t *testing.T) {
	root := brokenTagProject(t)
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}

	ids, problems, err := p.Select(nil, []string{"smoke"})
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if !slices.Equal(ids, []string{"broken", "smoke"}) || problemCodes(problems) != "syntax_error" || problems[0].File != ".assay/flows/broken.star" {
		t.Fatalf("Select = %q, %v; want both flows and broken's syntax_error", ids, problems)
	}

	res := runPreflight(t, root, assay.RunOptions{Flows: ids})
	if got := preflightCodes(t, res.RunDir); !slices.Equal(got, []string{"syntax_error"}) || res.Outcome != assay.OutcomePreflightFailed {
		t.Errorf("outcome %q, preflight problems %q; want preflight_failed on syntax_error", res.Outcome, got)
	}
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictSkipped || f.Reason != "preflight" {
			t.Errorf("%s: %s (%s), want skipped/preflight", f.ID, f.Verdict, f.Reason)
		}
	}
	if len(res.Flows) != 2 {
		t.Errorf("got %d verdicts, want both flows", len(res.Flows))
	}
}

func TestSelectingByIDIgnoresAnUnrelatedBrokenFlow(t *testing.T) {
	root := brokenTagProject(t)
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	ids, problems, err := p.Select([]string{"smoke"}, nil)
	if err != nil || len(problems) != 0 {
		t.Fatalf("Select = %q, %v, %v; want smoke alone", ids, problems, err)
	}
	if res := runPreflight(t, root, assay.RunOptions{Flows: ids}); res.Outcome != assay.OutcomeCompleted || res.Flows[0].Verdict != assay.VerdictPass {
		t.Errorf("outcome %q, flows %+v; want smoke to pass", res.Outcome, res.Flows)
	}
}

func TestPreflightReachesTheSurfacesOfAFlowWithAStaticProblem(t *testing.T) {
	p := newProbe(t)
	root := project(t, map[string]string{
		"config.yaml":         fmt.Sprintf(probeConfigYAML, true),
		"flows/nodoc.star":    "def verify(ctx, b):\n    pass\n",
		"flows/unparsed.star": "def verify(ctx, a:\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	want := []string{"missing_docstring", "syntax_error", "surface_unreachable"}
	if got := preflightCodes(t, res.RunDir); !slices.Equal(got, want) {
		t.Errorf("preflight problems = %q, want %q", got, want)
	}
	if !slices.Equal(p.opened, []string{"b"}) {
		t.Errorf("opened %q, want only b: a flow that does not parse uses no surface", p.opened)
	}
}

func TestPreflightDoesNotReachASurfaceOnlyAFlowBoundToBeSkippedUses(t *testing.T) {
	p := newProbe(t)
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  b: { type: probe }
secrets:
  s: { description: "Local does not set it." }
environments:
  local:
    b: { down: true }
`,
		"flows/x.star": "\"\"\"Uses b and reads s.\"\"\"\ndef verify(ctx, b):\n    ctx.secret(\"s\")\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomeCompleted || res.Flows[0].Verdict != assay.VerdictSkipped {
		t.Errorf("outcome %q (%v), flows %+v; want completed with x skipped", res.Outcome, res.Problems, res.Flows)
	}
	if len(p.opened) != 0 {
		t.Errorf("opened %q, want none: only a skipped flow uses b", p.opened)
	}
}
