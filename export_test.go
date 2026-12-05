package assay

import (
	"time"

	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/secret"
)

// SetCleanupGrace sets the cleanup grace budget for a test and restores
// the default when it ends.
func SetCleanupGrace(t interface{ Cleanup(func()) }, d time.Duration) {
	flow.CleanupGrace = d
	t.Cleanup(func() { flow.CleanupGrace = flow.DefaultCleanupGrace })
}

// SetCmdTimeout sets the timeout of ${cmd:} references for a test and
// restores the default when it ends.
func SetCmdTimeout(t interface{ Cleanup(func()) }, d time.Duration) {
	saved := secret.CmdTimeout
	secret.CmdTimeout = d
	t.Cleanup(func() { secret.CmdTimeout = saved })
}
