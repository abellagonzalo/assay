package flow

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The timeout scopes, as reasons name them.
const (
	ScopeCall    = "call"
	ScopeFlow    = "flow"
	ScopeRun     = "run"
	ScopeCleanup = "cleanup"
)

// DefaultCleanupGrace is how long a flow's cleanups may take, together,
// once its phases have ended, whatever ended them.
const DefaultCleanupGrace = 60 * time.Second

// CleanupGrace is the cleanup grace budget runs use. Only tests change it.
var CleanupGrace = DefaultCleanupGrace

// Timeout is the cause given to a context that runs out of time: the scope
// whose timeout fired, and its limit. Its message is the reason recorded.
type Timeout struct {
	Scope string
	Limit time.Duration
}

func (t *Timeout) Error() string {
	return fmt.Sprintf("timeout (scope: %s): did not finish within %s", t.Scope, t.Limit)
}

// Interrupted is the reason recorded when a flow's context ends for any
// cause but a Timeout, such as SIGINT or the caller cancelling the run.
const Interrupted = "interrupted"

// StopReason says why ctx, which has ended, ended: the message of its
// Timeout cause, or Interrupted.
func StopReason(ctx context.Context) string {
	var t *Timeout
	if errors.As(context.Cause(ctx), &t) {
		return t.Error()
	}
	return Interrupted
}
