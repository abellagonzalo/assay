package assay

import (
	"slices"
	"time"

	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/secret"
	"github.com/abellagonzalo/assay/surface"
)

// SetCleanupGrace sets the cleanup grace budget for a test and restores
// the default when it ends.
func SetCleanupGrace(t interface{ Cleanup(func()) }, d time.Duration) {
	flow.CleanupGrace = d
	t.Cleanup(func() { flow.CleanupGrace = flow.DefaultCleanupGrace })
}

// AddSurfaceType makes t known to the projects a test opens, until it
// ends. It stands in for the WithSurfaceTypes option until that exists.
func AddSurfaceType(tb interface{ Cleanup(func()) }, t *surface.Type) {
	saved := builtinTypes
	builtinTypes = append(slices.Clone(builtinTypes), t)
	tb.Cleanup(func() { builtinTypes = saved })
}

// SetCmdTimeout sets the timeout of ${cmd:} references for a test and
// restores the default when it ends.
func SetCmdTimeout(t interface{ Cleanup(func()) }, d time.Duration) {
	saved := secret.CmdTimeout
	secret.CmdTimeout = d
	t.Cleanup(func() { secret.CmdTimeout = saved })
}
