package assay

import (
	"os"
	"path/filepath"
	"strings"
)

// PrivateDirName is the name of a private project's directory inside the
// clone's git common directory, which every worktree of the clone shares
// and git never tracks.
const PrivateDirName = "assay"

// gitLayout is where git keeps the repo that holds a directory.
type gitLayout struct {
	top    string // the top of the worktree: the directory that holds .git
	common string // the git common directory, shared by every worktree
}

// findGit gives the git layout of the repo that holds dir, found by walking
// up to the nearest .git, as git does; ok is false when dir is in no repo.
// It reads .git, gitdir and commondir itself rather than calling git.
func findGit(dir string) (gitLayout, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		dotGit := filepath.Join(d, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			gitDir := dotGit
			if !info.IsDir() {
				gitDir = readGitFile(dotGit)
				if gitDir == "" {
					return gitLayout{}, false
				}
			}
			return gitLayout{top: d, common: commonDir(gitDir)}, true
		}
		if filepath.Dir(d) == d {
			return gitLayout{}, false
		}
	}
}

// readGitFile gives the git directory a .git file points at, or "" when
// the file is not a "gitdir: <path>" pointer.
func readGitFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return ""
	}
	return resolveFrom(filepath.Dir(path), strings.TrimSpace(target))
}

// commonDir gives the common directory of gitDir: the one its commondir
// file names, for a linked worktree, or gitDir itself.
func commonDir(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	return resolveFrom(gitDir, strings.TrimSpace(string(data)))
}

func resolveFrom(base, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	return filepath.Clean(path)
}

// privateDir gives the private project directory of the repo that holds
// dir, and whether dir is in a repo at all.
func privateDir(dir string) (gitLayout, string, bool) {
	g, ok := findGit(dir)
	if !ok {
		return gitLayout{}, "", false
	}
	return g, filepath.Join(g.common, PrivateDirName), true
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
