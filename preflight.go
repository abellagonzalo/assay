package assay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/config"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/k8s"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/internal/record"
	"github.com/abellagonzalo/assay/internal/redact"
	"github.com/abellagonzalo/assay/internal/secret"
	"github.com/abellagonzalo/assay/internal/teleport"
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
	// skips holds, for each flow bound to be skipped, why.
	skips map[string]string
	// tunnels are the tunnels check 6 opened, and interp interpolates
	// with the run's resolved references.
	tunnels map[string]tunnel
	interp  func(string) (string, error)
	// creds holds what the tunnels' kube credential plugins gave, one
	// result per kube user, for the whole run.
	creds *k8s.Credentials
}

// tunnel is an open tunnel of any kind: Addr is its local address, which
// takes the place of {endpoint}.
type tunnel interface {
	Addr() string
	// Close tears the tunnel down.
	Close() error
	// Dropped says why the tunnel stopped other than by Close, waiting up
	// to wait for it to; it is nil while the tunnel is up.
	Dropped(wait time.Duration) error
}

// preflight makes the checks a run makes before any flow starts, in
// order, collecting every problem instead of stopping at the first:
//
//  1. the config is valid;
//  2. the environment exists (envProblem, when it does not);
//  3. the surfaces the flows use are bound and complete, and the secrets
//     they read are set: an unbound surface or an unset secret skips its
//     flow, and an incomplete binding is a config problem;
//  4. every ${…} the run needs resolves: those in env's bindings of the
//     surfaces the selected flows use and in the secrets they read, each
//     distinct one once, recording a secret_resolved event for it. Like
//     reachability, this covers every flow that parses, also one the
//     static check blocked, so its problems show in the same run, but not
//     one bound to be skipped, which needs nothing;
//  5. the flows pass the static check, against env's bindings and for
//     flowcode collisions;
//  6. transports come up: a tunnel opens for each surface the selected
//     flows use whose binding sets via, and its local address takes the
//     place of {endpoint}. A surface whose tunnel does not open is not
//     opened by check 7;
//  7. every surface the selected flows use is opened and answers its
//     Ping, including the surfaces of a flow the static check blocked, so
//     their problems show in the same run, but not those of a flow bound
//     to be skipped.
//
// Only the surfaces of the selected flows are opened. The caller closes
// what preflight opened, whatever the problems. A flow file that cannot
// be read is a problem that ends the checks.
func (p *Project) preflight(ctx context.Context, rec *record.Recorder, env string, envProblem *Problem, ids, all []string) *preflightResult {
	pf := &preflightResult{surfaces: map[string]*flow.Surface{}, resolved: map[string]any{}, failed: map[string]bool{}, secrets: map[string]string{}, skips: map[string]string{}, tunnels: map[string]tunnel{}, creds: k8s.NewCredentials()}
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
			"check that the flow files under "+p.layout().Label(p.flowsDir())+"/ can be read"))
		return pf
	}
	pf.flows = flows
	for _, f := range flows {
		pf.skips[f.ID] = p.skipReason(env, flow.Uses{Surfaces: f.Surfaces, Secrets: f.Secrets})
	}
	pf.problems = append(pf.problems, p.resolveRefs(ctx, rec, env, used, pf)...)
	pf.problems = append(pf.problems, problems...)
	pf.problems = append(pf.problems, p.transports(ctx, env, used.Surfaces, pf)...)
	pf.problems = append(pf.problems, p.reach(ctx, env, used.Surfaces, pf)...)
	pf.problems = append(pf.problems, p.catalogProblems()...)
	return pf
}

