package assay

import (
	"context"
	"fmt"

	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/internal/record"
	"github.com/abellagonzalo/assay/internal/secret"
	"github.com/abellagonzalo/assay/surface"
)

// preflightResult is what pre-flight leaves a run: the flows it loaded,
// the surfaces it opened for them, and every problem it found.
type preflightResult struct {
	flows    []*flow.Flow
	surfaces map[string]*flow.Surface
	problems Problems
	// resolved holds, for each surface whose binding holds a reference,
	// its config with every reference resolved, and failed the surfaces
	// whose references did not all resolve.
	resolved map[string]any
	failed   map[string]bool
	// secrets holds the value of each secret the flows read that is set in
	// the environment and resolved.
	secrets map[string]string
}

// preflight makes the checks a run makes before any flow starts, in
// order, collecting every problem instead of stopping at the first:
//
//  1. the config is valid;
//  2. the environment exists (envProblem, when it does not);
//  3. the surfaces the flows use are bound and complete: an unbound one
//     skips its flow, and an incomplete binding is a config problem;
//  4. every ${…} the run needs resolves: those in env's bindings of the
//     surfaces the selected flows use and in the secrets they read that
//     env sets, each distinct one once, recording a secret_resolved event
//     for it. Like reachability, this covers every flow that parses, also
//     one blocked or bound to be skipped, so its problems show in the
//     same run;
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
func (p *Project) preflight(ctx context.Context, rec *record.Recorder, env string, envProblem *Problem, ids, all []string) *preflightResult {
	pf := &preflightResult{surfaces: map[string]*flow.Surface{}, resolved: map[string]any{}, failed: map[string]bool{}, secrets: map[string]string{}}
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
	pf.problems = append(pf.problems, p.resolveRefs(ctx, rec, env, used, pf)...)
	pf.problems = append(pf.problems, problems...)
	pf.problems = append(pf.problems, p.reach(ctx, env, used.Surfaces, pf)...)
	return pf
}

// resolveRefs resolves into pf the references in env's bindings of the
// surfaces in used and in the secrets in used that env sets, and gives a
// problem for each that does not resolve.
func (p *Project) resolveRefs(ctx context.Context, rec *record.Recorder, env string, used flow.Uses, pf *preflightResult) Problems {
	r := &secret.Resolver{Root: p.root, OnResolve: func(ref secret.Ref, err error) {
		rec.Emit(evidence.SecretResolved, &evidence.SecretResolvedData{Source: ref.Source, Arg: ref.Arg, Resolved: err == nil})
	}}
	interp := func(s string) (string, error) { return r.Interpolate(ctx, s) }
	bindings := p.cfg.Environments[env]
	for _, name := range used.Surfaces {
		b, bound := bindings[name]
		if !bound || !b.Refs() {
			continue
		}
		cfg, err := b.Resolve(interp)
		if err != nil {
			pf.failed[name] = true
			continue
		}
		pf.resolved[name] = cfg
	}
	for _, name := range used.Secrets {
		raw, set := p.cfg.SecretValue(env, name)
		if !set {
			continue
		}
		if v, err := interp(raw); err == nil {
			pf.secrets[name] = v
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	var problems Problems
	for _, f := range r.Failed {
		problems = append(problems, problem.New(problem.SecretUnresolved, p.configFile(), syntax.Position{},
			fmt.Sprintf("%s did not resolve: %v", f.Ref, f.Err), resolveHint(f.Ref)))
	}
	return problems
}

// resolveHint says how to make a reference resolve.
func resolveHint(ref secret.Ref) string {
	switch ref.Source {
	case secret.SourceEnv:
		return fmt.Sprintf("export %s before the run", ref.Arg)
	case secret.SourceCmd:
		return "run the command from the repo root yourself: it must exit 0 and print the value, within " + secret.CmdTimeout.String() + " and without a prompt"
	}
	return "create the file, relative to the repo root, holding the value"
}

// reach opens and pings, for the run, every surface in used that env
// binds and whose references resolved, adding each to pf.surfaces, and gives a problem for each that cannot
// be opened or does not answer. used must name each surface once. A run cut short meanwhile gets no
// problems: a Ping it cancelled says nothing about the environment.
func (p *Project) reach(ctx context.Context, env string, used []string, pf *preflightResult) Problems {
	bindings := p.cfg.Environments[env]
	var problems Problems
	for _, name := range used {
		b, bound := bindings[name]
		if !bound || pf.failed[name] {
			continue
		}
		cfg := b.Config
		if resolved, ok := pf.resolved[name]; ok {
			cfg = resolved
		}
		if ctx.Err() != nil {
			return nil
		}
		t := b.Surface.Type
		inst, err := t.Open(ctx, surface.Binding{Surface: name, Root: p.root, Config: cfg})
		if err != nil {
			problems = append(problems, unreachable(p.configFile(), env, name, t, "could not be opened", err))
			continue
		}
		pf.surfaces[name] = &flow.Surface{Name: name, Type: t, Config: cfg, Instance: inst, Timeout: b.Timeout}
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

// forFlow gives the surfaces and the secrets f uses or, when a surface
// is not bound or a secret is not set, its skipped verdict.
func (pf *preflightResult) forFlow(f *flow.Flow, env string) (map[string]*flow.Surface, map[string]string, *FlowVerdict) {
	secrets := map[string]string{}
	for _, name := range f.Secrets {
		v, ok := pf.secrets[name]
		if !ok {
			// A secret that is set resolved, or pre-flight failed.
			reason := fmt.Sprintf("secret %q is not set in environment %q", name, env)
			if env == "" {
				reason = fmt.Sprintf("secret %q is not set", name)
			}
			return nil, nil, &FlowVerdict{ID: f.ID, Verdict: VerdictSkipped, Reason: reason}
		}
		secrets[name] = v
	}
	out := map[string]*flow.Surface{}
	for _, name := range f.Surfaces {
		s := pf.surfaces[name]
		if s == nil {
			reason := fmt.Sprintf("surface %q is not bound in environment %q", name, env)
			if env == "" {
				reason = fmt.Sprintf("surface %q is not bound: no environment is configured", name)
			}
			return nil, nil, &FlowVerdict{ID: f.ID, Verdict: VerdictSkipped, Reason: reason}
		}
		out[name] = s
	}
	return out, secrets, nil
}

// close closes every surface pre-flight opened.
func (pf *preflightResult) close() {
	for _, s := range pf.surfaces {
		_ = s.Instance.Close()
	}
}
