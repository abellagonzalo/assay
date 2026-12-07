package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRepo makes a git repo with one commit and gives its top, with
// symlinks resolved so that paths compare equal to the ones assay prints.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, "README"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", "README")
	git(t, root, "commit", "-q", "-m", "init")
	return root
}

// worktree adds a linked worktree of repo and gives its top.
func worktree(t *testing.T, repo string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(dir, "wt")
	git(t, repo, "worktree", "add", "-q", "--detach", wt)
	return wt
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	args = append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestInitPrivateWritesTheScaffoldIntoTheGitDirAndLeavesTheTreeClean(t *testing.T) {
	repo := gitRepo(t)

	r := assay(t, repo, "init", "--private")

	if r.code != 0 {
		t.Fatalf("exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	private := filepath.Join(repo, ".git", "assay")
	for _, f := range []string{"config.yaml", "flows/hello.star", "helpers", "resources", "CATALOG.md"} {
		if _, err := os.Stat(filepath.Join(private, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(private, ".gitignore")); err == nil {
		t.Error("a private project got a .gitignore")
	}
	if _, err := os.Stat(filepath.Join(repo, ".assay")); err == nil {
		t.Error("init --private wrote .assay/ into the working tree")
	}
	if st := git(t, repo, "status", "--porcelain"); st != "" {
		t.Errorf("git status is not clean:\n%s", st)
	}
	if !strings.HasPrefix(r.stdout, "wrote .git/assay;") {
		t.Errorf("stdout = %q, want it to name .git/assay", r.stdout)
	}
}

const wherePrivate = `"""The shell starts in the worktree under test."""

def verify(ctx, shell):
    ctx.step("Print the working directory")
    r = shell.run(["pwd", "-P"])
    expect(r.stdout.strip(), "cwd").to_equal(%q)
`

func TestAPrivateProjectRunsFromAnyWorktreeInThatWorktreeAndSharesItsRuns(t *testing.T) {
	repo := gitRepo(t)
	if r := assay(t, repo, "init", "--private"); r.code != 0 {
		t.Fatalf("init: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	wt := worktree(t, repo)
	flow := filepath.Join(repo, ".git", "assay", "flows", "where.star")
	if err := os.WriteFile(flow, []byte(fmt.Sprintf(wherePrivate, wt)), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(wt, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, verb := range [][]string{{"check"}, {"catalog"}, {"run", "where"}} {
		if r := assay(t, sub, verb...); r.code != 0 {
			t.Fatalf("%v from the worktree: exit = %d\n%s%s", verb, r.code, r.stdout, r.stderr)
		}
	}
	runs, err := os.ReadDir(filepath.Join(repo, ".git", "assay", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs in the private project = %v (%v), want one", runs, err)
	}
	if r := assay(t, repo, "show", "e1"); r.code != 0 {
		t.Errorf("show from the main checkout: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if st := git(t, wt, "status", "--porcelain"); st != "" {
		t.Errorf("the worktree is not clean:\n%s", st)
	}
}

func TestARepoWithASharedAndAPrivateProjectIsRefusedNamingBoth(t *testing.T) {
	repo := gitRepo(t)
	if r := assay(t, repo, "init", "--private"); r.code != 0 {
		t.Fatalf("init: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".assay"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, verb := range [][]string{{"check"}, {"run"}, {"catalog"}, {"dir"}} {
		r := assay(t, repo, verb...)
		if r.code == 0 {
			t.Errorf("%v: exit = 0, want non-zero", verb)
		}
		for _, want := range []string{filepath.Join(repo, ".assay"), filepath.Join(repo, ".git", "assay")} {
			if !strings.Contains(r.stderr, want) {
				t.Errorf("%v: stderr does not name %s:\n%s", verb, want, r.stderr)
			}
		}
	}
}

func TestInitPrivateRefusesOutsideGitAndBesideAnyProject(t *testing.T) {
	if r := assay(t, t.TempDir(), "init", "--private"); r.code == 0 || !strings.Contains(r.stderr, "not in a git repository") {
		t.Errorf("outside git: exit = %d, stderr = %q", r.code, r.stderr)
	}

	shared := gitRepo(t)
	if r := assay(t, shared, "init"); r.code != 0 {
		t.Fatalf("init: exit = %d\n%s", r.code, r.stderr)
	}
	if r := assay(t, shared, "init", "--private"); r.code == 0 {
		t.Error("init --private beside .assay/: exit = 0")
	}
	if _, err := os.Stat(filepath.Join(shared, ".git", "assay")); err == nil {
		t.Error("init --private beside .assay/ wrote a private project")
	}

	private := gitRepo(t)
	if r := assay(t, private, "init", "--private"); r.code != 0 {
		t.Fatalf("init --private: exit = %d\n%s", r.code, r.stderr)
	}
	for _, args := range [][]string{{"init", "--private"}, {"init"}} {
		if r := assay(t, private, args...); r.code == 0 {
			t.Errorf("%v beside a private project: exit = 0", args)
		}
	}
	if _, err := os.Stat(filepath.Join(private, ".assay")); err == nil {
		t.Error("init beside a private project wrote .assay/")
	}
}

func TestWithNoProjectTheErrorNamesBothWaysToStartInsideGitOnly(t *testing.T) {
	r := assay(t, gitRepo(t), "check")
	for _, want := range []string{`"assay init"`, `"assay init --private"`} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("in git: stderr lacks %s:\n%s", want, r.stderr)
		}
	}

	r = assay(t, t.TempDir(), "check")
	if !strings.Contains(r.stderr, `"assay init"`) || strings.Contains(r.stderr, "--private") {
		t.Errorf("outside git: stderr = %q, want only assay init", r.stderr)
	}
}

func TestDirPrintsTheProjectDirectory(t *testing.T) {
	repo := gitRepo(t)
	assay(t, repo, "init", "--private")
	wt := worktree(t, repo)

	r := assay(t, wt, "dir")

	if r.code != 0 || strings.TrimSpace(r.stdout) != filepath.Join(repo, ".git", "assay") {
		t.Errorf("private, from a worktree: exit = %d, stdout = %q", r.code, r.stdout)
	}

	shared := t.TempDir()
	assay(t, shared, "init")
	sub := filepath.Join(shared, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	r = assay(t, sub, "dir")
	if want, _ := filepath.EvalSymlinks(filepath.Join(shared, ".assay")); r.code != 0 || strings.TrimSpace(r.stdout) != want {
		t.Errorf("shared, from a subdirectory: exit = %d, stdout = %q, want %s", r.code, r.stdout, want)
	}

	if r := assay(t, t.TempDir(), "dir"); r.code == 0 || !strings.Contains(r.stderr, "no .assay directory") {
		t.Errorf("no project: exit = %d, stderr = %q", r.code, r.stderr)
	}
}

const greetHelper = `"""Greetings."""

def greeting():
    """Says hello."""
    return "hello"
`

const usesHelperAndResource = `"""A private flow reaches its helpers and resources."""

load("@helpers/greet.star", "greeting")

def verify(ctx):
    ctx.step("Use them")
    r = resource("@resources/data.txt")
    expect(greeting(), "greeting").to_equal("hello")
`

func TestAPrivateFlowLoadsHelpersAndResourcesFromAWorktree(t *testing.T) {
	repo := gitRepo(t)
	assay(t, repo, "init", "--private")
	private := filepath.Join(repo, ".git", "assay")
	for name, content := range map[string]string{
		"helpers/greet.star": greetHelper,
		"resources/data.txt": "data\n",
		"flows/reach.star":   usesHelperAndResource,
	} {
		if err := os.WriteFile(filepath.Join(private, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wt := worktree(t, repo)

	if r := assay(t, wt, "run", "reach"); r.code != 0 {
		t.Errorf("run from a worktree: exit = %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestProblemsInAPrivateProjectNameTheRealFile(t *testing.T) {
	repo := gitRepo(t)
	assay(t, repo, "init", "--private")
	flow := filepath.Join(repo, ".git", "assay", "flows", "bare.star")
	if err := os.WriteFile(flow, []byte("def verify(ctx):\n    pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := worktree(t, repo)

	if r := assay(t, repo, "check"); !strings.Contains(r.stdout+r.stderr, ".git/assay/flows/bare.star:") {
		t.Errorf("from the main checkout, want .git/assay/flows/bare.star:\n%s%s", r.stdout, r.stderr)
	}
	r := assay(t, wt, "check")
	if !strings.Contains(r.stdout+r.stderr, flow+":") {
		t.Errorf("from a worktree, want %s:\n%s%s", flow, r.stdout, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, ".assay/") {
		t.Errorf("a private project's messages name .assay/:\n%s%s", r.stdout, r.stderr)
	}
}
