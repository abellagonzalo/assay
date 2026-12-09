package assay_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

func TestAPrivateRunFromAWorktreeRecordsThatWorktreeAndPathsInTheProject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "one")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, repo, "worktree", "add", "-q", "--detach", wt)
	git(t, wt, "commit", "-q", "--allow-empty", "-m", "two")
	commit := git(t, wt, "rev-parse", "HEAD")
	if _, err := assay.InitPrivate(repo); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(repo, ".git", "assay")
	for name, content := range map[string]string{"config.yaml": terminalConfig, "flows/a.star": flowA} {
		if err := os.WriteFile(filepath.Join(private, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got := runStarted(t, runWith(t, wt, assay.RunOptions{Flows: []string{"a"}}).RunDir)

	if got.Git == nil || got.Git.Commit != commit {
		t.Errorf("git = %+v, want the worktree's commit %s", got.Git, commit)
	}
	sum := sha256.Sum256([]byte(flowA))
	want := []evidence.Source{{File: "flows/a.star", SHA256: hex.EncodeToString(sum[:])}}
	if !slices.Equal(got.Sources, want) {
		t.Errorf("sources = %+v, want %+v", got.Sources, want)
	}
}

func TestAPrivateProjectResolvesResourcesAndHelpersThroughInFolderSymlinks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	if _, err := assay.InitPrivate(repo); err != nil {
		t.Fatal(err)
	}
	srv, _, files := multipartServer(t)
	private := filepath.Join(repo, ".git", "assay")
	for name, content := range map[string]string{
		"config.yaml":          httpConfig(srv.URL, ""),
		"resources/v1/doc.txt": "private-doc",
		"helpers/v1/up.star": `"""Uploads."""

def up(api):
    """Uploads the document."""
    api.post("/upload", files = {"doc": resource("@resources/doc.txt")})
`,
		"flows/f.star": `"""Uploads a private document."""

load("@helpers/up.star", "up")

def verify(ctx, api):
    ctx.step("Upload")
    up(api)
`,
	} {
		path := filepath.Join(private, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"resources/doc.txt": "v1/doc.txt", "helpers/up.star": "v1/up.star"} {
		if err := os.Symlink(target, filepath.Join(private, link)); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
	}

	if v := flowVerdict(t, runWith(t, repo, assay.RunOptions{Flows: []string{"f"}})); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if got := files["doc"].content; got != "private-doc" {
		t.Errorf("server got %q, want the private resource", got)
	}
}