// resolveRefs resolves into pf the references in env's bindings of the
// surfaces in used and in the secrets in used, and gives a problem for
// each that does not resolve. used names only surfaces env binds and
// secrets env sets: those of a flow bound to be skipped are left out.
func (p *Project) resolveRefs(ctx context.Context, rec *record.Recorder, env string, used flow.Uses, pf *preflightResult) Problems {
	r := &secret.Resolver{Root: p.root, OnResolve: func(ref secret.Ref, err error) {
		rec.Emit(evidence.SecretResolved, &evidence.SecretResolvedData{Source: ref.Source, Arg: ref.Arg, Resolved: err == nil})
	}}
	interp := func(s string) (string, error) { return r.Interpolate(ctx, s) }
	pf.interp = interp
	bindings := p.cfg.Environments[env]
	for _, name := range used.Surfaces {
		b := bindings[name]
		if !b.Refs() {
			continue
		}
		cfg, err := b.Resolve(interp, "")
		if err != nil {
			pf.failed[name] = true
			continue
		}
		pf.resolved[name] = cfg
	}
	for _, name := range used.Secrets {
		raw, _ := p.cfg.SecretValue(env, name)
		if v, err := interp(raw); err == nil {
			pf.secrets[name] = v
		}
	}
	var problems Problems
	// Each value is registered for redaction before anything that may
	// hold it, such as a failed command's stderr, is recorded: named
	// secrets first, so that a secret that is a reference counts under
	// its name.
	short := map[string]bool{}
	register := func(label, what, value string) {
		if !rec.Redactor.Add(label, value) && !short[value] {
			short[value] = true
			problems = append(problems, problem.New(problem.SecretTooShort, p.configFile(), syntax.Position{},
				fmt.Sprintf("%s is %d bytes long, under the %d redaction needs, so it is not redacted from the evidence", what, len(value), redact.MinLen),
				"use a longer value; redaction is best-effort, and leaves so short a value in place"))
		}
	}
	for _, name := range used.Secrets {
		if v, ok := pf.secrets[name]; ok {
			register(name, fmt.Sprintf("secret %q", name), v)
		}
	}
	for _, res := range r.Resolved() {
		register(res.Ref.String(), res.Ref.String(), res.Value)
	}
	if ctx.Err() != nil {
		return problems
	}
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

// transports opens a tunnel for each surface in used, whose references
// resolved, that env binds through via, and gives the surface its config
// with {endpoint} filled in. It gives a problem for each tunnel that does
// not open, and leaves that surface out of reach. A run cut short
// meanwhile gets no problems.
func (p *Project) transports(ctx context.Context, env string, used []string, pf *preflightResult) Problems {
	bindings := p.cfg.Environments[env]
	var problems Problems
	for _, name := range used {
		b := bindings[name]
		if b.Via == nil || pf.failed[name] {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		tunnel, pr := p.openTunnel(k8s.WithCredentials(ctx, pf.creds), env, name, b.Via)
		if tunnel == nil {
			pf.failed[name] = true
			if ctx.Err() != nil {
				return nil
			}
			problems = append(problems, *pr)
			continue
		}
		pf.tunnels[name] = tunnel
		cfg, err := b.Resolve(pf.interp, tunnel.Addr())
		if err != nil {
			// The references resolved in check 4; what fails now is
			// the binding, which the address made invalid.
			pf.failed[name] = true
			problems = append(problems, unreachable(p.configFile(), env, name, b.Surface.Type, "could not be opened", err))
			continue
		}
		pf.resolved[name] = cfg
	}
	return problems
}

// openTunnel opens the tunnel via names for surface name, bound in env,
// with the opener of via's kind. It gives the problem instead when the
// tunnel does not open.
func (p *Project) openTunnel(ctx context.Context, env, name string, via *config.Via) (tunnel, *Problem) {
	switch {
	case via.K8sPortForward != nil:
		pf := via.K8sPortForward
		kind, target, _ := config.SplitTarget(pf.Target)
		to := k8s.Target{Context: pf.Context, Namespace: pf.Namespace, Kind: kind, Name: target, Port: pf.Port}
		t, err := k8s.Open(ctx, to)
		if err != nil {
			pr := tunnelProblem(p.configFile(), env, name, to, err)
			return nil, &pr
		}
		return t, nil
	case via.TeleportDB != nil:
		db := via.TeleportDB
		to := teleport.Target{Service: db.Service, DBUser: db.DBUser, DBName: db.DBName, Proxy: db.Proxy, Cluster: db.Cluster}
		t, err := teleport.Open(ctx, to)
		if err != nil {
			pr := teleportProblem(p.configFile(), env, name, to, err)
			return nil, &pr
		}
		return t, nil
	}
	panic("via of no kind")
}

// teleportProblem gives the problem for surface name's Teleport tunnel to
// target, bound in env in the config file, that did not open.
func teleportProblem(file, env, name string, target teleport.Target, err error) Problem {
	escape := "; or open a tunnel yourself (tsh proxy db --tunnel) and bind the surface to its localhost address without via"
	code, hint := problem.TeleportTunnel, "check that tsh proxy db --tunnel works from here, with the same flags"+escape
	var te *teleport.Error
	if errors.As(err, &te) {
		switch te.Kind {
		case teleport.KindTsh:
			code, hint = problem.TeleportTsh, "install tsh (Teleport's client) and put it on PATH"+escape
		case teleport.KindSession:
			code, hint = problem.TeleportSession, "run `tsh login` first"
		case teleport.KindDatabase:
			code, hint = problem.TeleportDatabase, fmt.Sprintf("check the service and db_user of environments.%s.%s.via against tsh db ls", env, name)
		}
	}
	return problem.New(code, file, syntax.Position{},
		fmt.Sprintf("surface %q: Teleport tunnel to %s: %v", name, target, err), hint)
}

// tunnelProblem gives the problem for surface name's tunnel to target,
// bound in env in the config file, that did not open.
func tunnelProblem(file, env, name string, target k8s.Target, err error) Problem {
	code, hint := problem.K8sTunnel, "check that the cluster is reachable from here; if a port-forward from this program cannot work, open a tunnel yourself (kubectl port-forward) and bind the surface to its localhost address without via"
	var ke *k8s.Error
	if errors.As(err, &ke) {
		switch ke.Kind {
		case k8s.KindConfig:
			code, hint = problem.K8sConfig, fmt.Sprintf("check the kubeconfig (KUBECONFIG, then ~/.kube/config) and the context environments.%s.%s.via names", env, name)
		case k8s.KindCredentials:
			code, hint = problem.K8sCredentials, "log in to the cluster first (e.g. run kubectl get pods in a terminal), so that the credential plugin needs no prompt; or open a tunnel yourself and bind the surface to its localhost address without via"
		case k8s.KindForbidden:
			code, hint = problem.K8sForbidden, "ask for get services, list pods, and get and create pods/portforward in the namespace, or use a context that has them"
		case k8s.KindTarget:
			code, hint = problem.K8sTarget, fmt.Sprintf("check the namespace, target and port of environments.%s.%s.via, and that the workload is up", env, name)
		}
	}
	return problem.New(code, file, syntax.Position{},
		fmt.Sprintf("surface %q: port-forward to %s: %v", name, target, err), hint)
}

// reach opens and pings, for the run, every surface in used whose
// references resolved, adding each to pf.surfaces, and gives a problem
// for each that cannot be opened or does not answer. used must name each
// surface once, and only surfaces env binds. A run cut short meanwhile
// gets no problems: a Ping it cancelled says nothing about the
// environment.
func (p *Project) reach(ctx context.Context, env string, used []string, pf *preflightResult) Problems {
	bindings := p.cfg.Environments[env]
	var problems Problems
	for _, name := range used {
		b := bindings[name]
		if pf.failed[name] {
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
		if tunnel, ok := pf.tunnels[name]; ok {
			pf.surfaces[name].Dropped = tunnel.Dropped
		}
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

// skipReason gives why a flow that uses uses is skipped in env: a
// secret it reads that env does not set or, failing that, a surface it
// uses that env does not bind. It is empty for a flow that can run there.
func (p *Project) skipReason(env string, uses flow.Uses) string {
	for _, name := range uses.Secrets {
		if _, set := p.cfg.SecretValue(env, name); !set {
			if env == "" {
				return fmt.Sprintf("secret %q is not set", name)
			}
			return fmt.Sprintf("secret %q is not set in environment %q", name, env)
		}
	}
	bindings := p.cfg.Environments[env]
	for _, name := range uses.Surfaces {
		if _, bound := bindings[name]; !bound {
			if env == "" {
				return fmt.Sprintf("surface %q is not bound: no environment is configured", name)
			}
			return fmt.Sprintf("surface %q is not bound in environment %q", name, env)
		}
	}
	return ""
}

// forFlow gives the surfaces and the secrets f uses or, when a surface
// is not bound or a secret is not set, its skipped verdict.
func (pf *preflightResult) forFlow(f *flow.Flow) (map[string]*flow.Surface, map[string]string, *FlowVerdict) {
	if reason := pf.skips[f.ID]; reason != "" {
		return nil, nil, &FlowVerdict{ID: f.ID, Verdict: VerdictSkipped, Reason: reason}
	}
	// A flow that is not skipped had its secrets resolved and its surfaces
	// opened, or pre-flight failed.
	secrets := map[string]string{}
	for _, name := range f.Secrets {
		secrets[name] = pf.secrets[name]
	}
	out := map[string]*flow.Surface{}
	for _, name := range f.Surfaces {
		out[name] = pf.surfaces[name]
	}
	return out, secrets, nil
}

// close closes every surface pre-flight opened, then the tunnels they
// went through, and kills any kube credential plugin still running.
func (pf *preflightResult) close() {
	for _, s := range pf.surfaces {
		_ = s.Instance.Close()
	}
	for _, t := range pf.tunnels {
		_ = t.Close()
	}
	pf.creds.Close()
}

// KillTunnels kills, at once, every tunnel that runs as a process of its
// own, such as a Teleport tunnel's tsh, for a process about to exit
// without closing them: those processes would outlive it. In-process
// tunnels end with the process anyway.
func KillTunnels() {
	teleport.KillAll()
}

// catalogProblems gives a warning when a committed Catalog is stale. A
// repo without a Catalog gets none: it has not adopted one.
func (p *Project) catalogProblems() Problems {
	if state, err := p.CatalogState(); err != nil || state != CatalogStale {
		return nil
	}
	file := p.CatalogLocation()
	return Problems{problem.New(problem.CatalogStale, file, syntax.Position{},
		file+" is out of date: it differs from what the config, helpers and resources now offer",
		p.catalogHint())}
}
