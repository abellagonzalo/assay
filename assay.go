// Package assay runs reproducible QA flows. Open a project, then Run its
// flows; each run writes its evidence, and the report.md and junit.xml
// rendered from it, to .assay/runs/<run_id>/.
package assay

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/config"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/internal/record"
	"github.com/abellagonzalo/assay/internal/redact"
	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/http"
	"github.com/abellagonzalo/assay/surfaces/sql"
	"github.com/abellagonzalo/assay/surfaces/terminal"
	"go.starlark.net/syntax"
)

// DirName is the name of the project directory, found by walking up from the
// directory given to Open.
const DirName = ".assay"

// Outcome is how a run ended.
type Outcome = evidence.Outcome

// The run outcomes.
const (
	OutcomeCompleted       = evidence.OutcomeCompleted
	OutcomeAborted         = evidence.OutcomeAborted
	OutcomePreflightFailed = evidence.OutcomePreflightFailed
)

// Verdict is the outcome of one flow in a run.
type Verdict = evidence.Verdict

// The verdicts.
const (
	VerdictPass    = evidence.VerdictPass
	VerdictFail    = evidence.VerdictFail
	VerdictError   = evidence.VerdictError
	VerdictSkipped = evidence.VerdictSkipped
)

// ErrorKind says who can fix an error verdict.
type ErrorKind = evidence.ErrorKind

// The error kinds.
const (
	KindAuthor      = evidence.KindAuthor
	KindEnvironment = evidence.KindEnvironment
)

// EnvVar names the environment variable that selects the environment when
// RunOptions.Env is empty.
const EnvVar = "ASSAY_ENV"

// builtinTypes are the surface types every project has.
var builtinTypes = []*surface.Type{&terminal.Type, &http.Type, &sql.Type}

// Option customises the engine a project, a reference or a report is made
// with. There is no global registry: a custom binary passes its options to
// each call, or to cli.Main, which does.
type Option func(*options)

type options struct{ custom []*surface.Type }

// WithSurfaceTypes adds surface types to the built-in ones, so that a team
// can compile its own binary with, say, a message bus. A custom type
// behaves exactly like a built-in: config, pre-flight, the static check,
// the Catalog, the reference and the evidence treat them alike. A name
// that is empty, that a built-in or another type already has, or a type
// without Config or Open, is rejected: by Open, Reference and the like.
func WithSurfaceTypes(types ...*surface.Type) Option {
	return func(o *options) { o.custom = append(o.custom, types...) }
}

// surfaceTypesOf gives the built-in types and the custom ones the options
// add, or why the custom ones cannot be registered.
func surfaceTypesOf(opts []Option) ([]*surface.Type, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	out := slices.Clone(builtinTypes)
	for _, t := range o.custom {
		switch {
		case t == nil:
			return nil, errors.New("assay: cannot register a nil surface type")
		case t.Name == "":
			return nil, errors.New("assay: cannot register a surface type without a name")
		case t.Config == nil || t.Open == nil:
			return nil, fmt.Errorf("assay: surface type %q needs a Config and an Open", t.Name)
		}
		if i := slices.IndexFunc(out, func(x *surface.Type) bool { return x.Name == t.Name }); i >= 0 {
			if i < len(builtinTypes) {
				return nil, fmt.Errorf("assay: surface type %q is built in and cannot be registered again", t.Name)
			}
			return nil, fmt.Errorf("assay: surface type %q is registered twice", t.Name)
		}
		out = append(out, t)
	}
	return out, nil
}

// ErrNoProject is returned by Open when it finds neither an .assay/
// directory nor a private project.
var ErrNoProject = errors.New("no " + DirName + " directory found")

// ErrTwoProjects is returned by Open when a repo has both an .assay/
// directory and a private project.
var ErrTwoProjects = errors.New("two assay projects")

// ErrUsage is wrapped by every error that means the caller asked for
// something malformed or impossible, such as a selection that matches no
// flow; the CLI exits 64 for it.
var ErrUsage = errors.New("usage error")

