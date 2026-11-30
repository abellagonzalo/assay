package assay_test

import (
	"path/filepath"
	"testing"

	"github.com/abellagonzalo/assay"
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
