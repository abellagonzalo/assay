package assay

import (
	"fmt"
	"os"
	"path/filepath"
)

// ErrExists is wrapped by the error Init returns when dir already has a
// .assay/ directory.
var ErrExists = fmt.Errorf("%s already exists", DirName)

const starterConfig = `# assay config: where and how flows reach the system under test.
# Flows name surfaces by parameter; this file binds them per environment.
version: 1

defaults:
  # The environment a run uses when --env and $ASSAY_ENV are not set.
  environment: local
  # timeouts: { call: 30s, flow: 10m }

# Surfaces are declared once, with a type: terminal, http or sql.
surfaces:
  shell:
    type: terminal
    description: A local shell.
  # api:
  #   type: http
  #   description: The service's public API.

# Secrets are named here and resolve from env, cmd or file sources.
# secrets:
#   api_token: { env: API_TOKEN }

# Extra values to redact from evidence, besides the secrets above.
# redact:
#   headers: [X-Internal-Key]
#   keys: [password]

# Each environment binds the surfaces its flows use.
# Put machine-specific values in config.local.yaml, which git ignores.
environments:
  local:
    shell: {}
  # staging:
  #   api: { base_url: "https://api.staging.example.com" }
`

const starterGitignore = `config.local.yaml
runs/
`

const starterFlow = `"""The shell is reachable and answers."""

def verify(ctx, shell):
    ctx.step("Run a command")
    r = shell.run(["echo", "hello"])
    expect(r.stdout, "output").to_match("hello")
`

// Init scaffolds a project in dir: a commented config, a .gitignore, empty
// helpers/ and resources/, one starter flow and the Catalog. It refuses,
// and changes nothing, when dir already has a .assay/ directory; ancestors
// are not consulted.
func Init(dir string) error {
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	assayDir := filepath.Join(root, DirName)
	if _, err := os.Lstat(assayDir); err == nil {
		return fmt.Errorf("%w in %s: refusing to overwrite it", ErrExists, root)
	} else if !os.IsNotExist(err) {
		return err
	}
	for _, d := range []string{"flows", "helpers", "resources"} {
		if err := os.MkdirAll(filepath.Join(assayDir, d), 0o755); err != nil {
			return err
		}
	}
	files := map[string]string{
		"config.yaml":                          starterConfig,
		".gitignore":                           starterGitignore,
		filepath.Join("flows", "hello.star"):   starterFlow,
		filepath.Join("helpers", ".gitkeep"):   "",
		filepath.Join("resources", ".gitkeep"): "",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(assayDir, name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	p, err := Open(root)
	if err != nil {
		return err
	}
	return p.WriteCatalog()
}

// Version gives the version of the assay module the running binary was built
// with, or "(devel)" for a build from a working copy.
func Version() string { return engineVersion() }
