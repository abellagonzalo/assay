package assay_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// git runs git in dir, failing the test if it fails, and gives its output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func runStarted(t *testing.T, runDir string) *evidence.RunStartedData {
	t.Helper()
	events := readEvents(t, runDir)
	if events[0].Type != evidence.RunStarted {
		t.Fatalf("first event is %s, want run_started", events[0].Type)
	}
	return events[0].Payload.(*evidence.RunStartedData)
}

const flowA = "\"\"\"A.\"\"\"\n\ndef verify(ctx, shell):\n    pass\n"

func TestRunStartedRecordsWhatItTakesToReproduceTheRun(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := project(t, map[string]string{
		"config.yaml":  terminalConfig,
		".gitignore":   "runs/\n",
		"flows/a.star": flowA,
		"flows/b.star": "\"\"\"B.\"\"\"\n\ndef verify(ctx):\n    pass\n",
	})
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "flows")
	commit := git(t, root, "rev-parse", "HEAD")

	res := runWith(t, root, assay.RunOptions{Flows: []string{"a"}, Args: []string{"run", "a"}})
	got := runStarted(t, res.RunDir)

	sum := sha256.Sum256([]byte(flowA))
	if got.Schema != evidence.SchemaVersion || got.EngineVersion == "" || got.RunID != res.RunID || got.Env != "local" || got.Seed != res.RunID {
		t.Errorf("run_started = %+v, want schema %d, an engine version, run id and seed %s, env local", got, evidence.SchemaVersion, res.RunID)
	}
	if got.Git == nil || got.Git.Commit != commit || got.Git.Dirty {
		t.Errorf("git = %+v, want commit %s, clean", got.Git, commit)
	}
	if !slices.Equal(got.Args, []string{"run", "a"}) {
		t.Errorf("args = %q, want the CLI args", got.Args)
	}
	if !slices.Equal(got.ConfigFiles, []string{".assay/config.yaml"}) || got.Config["version"] == nil {
		t.Errorf("config files %q, config %v; want the effective config and its file", got.ConfigFiles, got.Config)
	}
	var types []string
	for _, st := range got.SurfaceTypes {
		if st.Version == "" {
			t.Errorf("surface type %s has no version", st.Name)
		}
		types = append(types, st.Name)
	}
	if !slices.Equal(types, []string{"http", "sql", "terminal"}) {
		t.Errorf("surface types = %q, want the registered ones, sorted", types)
	}
	want := []evidence.Source{{File: ".assay/flows/a.star", SHA256: hex.EncodeToString(sum[:])}}
	if !slices.Equal(got.Sources, want) {
		t.Errorf("sources = %+v, want %+v: each flow the run loads, with its sha256", got.Sources, want)
	}

	if err := os.WriteFile(filepath.Join(root, ".assay", "flows", "a.star"), []byte(flowA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runWith(t, root, assay.RunOptions{Flows: []string{"a"}})
	if got := runStarted(t, res.RunDir); got.Git == nil || got.Git.Commit != commit || !got.Git.Dirty {
		t.Errorf("git = %+v after a change, want commit %s, dirty", got.Git, commit)
	}
}

func TestRunStartedOutsideGitRecordsNoCommit(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/a.star": flowA})
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	if got := runStarted(t, runWith(t, root, assay.RunOptions{}).RunDir); got.Git != nil {
		t.Errorf("git = %+v outside a git repo, want none", got.Git)
	}
}
