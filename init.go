package assay

import (
	"errors"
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

const starterFlow = `"""The shell is reachable and answers.

Requirement: The shell runs a command and gives back its output

Notes: A starter flow from assay init; replace it with your own.
"""

def verify(ctx, shell):
    ctx.step("Run a command")
    r = shell.run(["echo", "hello"])
    expect(r.stdout, "output").to_match("hello")
`

// ErrNotInGit is wrapped by the error InitPrivate returns when dir is in
// no git repo.
var ErrNotInGit = errors.New("not in a git repository")

// Init scaffolds a project in dir: a commented config, a .gitignore, empty
// helpers/ and resources/, one starter flow and the Catalog. It refuses,
// and changes nothing, when dir already has a .assay/ directory, or when
// the git repo that holds dir has a private project; ancestors' .assay/
// directories are not consulted. It gives the project directory.
func Init(dir string) (string, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	assayDir := filepath.Join(root, DirName)
	if _, err := os.Lstat(assayDir); err == nil {
		return "", fmt.Errorf("%w in %s: refusing to overwrite it", ErrExists, root)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if _, private, ok := privateDir(root); ok && isDir(private) {
		return "", fmt.Errorf("%w: the private project %s; refusing to add a second one", ErrExists, private)
	}
	return assayDir, scaffold(root, assayDir, true)
}

// InitPrivate scaffolds a private project for the git repo that holds dir,
// in the repo's git common directory, where every worktree finds it and git
// never tracks it: what Init writes, but no .gitignore. It refuses, and
// changes nothing, outside a git repo, or when the repo already has a
// private project or dir an .assay/ directory, its own or an ancestor's.
// It gives the project directory.
func InitPrivate(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	g, private, ok := privateDir(abs)
	if !ok {
		return "", fmt.Errorf("%w: %s; a private project lives in the repo's git directory", ErrNotInGit, abs)
	}
	if _, err := os.Lstat(private); err == nil {
		return "", fmt.Errorf("%w: the private project %s; refusing to overwrite it", ErrExists, private)
	}
	if shared, ok := findShared(abs); ok {
		return "", fmt.Errorf("%w: %s; refusing to add a private project beside it", ErrExists, shared)
	}
	return private, scaffold(g.top, private, false)
}

// scaffold writes the starter project into assayDir, then the Catalog of
// the project root opens to.
func scaffold(root, assayDir string, gitignore bool) error {
	for _, d := range []string{"flows", "helpers", "resources"} {
		if err := os.MkdirAll(filepath.Join(assayDir, d), 0o755); err != nil {
			return err
		}
	}
	files := map[string]string{
		"config.yaml":                          starterConfig,
		filepath.Join("flows", "hello.star"):   starterFlow,
		filepath.Join("helpers", ".gitkeep"):   "",
		filepath.Join("resources", ".gitkeep"): "",
	}
	if gitignore {
		files[".gitignore"] = starterGitignore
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
