package assay_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

func TestConfigIsStrict(t *testing.T) {
	cases := map[string]struct{ cfg, code string }{
		"missing version":               {"{}\n", "config_version"},
		"empty file":                    {"", "config_version"},
		"unknown version":               {"version: 2\n", "config_version"},
		"not YAML":                      {"version: [1\n", "config_syntax"},
		"unknown key":                   {"version: 1\nsurfacez: {}\n", "config_key"},
		"surface without type":          {"version: 1\nsurfaces: { shell: {} }\n", "surface_type"},
		"unknown surface type":          {"version: 1\nsurfaces: { shell: { type: telnet } }\n", "surface_type"},
		"unknown binding key":           {"version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { cwdd: x } } }\n", "binding_invalid"},
		"binding changes type":          {"version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { type: terminal } } }\n", "binding_invalid"},
		"binding of undeclared surface": {"version: 1\nenvironments: { local: { shell: {} } }\n", "binding_undeclared"},
		"bad binding field type":        {"version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { env: [a] } } }\n", "binding_invalid"},
		"unknown default environment":   {"version: 1\ndefaults: { environment: prod }\nenvironments: { local: {} }\n", "default_environment"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{"config.yaml": c.cfg}))
			if len(problems) != 1 || problems[0].Code != c.code || problems[0].File != ".assay/config.yaml" || !problems.Blocking() {
				t.Errorf("problems = %v, want one blocking %s in .assay/config.yaml", problems, c.code)
			}
		})
	}
}

func TestMissingConfigIsAProblem(t *testing.T) {
	root := project(t, map[string]string{"flows/a.star": passingFlow})
	if problems := check(t, root); problemCodes(problems) != "config_syntax" {
		t.Errorf("problems = %v, want config_syntax", problems)
	}
}

func TestOpenFindsProjectFromSubdirectory(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/a.star": "\"\"\"A.\"\"\"\ndef verify(ctx):\n    pass\n"})
	sub := filepath.Join(root, "deep", "er")
	mkdir(t, sub)
	p, err := assay.Open(sub)
	if err != nil {
		t.Fatal(err)
	}
	if p.Root() != root {
		t.Errorf("Root() = %q, want %q", p.Root(), root)
	}
}

func TestLocalConfigOverridesScalarsReplacesListsAndMergesMaps(t *testing.T) {
	t.Setenv("ASSAY_TEST_KEPT", "kept")
	t.Setenv("ASSAY_TEST_DROPPED", "dropped")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal, env: { A: shared, B: shared } }
environments:
  local:
    shell: { cwd: wrong, inherit_env: [ASSAY_TEST_DROPPED] }
`,
		"config.local.yaml": `surfaces:
  shell: { env: { B: mine } }
environments:
  local:
    shell: { cwd: sub, inherit_env: [ASSAY_TEST_KEPT] }
`,
		"flows/a.star": `"""Sees the local overrides."""

def verify(ctx, shell):
    out = shell.run("echo $A $B ${ASSAY_TEST_KEPT:-none} ${ASSAY_TEST_DROPPED:-none} $(basename $PWD)").stdout
    expect(out, "env").to_equal("shared mine kept none sub\n")
`,
	})
	mkdir(t, filepath.Join(root, "sub"))
	if res := run(t, root); res.Flows[0].Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass", res.Flows[0].Verdict, res.Flows[0].Reason)
	}
}

func TestLocalConfigCannotChangeASurfaceType(t *testing.T) {
	problems := check(t, project(t, map[string]string{
		"config.yaml":       "version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: {} } }\n",
		"config.local.yaml": "surfaces: { shell: { type: http } }\n",
	}))
	if len(problems) != 1 || problems[0].Code != "surface_type" || problems[0].File != ".assay/config.local.yaml" || !problems.Blocking() {
		t.Errorf("problems = %v, want one blocking surface_type in .assay/config.local.yaml", problems)
	}
}

func TestLocalConfigProblemsCiteTheLocalFile(t *testing.T) {
	cases := map[string]struct{ local, code string }{
		"not YAML":            {"surfaces: [\n", "config_syntax"},
		"unknown key":         {"flows: [a]\n", "config_key"},
		"unknown binding key": {"environments: { local: { shell: { cwdd: x } } }\n", "binding_invalid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{
				"config.yaml":       "version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: {} } }\n",
				"config.local.yaml": c.local,
			}))
			if len(problems) != 1 || problems[0].Code != c.code || problems[0].File != ".assay/config.local.yaml" {
				t.Errorf("problems = %v, want one %s in .assay/config.local.yaml", problems, c.code)
			}
		})
	}
}

func TestUnknownKeysNameTheirPath(t *testing.T) {
	cases := map[string]struct{ cfg, code, path string }{
		"in a binding": {"version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { cwdd: x } } }\n",
			"binding_invalid", "environments.local.shell: unknown keys cwdd"},
		"nested in a binding": {"version: 1\nsurfaces: { api: { type: http } }\nenvironments: { local: { api: { base_url: http://x, tls: { insecur: true } } } }\n",
			"binding_invalid", "environments.local.api: tls: unknown keys insecur"},
		"in an unbound surface": {"version: 1\nsurfaces: { shell: { type: terminal, cwdd: x } }\n",
			"surface_invalid", "surfaces.shell: unknown keys cwdd"},
		"in defaults.timeouts": {"version: 1\ndefaults: { timeouts: { step: 1s } }\n",
			"config_key", "step"},
		"a flow list": {"version: 1\nflows: [checkout/pay]\n",
			"config_key", "flows"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{"config.yaml": c.cfg}))
			if len(problems) != 1 || problems[0].Code != c.code || !strings.Contains(problems[0].Message, c.path) {
				t.Errorf("problems = %v, want one %s naming %q", problems, c.code, c.path)
			}
		})
	}
}

func TestDefaultTimeoutsAndABindingTimeoutSetTheEffectiveTimeouts(t *testing.T) {
	cfg := `version: 1
