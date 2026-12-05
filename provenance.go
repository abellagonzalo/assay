package assay

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/surface"
)

// modulePath is the assay module's path.
const modulePath = "github.com/abellagonzalo/assay"

// devel is the version of a build from a working copy.
const devel = "(devel)"

// engineVersion gives the version of the assay module the running binary
// was built with: its own version, or the version a custom binary
// requires, or devel.
func engineVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return devel
	}
	if info.Main.Path == modulePath {
		return cmp.Or(info.Main.Version, devel)
	}
	for _, d := range info.Deps {
		if d.Path == modulePath {
			if d.Replace != nil {
				return cmp.Or(d.Replace.Version, devel)
			}
			return d.Version
		}
	}
	return devel
}

// gitTimeout bounds each git command gitState runs.
const gitTimeout = 10 * time.Second

// gitState gives the commit the git repo holding dir is at, and whether
// its working tree is dirty, or nil when dir is in no git repo or git
// cannot tell.
func gitState(dir string) *evidence.Git {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	gitOut := func(args ...string) (string, bool) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	commit, ok := gitOut("rev-parse", "--verify", "-q", "HEAD")
	if !ok || commit == "" {
		return nil
	}
	status, ok := gitOut("status", "--porcelain")
	if !ok {
		return nil
	}
	return &evidence.Git{Commit: commit, Dirty: status != ""}
}

// surfaceTypeRecords gives types, the registered surface types, as run_started records them, sorted by name.
func surfaceTypeRecords(types []*surface.Type) []evidence.SurfaceType {
	out := make([]evidence.SurfaceType, 0, len(types))
	for _, t := range types {
		out = append(out, evidence.SurfaceType{Name: t.Name, Version: t.Version})
	}
	slices.SortFunc(out, func(a, b evidence.SurfaceType) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// sources gives the files of the flows ids, relative to the repo root,
// with their sha256. A flow that cannot be read is left out; pre-flight
// reports it.
func (p *Project) sources(ids []string) []evidence.Source {
	out := []evidence.Source{}
	for _, id := range ids {
		data, err := os.ReadFile(p.flowPath(id))
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(p.root, p.flowPath(id))
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		out = append(out, evidence.Source{File: filepath.ToSlash(rel), SHA256: hex.EncodeToString(sum[:])})
		// The helpers it loads follow, once each however many flows load them.
		for _, h := range flow.HelperSources(p.root, p.flowPath(id)) {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}
