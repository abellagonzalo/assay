package assay

import (
	"context"
	"fmt"

	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/surface"
)

// preflightResult is what pre-flight leaves a run: the flows it loaded,
// the surfaces it opened for them, and every problem it found.
type preflightResult struct {
	flows    []*flow.Flow
	surfaces map[string]*flow.Surface
	problems Problems
}

// preflight makes the checks a run makes before any flow starts, in
// order, collecting every problem instead of stopping at the first:
//
//  1. the config is valid;
//  2. the environment exists (envProblem, when it does not);
//  3. the surfaces the flows use are bound and complete: an unbound one
//     skips its flow, and an incomplete binding is a config problem;
//  4. every ${…} the run needs resolves, which is a no-op until secrets
//     exist;
//  5. the flows pass the static check, against env's bindings and for
//     flowcode collisions;
//  6. transports come up, which is a no-op until there are transports;
//  7. every surface the selected flows use that env binds is opened and
//     answers its Ping, including the surfaces of a flow the static check
//     blocked, so their problems show in the same run.
//
// Only the surfaces of the selected flows are opened. The caller closes
// what preflight opened, whatever the problems. A flow file that cannot
// be read is a problem that ends the checks.
func (p *Project) preflight(ctx context.Context, env string, envProblem *Problem, ids, all []string) *preflightResult {
	pf := &preflightResult{surfaces: map[string]*flow.Surface{}}
	pf.problems = append(pf.problems, p.configProblems()...)
	if p.cfgBroken {
		return pf
	}
	if envProblem != nil {
		pf.problems = append(pf.problems, *envProblem)
	}
	flows, used, problems, err := p.checkFlows(ids, all, env)
	if err != nil {
		pf.problems = append(pf.problems, problem.New(problem.FlowUnreadable, "", syntax.Position{}, err.Error(),
			"check that the flow files under .assay/flows/ can be read"))
		return pf
	}
	pf.flows = flows
	pf.problems = append(pf.problems, problems...)
	pf.problems = append(pf.problems, p.reach(ctx, env, used, pf.surfaces)...)
	return pf
}

// reach opens and pings, for the run, every surface in used that env
// binds, adding each to opened, and gives a problem for each that cannot
// be opened or does not answer. used must name each surface once. A run cut short meanwhile gets no
// problems: a Ping it cancelled says nothing about the environment.
func (p *Project) reach(ctx context.Context, env string, used []string, opened map[string]*flow.Surface) Problems {
	bindings := p.cfg.Environments[env]
	var problems Problems
	for _, name := range used {
		b, bound := bindings[name]
		if !bound {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		t := b.Surface.Type
		inst, err := t.Open(ctx, surface.Binding{Surface: name, Root: p.root, Config: b.Config})
		if err != nil {
			problems = append(problems, unreachable(p.configFile(), env, name, t, "could not be opened", err))
			continue
		}
		opened[name] = &flow.Surface{Name: name, Type: t, Config: b.Config, Instance: inst, Timeout: b.Timeout}
		if err := inst.Ping(ctx); err != nil {
			problems = append(problems, unreachable(p.configFile(), env, name, t, "is not reachable", err))
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return problems
}

// unreachable gives the surface_unreachable problem for surface name, of
// type t, bound in env in the config file, that could not be opened or
// pinged: what says which, and err why.
func unreachable(file, env, name string, t *surface.Type, what string, err error) Problem {
	where := fmt.Sprintf("environments.%s.%s", env, name)
	if env == "" {
		where = "surfaces." + name
	}
	return problem.New(problem.SurfaceUnreachable, file, syntax.Position{},
		fmt.Sprintf("surface %q (%s) %s: %v", name, t.Name, what, err),
		fmt.Sprintf("check that the system is up and that %s in %s points at it", where, file))
}

// forFlow gives the surfaces f uses or, when one is not bound, its
// skipped verdict.
func (pf *preflightResult) forFlow(f *flow.Flow, env string) (map[string]*flow.Surface, *FlowVerdict) {
	out := map[string]*flow.Surface{}
	for _, name := range f.Surfaces {
		s := pf.surfaces[name]
		if s == nil {
			reason := fmt.Sprintf("surface %q is not bound in environment %q", name, env)
			if env == "" {
				reason = fmt.Sprintf("surface %q is not bound: no environment is configured", name)
			}
			return nil, &FlowVerdict{ID: f.ID, Verdict: VerdictSkipped, Reason: reason}
		}
		out[name] = s
	}
	return out, nil
}

// close closes every surface pre-flight opened.
func (pf *preflightResult) close() {
	for _, s := range pf.surfaces {
		_ = s.Instance.Close()
	}
}
