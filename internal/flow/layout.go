package flow

import (
	"path/filepath"
	"strings"
)

// Layout is where a project's files are: Dir is the project directory,
// .assay/ or a private one, and Root the repo root that problems and
// evidence cite files relative to.
type Layout struct {
	Root string
	Dir  string
}

// Label gives the file at abs as problems and evidence cite it: relative to
// Root, with slashes, when it is under Root, and absolute otherwise, as for
// a private project opened from a linked worktree.
func (l Layout) Label(abs string) string {
	rel, err := filepath.Rel(l.Root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

// Source gives the file at abs relative to Dir, with slashes, as provenance
// records it, so that it does not depend on where the project lives.
func (l Layout) Source(abs string) string {
	rel, err := filepath.Rel(l.Dir, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

// inHelpers says whether file, as problems cite it, is under helpers/.
func (l Layout) inHelpers(file string) bool {
	return strings.HasPrefix(file, l.Label(l.helpersDir())+"/")
}

func (l Layout) helpersDir() string   { return filepath.Join(l.Dir, "helpers") }
func (l Layout) resourcesDir() string { return filepath.Join(l.Dir, "resources") }

// helperFile gives the file of the helper at rest under helpers/: where it
// is and how problems cite it.
func (l Layout) helperFile(rest string) (abs, label string) {
	abs = filepath.Join(l.helpersDir(), filepath.FromSlash(rest))
	return abs, l.Label(abs)
}

// resourceFile gives the file of the resource at rest under resources/:
// where it is and how problems cite it.
func (l Layout) resourceFile(rest string) (abs, label string) {
	abs = filepath.Join(l.resourcesDir(), filepath.FromSlash(rest))
	return abs, l.Label(abs)
}