defaults: { environment: local, timeouts: { call: 200ms, flow: 400ms } }
surfaces:
  shell: { type: terminal }
  slow:  { type: terminal }
environments:
  local:
    shell: {}
    slow: { timeout: 300ms }
`
	root := project(t, map[string]string{
		"config.yaml": cfg,
		"flows/call.star": `"""Takes the default call timeout."""

def verify(ctx, shell):
    shell.run("sleep 5")
`,
		"flows/binding.star": `"""Takes its binding's call timeout."""

def verify(ctx, slow):
    slow.run("sleep 5")
`,
		"flows/flow.star": `"""Takes the default flow timeout."""

def verify(ctx, shell):
    for _ in range(8):
        shell.run("sleep 0.1")
`,
	})
	reasons := map[string]string{}
	for _, v := range run(t, root).Flows {
		reasons[v.ID] = v.Reason
	}
	want := map[string]string{
		"call":    "within 200ms",
		"binding": "within 300ms",
		"flow":    "timeout (scope: flow): did not finish within 400ms",
	}
	for id, w := range want {
		if !strings.Contains(reasons[id], w) {
			t.Errorf("%s: reason = %q, want it to contain %q", id, reasons[id], w)
		}
	}

	// --flow-timeout overrides defaults.timeouts.flow.
	res := runWith(t, root, assay.RunOptions{Flows: []string{"flow"}, FlowTimeout: 5 * time.Second})
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Errorf("flow with --flow-timeout = %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestABadDefaultTimeoutIsAProblem(t *testing.T) {
	problems := check(t, project(t, map[string]string{"config.yaml": "version: 1\ndefaults: { timeouts: { call: soon } }\n"}))
	if problemCodes(problems) != "config_key" || !strings.Contains(problems[0].Message, "defaults.timeouts.call") {
		t.Errorf("problems = %v, want one config_key naming defaults.timeouts.call", problems)
	}
}

func TestRunStartedRecordsTheEffectiveConfigAndItsFiles(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":       "version: 1\ndefaults: { environment: local }\nsurfaces: { shell: { type: terminal, env: { A: shared } } }\nenvironments: { local: { shell: {} } }\n",
		"config.local.yaml": "surfaces: { shell: { env: { B: mine } } }\n",
		"flows/a.star":      passingFlow,
	})
	events := readEvents(t, run(t, root).RunDir)
	if events[0].Type != evidence.RunStarted {
		t.Fatalf("first event = %s, want run_started", events[0].Type)
	}
	got := events[0].Payload.(*evidence.RunStartedData)
	if want := []string{".assay/config.yaml", ".assay/config.local.yaml"}; !reflect.DeepEqual(got.ConfigFiles, want) {
		t.Errorf("config files = %v, want %v", got.ConfigFiles, want)
	}
	want := map[string]any{
		"version":      float64(1),
		"defaults":     map[string]any{"environment": "local"},
		"surfaces":     map[string]any{"shell": map[string]any{"type": "terminal", "env": map[string]any{"A": "shared", "B": "mine"}}},
		"environments": map[string]any{"local": map[string]any{"shell": map[string]any{}}},
	}
	if !reflect.DeepEqual(got.Config, want) {
		t.Errorf("config = %#v, want %#v", got.Config, want)
	}
}

func TestAProblemInTheConfigFileCitesItWhenTheLocalFileOverridesAnotherField(t *testing.T) {
	cases := map[string]struct{ cfg, local, code string }{
		"binding": {"version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { cwdd: x } } }\n",
			"environments: { local: { shell: { cwd: sub } } }\n", "binding_invalid"},
		"surface": {"version: 1\nsurfaces: { shell: { type: terminal, cwdd: x } }\n",
			"surfaces: { shell: { cwd: sub } }\n", "surface_invalid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{"config.yaml": c.cfg, "config.local.yaml": c.local}))
			if len(problems) != 1 || problems[0].Code != c.code || problems[0].File != ".assay/config.yaml" {
				t.Errorf("problems = %v, want one %s in .assay/config.yaml", problems, c.code)
			}
		})
	}
}
