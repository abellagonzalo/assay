package assay

import (
	"context"
	"slices"
	"strings"

	"github.com/abellagonzalo/assay/evidence"
)

// Problem is one coded, located issue the engine reports so that an author
// can fix it: Code is stable, File is relative to the repo root, and Line
// and Col, when set, locate the cause. Every piece of feedback, from Check,
// pre-flight or a running flow, has this shape.
type Problem = evidence.ProblemData

// Severity says whether a problem blocks a run.
type Severity = evidence.Severity

// The severities: errors block a run; warnings and hints never do.
const (
	SeverityError   = evidence.SeverityError
	SeverityWarning = evidence.SeverityWarning
	SeverityHint    = evidence.SeverityHint
)

// Problems are the problems a check found. As an error, from Run, they
// say why the run could not start.
type Problems []Problem

// Blocking says whether any of the problems blocks a run.
func (ps Problems) Blocking() bool {
	return slices.ContainsFunc(ps, func(p Problem) bool { return p.Severity == SeverityError })
}

// Error lists the problems, one per line.
func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// CheckOptions configures a check.
type CheckOptions struct {
	// Flows are the ids of the flows to check. Empty means every flow.
	Flows []string
	// Env, if set, also checks the flows against this environment: it
	// exists, the surfaces the flows use are bound there, and each
	// primitive they call can be used with its binding. Even then, Check
	// resolves no ${…} and opens nothing.
	Env string
}

// Check checks the selected flows without touching any environment: it
// resolves no ${…}, opens no tunnel and makes no network call. It gives
// every problem it finds, not just the first; nothing blocks a run unless
// Problems.Blocking. It returns an error only when it cannot check, such
// as for a flow that does not exist.
func (p *Project) Check(ctx context.Context, opts CheckOptions) (Problems, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, problems, err := p.checkFlows(opts.Flows, opts.Env)
	return problems, err
}
