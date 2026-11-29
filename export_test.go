package assay

import (
	"time"

	"github.com/abellagonzalo/assay/internal/flow"
)

// SetCleanupGrace sets the cleanup grace budget for a test and restores
// the default when it ends.
func SetCleanupGrace(t interface{ Cleanup(func()) }, d time.Duration) {
	flow.CleanupGrace = d
	t.Cleanup(func() { flow.CleanupGrace = flow.DefaultCleanupGrace })
}