// ErrUnknownFlow is returned by Select and Run when a requested flow does
// not exist. It is a usage error.
var ErrUnknownFlow = fmt.Errorf("%w: unknown flow", ErrUsage)

// ErrEmptySelection is returned by Select when a selector, or the selection
// as a whole, matches no flow. It is a usage error.
var ErrEmptySelection = fmt.Errorf("%w: no flow matches", ErrUsage)

// ErrInvalidRunID is returned by Run when RunOptions.RunID is not a run id.
// It is a usage error.
var ErrInvalidRunID = fmt.Errorf("%w: invalid run id", ErrUsage)

// ErrRunExists is returned by Run when RunOptions.RunID names a run that is
// already recorded, or RunOptions.Out a directory that holds files; a run
// never overwrites evidence. It is a usage error.
var ErrRunExists = fmt.Errorf("%w: run already exists", ErrUsage)

// runIDPattern is the run id format, YYYYMMDD-HHMMSS-xxxx: the UTC start
// time and 4 random base36 chars, so that run ids sort by time and are safe
// inside names.
var runIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-z]{4}$`)

// runIDTime is the layout of the start time a run id begins with.
const runIDTime = "20060102-150405"

// Project is an assay project: a repo with a valid .assay/ directory.
type Project struct {
	// root is the directory that holds .assay/ or, for a private project,
	// the top of the worktree it was opened from.
	root string
	dir  string // the project directory: .assay/ or the private one
	cfg  *config.Config
	// cfgProblems are the problems in the config file; cfgBroken says the
	// file could not be read as a config at all, and cfg is empty.
	cfgProblems Problems
	cfgBroken   bool
	// types are the surface types the project knows: built in, then custom.
	types []*surface.Type
}

// Open finds the project for dir and loads its config: the .assay/
// directory in dir or its nearest ancestor that has one, as git does, or
// else the private project of the git repo that holds dir, kept in the
// repo's git common directory so that every worktree shares it. A repo
// with both is refused. A config with problems still opens: Check and the
// pre-flight of every Run report them.
//
// Options register custom surface types; see WithSurfaceTypes.
func Open(dir string, opts ...Option) (*Project, error) {
	types, err := surfaceTypesOf(opts)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, dirPath := "", ""
	if shared, ok := findShared(abs); ok {
		root, dirPath = filepath.Dir(shared), shared
	}
	g, private, inGit := privateDir(abs)
	if inGit && isDir(private) {
		if dirPath != "" {
			return nil, fmt.Errorf("%w: %s and the private project %s; move or delete one", ErrTwoProjects, dirPath, private)
		}
		root, dirPath = g.top, private
	}
	if dirPath == "" {
		hint := `run "assay init" (shared)`
		if inGit {
			hint += ` or "assay init --private" (just for you)`
		}
		return nil, fmt.Errorf("%w in %s or any parent directory, nor a private project; %s", ErrNoProject, abs, hint)
	}
	layout := flow.Layout{Root: root, Dir: dirPath}
	cfg, problems := config.Load(dirPath, layout.Label(dirPath), types)
	p := &Project{root: root, dir: dirPath, cfg: cfg, cfgProblems: problems, types: types}
	if cfg == nil {
		p.cfg, p.cfgBroken = &config.Config{}, true
	}
	return p, nil
}

// findShared gives the .assay/ directory in dir or its nearest ancestor
// that has one.
func findShared(dir string) (string, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if isDir(filepath.Join(d, DirName)) {
			return filepath.Join(d, DirName), true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// Root returns the directory that holds the project's .assay/ directory,
// or, for a private project, the top of the worktree it was opened from.
func (p *Project) Root() string { return p.root }

// Dir returns the project directory: .assay/ or the private one.
func (p *Project) Dir() string { return p.dir }

// Private says whether the project is a private one, kept in the repo's git
// directory rather than in .assay/.
func (p *Project) Private() bool { return filepath.Base(p.dir) != DirName }

// Select gives the ids of the flows that selectors and tags pick, sorted.
// A selector is a flow id ("checkout/pay"), the path of a flow file or of a
// directory under .assay/flows/ (relative to the working directory), or a
// glob over ids where * matches within one path segment and ** any number
// of them ("checkout/*", "**"). No selectors means every flow. Tags, if
// given, keep only the flows tagged with any of them. A flow whose header
// cannot be read cannot be ruled out, so tags keep it too, and Select
// gives the problems that keep its header from being read; a run reports
// them in pre-flight. Select returns a usage error if a selector matches
// no flow, or nothing is left; a project without flows selects nothing
// without error when given no selectors or tags.
func (p *Project) Select(selectors, tags []string) ([]string, Problems, error) {
	all, err := p.flowIDs()
	if err != nil {
		return nil, nil, err
	}
	ids := all
	if len(selectors) > 0 {
		picked := map[string]bool{}
		for _, sel := range selectors {
			matched, err := p.match(sel, all)
			if err != nil {
				return nil, nil, err
			}
			for _, id := range matched {
				picked[id] = true
			}
		}
		ids = slices.Sorted(maps.Keys(picked))
	}
	var problems Problems
	if len(tags) > 0 {
		candidates := ids
		ids = nil
		for _, id := range candidates {
			flowTags, found, err := flow.ReadTags(p.layout(), p.flowPath(id))
			if err != nil {
				return nil, nil, err
			}
			if found != nil || slices.ContainsFunc(flowTags, func(t string) bool { return slices.Contains(tags, t) }) {
				ids = append(ids, id)
			}
			problems = append(problems, found...)
		}
		if len(ids) == 0 {
			return nil, nil, fmt.Errorf("%w the selection with tag %s", ErrEmptySelection, strings.Join(tags, " or "))
		}
	}
	return ids, problems, nil
}

// match gives the flows among all that one selector picks.
func (p *Project) match(sel string, all []string) ([]string, error) {
	if abs, err := filepath.Abs(sel); err == nil && exists(abs) {
		if rel, err := filepath.Rel(p.flowsDir(), abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			rel = filepath.ToSlash(rel)
			var out []string
			for _, id := range all {
				if rel == "." || id+".star" == rel || strings.HasPrefix(id, rel+"/") {
					out = append(out, id)
				}
			}
			if len(out) == 0 {
				return nil, fmt.Errorf("%w %s: it holds no flow", ErrEmptySelection, sel)
			}
			return out, nil
		}
	}
	if !strings.ContainsAny(sel, "*?[") {
		if !slices.Contains(all, sel) {
			return nil, fmt.Errorf("%w %q; give a flow id, the path of a flow file, or a glob such as \"checkout/*\"", ErrUnknownFlow, sel)
		}
		return []string{sel}, nil
	}
	var out []string
	for _, id := range all {
		ok, err := globMatch(strings.Split(sel, "/"), strings.Split(id, "/"))
		if err != nil {
			return nil, fmt.Errorf("%w: bad selector %q: %v", ErrUsage, sel, err)
		}
		if ok {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w %q", ErrEmptySelection, sel)
	}
	return out, nil
}

// globMatch matches the segments of a flow id against those of a glob, in
// which ** matches any number of segments and other segments are matched
// by path.Match.
func globMatch(glob, id []string) (bool, error) {
	if len(glob) == 0 {
		return len(id) == 0, nil
	}
	if glob[0] == "**" {
		for i := 0; i <= len(id); i++ {
			if ok, err := globMatch(glob[1:], id[i:]); ok || err != nil {
				return ok, err
			}
		}
		return false, nil
	}
	if len(id) == 0 {
		return false, nil
	}
	ok, err := path.Match(glob[0], id[0])
	if !ok || err != nil {
		return false, err
	}
	return globMatch(glob[1:], id[1:])
}

// RunOptions configures a run.
type RunOptions struct {
	// Env is the environment to run against. Empty means the ASSAY_ENV
	// variable, then defaults.environment from the config.
	Env string
	// Flows are the ids of the flows to run, e.g. "orders/refund_paid".
	// Empty means every flow.
	Flows []string
	// RunID, if set, replays an earlier run: the run takes this identity,
	// so its flows mint the same uids and make the same random choices.
	// Run refuses an id whose run directory already exists. Empty means a
	// new identity.
	RunID string
	// Timeout, if set, bounds the whole run. When it fires, the flow
	// running ends with error, its cleanups still run, the flows after it
	// are skipped, and the run ends aborted. Cancelling the context given
	// to Run does the same, with reason "interrupted".
	Timeout time.Duration
	// FlowTimeout bounds each flow whose header sets no timeout. Zero or
	// less means defaults.timeouts.flow from the config, then
	// DefaultFlowTimeout. A flow's header timeout overrides it.
	FlowTimeout time.Duration
	// OnEvent, if set, observes each event right after it is recorded.
	OnEvent func(evidence.Event)
	// Args are the command-line arguments that started the run, if any;
	// run_started records them.
	Args []string
	// Out, if set, is the run directory to record the run in, instead of
	// .assay/runs/<run_id>/; relative paths are taken from the working
	// directory. It must not exist or be empty: a run never overwrites
	// evidence. A run directory refers to nothing outside itself, so it
	// can be moved or uploaded whole.
	Out string
	// RerunOf, if set, makes the run a rerun: a new run, with its own
	// identity, of the flows that ended fail or error in the earlier run
	// it names, by run id under .assay/runs/ or by the path of its run
	// directory. When Env is empty, the run uses that run's environment. The earlier run
	// is only read, so its verdicts never change. It cannot be combined
	// with Flows, and an earlier run without a failed flow is a usage
	// error.
	RerunOf string
}

// DefaultFlowTimeout bounds a flow when neither its header,
// RunOptions.FlowTimeout nor defaults.timeouts.flow does.
const DefaultFlowTimeout = 10 * time.Minute

// RunResult is what a run produced.
type RunResult struct {
	RunID string
	// RerunOf is the id of the earlier run this run reran the failed
	// flows of, if it is a rerun.
	RerunOf string
	// Env is the environment the run ran against.
	Env     string
	Outcome Outcome
	// Reason says why an aborted run was cut short. It is redacted, as
	// the run_finished event holds it.
	Reason string
	Flows  []FlowVerdict
	// Findings are what the run surfaced for a human to act on, such as
	// cleanups that failed. They never change a verdict or the exit code.
	// Their messages are redacted, as their finding events hold them.
	Findings []Finding
	// RunDir is the run directory holding the evidence.
	RunDir string
	// Problems are what pre-flight found, also those that do not block
	// the run. When any blocks it, Outcome is preflight_failed.
	Problems Problems
}

// FlowVerdict is one flow's verdict. Reason explains any verdict but pass,
// and Kind says who can fix an error. Reason is redacted, as the flow's
// flow_finished event holds it: no secret or registered value is in it.
type FlowVerdict struct {
	ID      string
	Verdict Verdict
	Reason  string
	Kind    ErrorKind
}

// Finding is something a run surfaced for a human to act on that is not a
// verdict: a cleanup of flow Flow that failed or did not run. Defer and
// Cleanup are the seqs of the defer_registered and cleanup_finished
// events it cites; Leftovers are the uids the flow minted that appear in
// the cleanup's arguments, the data it may have left behind. Message is
// redacted, as the finding event holds it.
type Finding struct {
	Flow      string
	Message   string
	Defer     int64
	Cleanup   int64
	Leftovers []string
}

// Run runs the selected flows sequentially, each in isolation, against the
// selected environment, and records the run's evidence. Before any flow
// starts, pre-flight checks the config, the environment, the flows and
// the reachability of the surfaces they use, and records every problem it
// finds as a preflight_problem event; if any blocks the run, no flow runs:
// the run ends preflight_failed with every flow skipped. However the run
// ends, it renders report.md and junit.xml from its evidence. A flow that uses
// a surface the environment does not bind is skipped. Run returns an
// error, and records nothing, for a usage error: a flow that does not
// exist, or an invalid or already recorded opts.RunID. When writing the
// evidence or a report fails, it returns the error with the result.
func (p *Project) Run(ctx context.Context, opts RunOptions) (*RunResult, error) {
	var err error
	out := ""
	if opts.Out != "" {
		abs, err := filepath.Abs(opts.Out)
		if err != nil {
			return nil, err
		}
		if err := checkRunDirFree(abs); err != nil {
			return nil, err
		}
		out = abs
	}
	if opts.RunID != "" {
		if err := p.checkReplay(opts.RunID, out == ""); err != nil {
			return nil, err
		}
	}
	selected, rerunOf := opts.Flows, ""
	if opts.RerunOf != "" {
		var earlierEnv string
		if rerunOf, earlierEnv, selected, err = p.failedFlows(opts); err != nil {
			return nil, err
		}
		if opts.Env == "" {
			opts.Env = earlierEnv
		}
	}
	ids, all, err := p.resolve(selected)
	if err != nil {
		return nil, err
	}
	// The repo's state is read before the run directory exists, which
	// would otherwise make a repo that does not ignore it dirty.
	gitState := gitState(p.root)
	runID, runDir, err := p.newRunDir(opts.RunID, out)
	if err != nil {
		return nil, err
	}
	rec, err := record.Create(runDir, redact.New(p.cfg.RedactHeaders, p.cfg.RedactKeys), opts.OnEvent)
	if err != nil {
		return nil, err
	}

	runStart := time.Now()
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, opts.Timeout, &flow.Timeout{Scope: flow.ScopeRun, Limit: opts.Timeout})
		defer cancel()
	}
	env, envProblem := p.environment(opts.Env)
	rec.Emit(evidence.RunStarted, &evidence.RunStartedData{
		Schema: evidence.SchemaVersion, EngineVersion: engineVersion(), Git: gitState,
		RunID: runID, Env: env, RerunOf: rerunOf, Seed: runID, Args: opts.Args, Flows: ids,
		ConfigFiles: p.cfg.Files, Config: p.cfg.Effective,
		SurfaceTypes: surfaceTypeRecords(p.types), Sources: p.sources(ids),
	})

	pf := p.preflight(ctx, rec, env, envProblem, ids, all)
	defer pf.close()
	// Problems are redacted once, for the evidence and for the caller
	// alike: a failed command's stderr may hold a secret.
	pf.problems, _ = rec.Redactor.Value(pf.problems).(Problems)
	for _, pr := range pf.problems {
		rec.Emit(evidence.PreflightProblem, &pr)
	}

	res := &RunResult{RunID: runID, RerunOf: rerunOf, Env: env, Outcome: OutcomeCompleted, RunDir: runDir, Problems: pf.problems}
	if pf.problems.Blocking() {
		res.Outcome = OutcomePreflightFailed
		for _, id := range ids {
			res.Flows = append(res.Flows, FlowVerdict{ID: id, Verdict: VerdictSkipped, Reason: preflightReason})
		}
		return p.finish(rec, runStart, res)
	}
	// A run cut short during pre-flight runs no flow: what pre-flight
	// could not finish says nothing about the environment.
	if ctx.Err() != nil {
		res.Outcome, res.Reason = OutcomeAborted, flow.StopReason(ctx)
	}
	for _, f := range pf.flows {
		rec.Flow = f.ID
		flowStart := time.Now()
		seed := flow.Seed(runID, f.ID)
		rec.Emit(evidence.FlowStarted, &evidence.FlowStartedData{Description: f.Description, Seed: hex.EncodeToString(seed[:])})
		v := FlowVerdict{ID: f.ID}
		if res.Outcome == OutcomeAborted {
			v.Verdict, v.Reason = VerdictSkipped, "run aborted: "+res.Reason
		} else if surfaces, secrets, skipped := pf.forFlow(f); skipped != nil {
			v = *skipped
		} else {
			limit := f.Timeout
			if limit == 0 {
				limit = opts.FlowTimeout
			}
			if limit <= 0 {
				limit = p.cfg.FlowTimeout
			}
			if limit <= 0 {
				limit = DefaultFlowTimeout
			}
			flowCtx, cancel := context.WithTimeoutCause(ctx, limit, &flow.Timeout{Scope: flow.ScopeFlow, Limit: limit})
			r := f.Run(flowCtx, rec, runID, surfaces, secrets)
			cancel()
			v.Verdict, v.Reason, v.Kind = r.Verdict, r.Reason, r.Kind
			for _, fd := range r.Findings {
				res.Findings = append(res.Findings, Finding{Flow: f.ID, Message: fd.Message, Defer: fd.Defer, Cleanup: fd.Cleanup, Leftovers: fd.Leftovers})
			}
		}
		// The caller prints the reason, so it holds what the evidence does;
		// a reason the flow gave is redacted already, and stays as it is.
		v.Reason = rec.Redactor.String(v.Reason)
		rec.Finish(evidence.FlowFinished, flowStart, &evidence.FlowFinishedData{Verdict: v.Verdict, Reason: v.Reason, Kind: v.Kind})
		rec.Flow = ""
		rec.Sync()
		res.Flows = append(res.Flows, v)
		// A run whose context ended while a flow ran was cut short: the
		// flows after it do not run.
		if res.Outcome != OutcomeAborted && ctx.Err() != nil {
			res.Outcome, res.Reason = OutcomeAborted, flow.StopReason(ctx)
		}
	}
	return p.finish(rec, runStart, res)
}

// preflightReason is the reason of every flow a failed pre-flight skips.
const preflightReason = "preflight"

// finish records how the run ended and closes its evidence.
func (p *Project) finish(rec *record.Recorder, runStart time.Time, res *RunResult) (*RunResult, error) {
	res.Reason = rec.Redactor.String(res.Reason)
	rec.Finish(evidence.RunFinished, runStart, &evidence.RunFinishedData{Outcome: res.Outcome, Reason: res.Reason, Redactions: rec.Redactor.Counts()})
	rec.Sync()
	if err := rec.Close(); err != nil {
		return res, fmt.Errorf("writing evidence: %w", err)
	}
	// Each report is written whether or not another could be.
	var errs []error
	for _, f := range formats {
		if err := p.render(res.RunDir, f); err != nil {
			errs = append(errs, fmt.Errorf("writing %s: %w", f.File(), err))
		}
	}
	return res, errors.Join(errs...)
}

// fallbackEnvironment gives the environment a run picks when it is given
// none, ASSAY_ENV then defaults.environment, and which of the two named it.
// Both are empty when neither is set. It does not look the environment up.
func (p *Project) fallbackEnvironment() (env, source string) {
	if env := os.Getenv(EnvVar); env != "" {
		return env, EnvVar
	}
	if env := p.cfg.DefaultEnvironment; env != "" {
		return env, "defaults.environment"
	}
	return "", ""
}

// environment picks the run's environment: opt, then ASSAY_ENV, then
// defaults.environment. A config without environments needs none. When
// no known environment is picked, it gives the problem instead, and the
// environment is empty.
func (p *Project) environment(opt string) (string, *Problem) {
	env := opt
	if env == "" {
		env, _ = p.fallbackEnvironment()
	}
	known := strings.Join(slices.Sorted(maps.Keys(p.cfg.Environments)), ", ")
	if env == "" {
		if len(p.cfg.Environments) == 0 {
			return "", nil
		}
		pr := problem.New(problem.NoEnvironment, p.configFile(), syntax.Position{},
			"no environment is selected", fmt.Sprintf("pass --env, set %s or set defaults.environment; environments are %s", EnvVar, known))
		return "", &pr
	}
	if _, ok := p.cfg.Environments[env]; !ok {
		hint := "add it under environments: in " + p.configFile() + "; no environment is configured yet"
		if known != "" {
			hint = "environments are " + known
		}
		pr := problem.New(problem.UnknownEnvironment, p.configFile(), syntax.Position{},
			fmt.Sprintf("there is no environment %q", env), hint)
		return "", &pr
	}
	return env, nil
}

// resolve gives the ids of the selected flows, without repeats, or of
// every flow when none is selected, and the ids of every flow. A selected
// flow that does not exist is a usage error.
func (p *Project) resolve(selected []string) (ids, all []string, err error) {
	all, err = p.flowIDs()
	if err != nil {
		return nil, nil, err
	}
	if len(selected) == 0 {
		return all, all, nil
	}
	known := make(map[string]bool, len(all))
	for _, id := range all {
		known[id] = true
	}
	seen := map[string]bool{}
	for _, id := range selected {
		if !known[id] {
			return nil, nil, fmt.Errorf("%w: %s", ErrUnknownFlow, id)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, all, nil
}

// checkFlows loads the flows ids, among all the project's flows, and
// gives every problem the static check finds in them, checking them
// against env too when it is set. Only flows without blocking problems
// are returned, but used names the declared surfaces and secrets of every
// flow that parses, blocked or not, once each in the order they are first
// used, except those of a flow bound to be skipped in env, which needs
// none of them.
func (p *Project) checkFlows(ids, all []string, env string) (flows []*flow.Flow, used flow.Uses, problems Problems, err error) {
	surfaces := flow.Surfaces{
		Type: func(name string) *surface.Type {
			s, ok := p.cfg.Surfaces[name]
			if !ok || name == dataSurface {
				return nil
			}
			return s.Type
		},
		Secret: func(name string) bool { return p.cfg.Secrets[name] != nil },
	}
	if env != "" {
		if bindings, ok := p.cfg.Environments[env]; ok {
			surfaces.Env = &flow.Env{
				Name: env,
				Binding: func(name string) (any, bool) {
					b, ok := bindings[name]
					if !ok {
						return nil, false
					}
					return b.Config, true
				},
				Secret: func(name string) bool {
					_, set := p.cfg.SecretValue(env, name)
					return set
				},
			}
		} else {
			hint := "add it under environments: in " + p.configFile() + "; no environment is configured yet"
			if len(p.cfg.Environments) > 0 {
				hint = "environments are " + strings.Join(slices.Sorted(maps.Keys(p.cfg.Environments)), ", ")
			}
			problems = append(problems, problem.New(problem.UnknownEnvironment, p.configFile(), syntax.Position{},
				fmt.Sprintf("there is no environment %q", env), hint))
		}
	}
	for _, id := range ids {
		f, declared, found, err := flow.Load(id, p.layout(), p.flowPath(id), surfaces)
		if err != nil {
			return nil, flow.Uses{}, nil, err
		}
		// A helper several flows load is checked once per flow, and its
		// problems are reported once.
		for _, pr := range found {
			if !slices.Contains(problems, pr) {
				problems = append(problems, pr)
			}
		}
		if f != nil {
			flows = append(flows, f)
		}
		if p.skipReason(env, declared) != "" {
			continue
		}
		for _, name := range declared.Surfaces {
			if !slices.Contains(used.Surfaces, name) {
				used.Surfaces = append(used.Surfaces, name)
			}
		}
		for _, name := range declared.Secrets {
			if !slices.Contains(used.Secrets, name) {
				used.Secrets = append(used.Secrets, name)
			}
		}
	}
	problems = append(problems, p.flowcodeCollisions(all, ids)...)
	return flows, used, problems, nil
}

// configProblems gives the problems in the config file, including a
// surface with the reserved name.
func (p *Project) configProblems() Problems {
	problems := slices.Clone(p.cfgProblems)
	if _, ok := p.cfg.Surfaces[dataSurface]; ok {
		problems = append(problems, problem.New(problem.DataSurface, p.configFile(), syntax.Position{},
			fmt.Sprintf("a surface is named %q, but verify's data parameter is reserved for what setup returns", dataSurface),
			"rename the surface under surfaces: and in every environment"))
	}
	if _, ok := p.cfg.Surfaces[secretsKey]; ok {
		problems = append(problems, problem.New(problem.SecretsSurface, p.configFile(), syntax.Position{},
			fmt.Sprintf("a surface is named %q, but an environment's %s: key holds the secrets it sets", secretsKey, secretsKey),
			"rename the surface under surfaces: and in every environment"))
	}
	return problems
}

// dataSurface and secretsKey are the reserved names no surface may have.
const (
	dataSurface = "data"
	secretsKey  = "secrets"
)

func (p *Project) configFile() string {
	return p.layout().Label(filepath.Join(p.dir, config.FileName))
}

// layout gives where the project's files are, for the flow package.
func (p *Project) layout() flow.Layout { return flow.Layout{Root: p.root, Dir: p.dir} }

// flowcodeCollisions gives a problem for each flow among ids whose
// flowcode another flow among all shares, so that the uids it mints would
// not map back to one flow.
func (p *Project) flowcodeCollisions(all, ids []string) Problems {
	byCode := map[string][]string{}
	for _, id := range all {
		code := flow.Flowcode(id)
		byCode[code] = append(byCode[code], id)
	}
	var out Problems
	for _, id := range ids {
		code := flow.Flowcode(id)
		for _, other := range byCode[code] {
			if other == id {
				continue
			}
			file := p.layout().Label(p.flowPath(id))
			out = append(out, problem.New(problem.FlowcodeCollision, file, syntax.Position{},
				fmt.Sprintf("flows %s and %s share flowcode %s, so a leftover uid would not say which flow made it", id, other, code),
				"rename one of the flow files"))
		}
	}
	return out
}

func (p *Project) flowsDir() string { return filepath.Join(p.dir, "flows") }

func (p *Project) flowPath(id string) string {
	return filepath.Join(p.flowsDir(), filepath.FromSlash(id)+".star")
}

// flowIDs lists every flow under flows/, sorted. A flow's id is its path
// under flows/ without ".star".
func (p *Project) flowIDs() ([]string, error) {
	var ids []string
	err := filepath.WalkDir(p.flowsDir(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == p.flowsDir() {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".star") {
			return nil
		}
		rel, err := filepath.Rel(p.flowsDir(), path)
		if err != nil {
			return err
		}
		ids = append(ids, strings.TrimSuffix(filepath.ToSlash(rel), ".star"))
		return nil
	})
	slices.Sort(ids)
	return ids, err
}

// checkReplay checks that a run can replay id: it is a run id and, when
// inRuns says the run goes under runs/, no run with it is recorded there.
func (p *Project) checkReplay(id string, inRuns bool) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("%w %q: want YYYYMMDD-HHMMSS-xxxx (UTC start time, 4 lowercase base36 chars)", ErrInvalidRunID, id)
	}
	if _, err := time.Parse(runIDTime, id[:len(runIDTime)]); err != nil {
		return fmt.Errorf("%w %q: %s is not a date and time", ErrInvalidRunID, id, id[:len(runIDTime)])
	}
	if dir := p.runDir(id); inRuns && exists(dir) {
		return fmt.Errorf("%w: %s", ErrRunExists, dir)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (p *Project) runDir(id string) string { return filepath.Join(p.dir, "runs", id) }

// checkRunDirFree checks that a run can be recorded in dir: it does not exist, or
// is an empty directory.
func checkRunDirFree(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: --out %s: %v", ErrUsage, dir, err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("%w: %s is not empty", ErrRunExists, dir)
	}
	return nil
}

// newRunDir creates the run directory for the run id replay, or for a
// fresh run id when replay is empty, and returns the id. The directory is
// out when set, or runs/<id>/.
func (p *Project) newRunDir(replay, out string) (id, dir string, err error) {
	if out != "" {
		id = cmp.Or(replay, newRunID())
		if err := os.MkdirAll(out, 0o755); err != nil {
			return "", "", err
		}
		// The directory may have filled since Run checked it.
		return id, out, checkRunDirFree(out)
	}
	runs := filepath.Join(p.dir, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return "", "", err
	}
	if replay != "" {
		dir = p.runDir(replay)
		err = os.Mkdir(dir, 0o755)
		if errors.Is(err, fs.ErrExist) {
			return "", "", fmt.Errorf("%w: %s", ErrRunExists, dir)
		}
		return replay, dir, err
	}
	for {
		id = newRunID()
		dir = p.runDir(id)
		err = os.Mkdir(dir, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return id, dir, err
	}
}

// newRunID gives a run id for a run starting now.
func newRunID() string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	suffix := make([]byte, 4)
	for i := range suffix {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		suffix[i] = alphabet[n.Int64()]
	}
	return time.Now().UTC().Format(runIDTime) + "-" + string(suffix)
}
