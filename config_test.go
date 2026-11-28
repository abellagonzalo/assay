package assay_test

import (
	"path/filepath"
	"testing"

	"github.com/abellagonzalo/assay"
)

func TestConfigIsStrict(t *testing.T) {
	cases := map[string]string{
		"missing version":               "{}\n",
		"empty file":                    "",
		"unknown version":               "version: 2\n",
		"unknown key":                   "version: 1\nsurfacez: {}\n",
		"surface without type":          "version: 1\nsurfaces: { shell: {} }\n",
		"unknown surface type":          "version: 1\nsurfaces: { shell: { type: telnet } }\n",
		"unknown binding key":           "version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { cwdd: x } } }\n",
		"binding changes type":          "version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { type: terminal } } }\n",
		"binding of undeclared surface": "version: 1\nenvironments: { local: { shell: {} } }\n",
		"bad binding field type":        "version: 1\nsurfaces: { shell: { type: terminal } }\nenvironments: { local: { shell: { env: [a] } } }\n",
		"unknown default environment":   "version: 1\ndefaults: { environment: prod }\nenvironments: { local: {} }\n",
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{"config.yaml": cfg})
			if _, err := assay.Open(root); err == nil {
				t.Fatal("Open succeeded, want a config error")
			}
		})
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
