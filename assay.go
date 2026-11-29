// Package assay runs reproducible QA flows. Open a project, then Run its
// flows; each run writes its evidence to .assay/runs/<run_id>/.
package assay

import (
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
	OutcomeCompleted = evidence.OutcomeCompleted
	OutcomeAborted   = evidence.OutcomeAborted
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

// ErrNoEnvironment is returned by Run when no environment is selected: not
// by RunOptions.Env, ASSAY_ENV or defaults.environment.
var ErrNoEnvironment = errors.New("no environment selected")

// ErrUnknownEnvironment is returned by Run when the selected environment is
// not in the config.
var ErrUnknownEnvironment = errors.New("unknown environment")

// builtinTypes are the surface types every project has.
var builtinTypes = []*surface.Type{&terminal.Type, &http.Type, &sql.Type}

// ErrNoProject is returned by Open when no .assay/ directory is found.
var ErrNoProject = errors.New("no " + DirName + " directory found")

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
// already recorded; a replay never overwrites evidence. It is a usage
// error.
var ErrRunExists = fmt.Errorf("%w: run already exists", ErrUsage)

// runIDPattern is the run id format, YYYYMMDD-HHMMSS-xxxx: the UTC start
// time and 4 random base36 chars, so that run ids sort by time and are safe
// inside names.
var runIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-z]{4}$`)

// runIDTime is the layout of the start time a run id begins with.
const runIDTime = "20060102-150405"

// Project is an assay project: a repo with a valid .assay/ directory.
type Project struct {
	root string // the directory that holds .assay/
	dir  string // .assay/ itself
	cfg  *config.Config
}

// Open finds the .assay/ directory in dir or its nearest ancestor that has
// one, as git does, and loads its config.
func Open(dir string) (*Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for d := abs; ; d = filepath.Dir(d) {
		if info, err := os.Stat(filepath.Join(d, DirName)); err == nil && info.IsDir() {
			cfg, err := config.Load(filepath.Join(d, DirName), builtinTypes)
			if err != nil {
				return nil, err
			}
			return &Project{root: d, dir: filepath.Join(d, DirName), cfg: cfg}, nil
		}
		if filepath.Dir(d) == d {
			return nil, fmt.Errorf("%w in %s or any parent directory", ErrNoProject, abs)
		}
	}
}

// Root returns the directory that holds the project's .assay/ directory.
func (p *Project) Root() string { return p.root }

// Select gives the ids of the flows that selectors and tags pick, sorted.
// A selector is a flow id ("checkout/pay"), the path of a flow file or of a
// directory under .assay/flows/ (relative to the working directory), or a
// glob over ids where * matches within one path segment and ** any number
// of them ("checkout/*", "**"). No selectors means every flow. Tags, if
// given, keep only the flows tagged with any of them. Select returns a
// usage error if a selector matches no flow, or nothing is left; a project
// without flows selects nothing without error when given no selectors or
// tags.
func (p *Project) Select(selectors, tags []string) ([]string, error) {
	all, err := p.flowIDs()
	if err != nil {
		return nil, err
	}
	ids := all
	if len(selectors) > 0 {
		picked := map[string]bool{}
		for _, sel := range selectors {
			matched, err := p.match(sel, all)
			if err != nil {
				return nil, err
			}
			for _, id := range matched {
				picked[id] = true
			}
		}
		ids = slices.Sorted(maps.Keys(picked))
	}
	if len(tags) > 0 {
		flows, err := p.load(ids)
		if err != nil {
			return nil, err
		}
		ids = nil
		for _, f := range flows {
			if slices.ContainsFunc(f.Tags, func(t string) bool { return slices.Contains(tags, t) }) {
				ids = append(ids, f.ID)
			}
		}
		if len(ids) == 0 {
			return nil, fmt.Errorf("%w the selection with tag %s", ErrEmptySelection, strings.Join(tags, " or "))
		}
	}
	return ids, nil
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
	// less means DefaultFlowTimeout. A flow's header timeout overrides it.
	FlowTimeout time.Duration
	// OnEvent, if set, observes each event right after it is recorded.
	OnEvent func(evidence.Event)
}

// DefaultFlowTimeout bounds a flow when neither its header nor
// RunOptions.FlowTimeout does.
const DefaultFlowTimeout = 10 * time.Minute

// RunResult is what a run produced.
type RunResult struct {
	RunID string
	// Env is the environment the run ran against.
	Env     string
	Outcome Outcome
	// Reason says why an aborted run was cut short.
	Reason string
	Flows  []FlowVerdict
	// Findings are what the run surfaced for a human to act on, such as
	// cleanups that failed. They never change a verdict or the exit code.
	Findings []Finding
	// RunDir is the run directory holding the evidence.
	RunDir string
}

// FlowVerdict is one flow's verdict. Reason explains any verdict but pass,
// and Kind says who can fix an error.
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
// the cleanup's arguments, the data it may have left behind.
type Finding struct {
	Flow      string
	Message   string
	Defer     int64
	Cleanup   int64
	Leftovers []string
}

// Run runs the selected flows sequentially, each in isolation, against the
// selected environment, and records the run's evidence. A flow that uses a
// surface the environment does not bind is skipped. Run returns an error,
// and runs nothing, if a flow does not exist or cannot be loaded, if no
// known environment is selected, or if opts.RunID is invalid or already
// recorded.
func (p *Project) Run(ctx context.Context, opts RunOptions) (*RunResult, error) {
	if opts.RunID != "" {
		if err := p.checkReplay(opts.RunID); err != nil {
			return nil, err
		}
	}
	flows, err := p.load(opts.Flows)
	if err != nil {
		return nil, err
	}
	env, err := p.environment(opts.Env)
	if err != nil {
		return nil, err
	}
	runID, runDir, err := p.newRunDir(opts.RunID)
	if err != nil {
		return nil, err
	}
	rec, err := record.Create(runDir, opts.OnEvent)
	if err != nil {
		return nil, err
	}

	runStart := time.Now()
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, opts.Timeout, &flow.Timeout{Scope: flow.ScopeRun, Limit: opts.Timeout})
		defer cancel()
	}
	ids := make([]string, len(flows))
	for i, f := range flows {
		ids[i] = f.ID
	}
	rec.Emit(evidence.RunStarted, &evidence.RunStartedData{Schema: evidence.SchemaVersion, RunID: runID, Env: env, Flows: ids})

	opened := p.openSurfaces(ctx, env, flows)
	defer opened.close()

	res := &RunResult{RunID: runID, Env: env, Outcome: OutcomeCompleted, RunDir: runDir}
	// A run cut short while its surfaces were opening runs no flow: their
	// failure to open says nothing about the environment.
	if ctx.Err() != nil {
		res.Outcome, res.Reason = OutcomeAborted, flow.StopReason(ctx)
	}
	for _, f := range flows {
		rec.Flow = f.ID
		flowStart := time.Now()
		seed := flow.Seed(runID, f.ID)
		rec.Emit(evidence.FlowStarted, &evidence.FlowStartedData{Description: f.Description, Seed: hex.EncodeToString(seed[:])})
		v := FlowVerdict{ID: f.ID}
		if res.Outcome == OutcomeAborted {
			v.Verdict, v.Reason = VerdictSkipped, "run aborted: "+res.Reason
		} else if surfaces, blocked := opened.forFlow(f, env); blocked != nil {
			v = *blocked
		} else {
			limit := f.Timeout
			if limit == 0 {
				limit = opts.FlowTimeout
			}
			if limit <= 0 {
				limit = DefaultFlowTimeout
			}
			flowCtx, cancel := context.WithTimeoutCause(ctx, limit, &flow.Timeout{Scope: flow.ScopeFlow, Limit: limit})
			r := f.Run(flowCtx, rec, runID, surfaces)
			cancel()
			v.Verdict, v.Reason, v.Kind = r.Verdict, r.Reason, r.Kind
			for _, fd := range r.Findings {
				res.Findings = append(res.Findings, Finding{Flow: f.ID, Message: fd.Message, Defer: fd.Defer, Cleanup: fd.Cleanup, Leftovers: fd.Leftovers})
			}
		}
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

	rec.Finish(evidence.RunFinished, runStart, &evidence.RunFinishedData{Outcome: res.Outcome, Reason: res.Reason})
	rec.Sync()
	if err := rec.Close(); err != nil {
		return res, fmt.Errorf("writing evidence: %w", err)
	}
	return res, nil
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
// defaults.environment. A config without environments needs none.
func (p *Project) environment(opt string) (string, error) {
	env := opt
	if env == "" {
		env, _ = p.fallbackEnvironment()
	}
	if env == "" {
		if len(p.cfg.Environments) == 0 {
			return "", nil
		}
		return "", fmt.Errorf("%w: pass --env, set %s or set defaults.environment; environments are %s",
			ErrNoEnvironment, EnvVar, strings.Join(slices.Sorted(maps.Keys(p.cfg.Environments)), ", "))
	}
	if _, ok := p.cfg.Environments[env]; !ok {
		return "", fmt.Errorf("%w %q; environments are %s",
			ErrUnknownEnvironment, env, strings.Join(slices.Sorted(maps.Keys(p.cfg.Environments)), ", "))
	}
	return env, nil
}

// openedSurfaces are the surfaces opened for a run, and why any could not
// be opened.
type openedSurfaces struct {
	surfaces map[string]*flow.Surface
	failed   map[string]string
}

// openSurfaces opens, for the run, every surface the flows use that env
// binds.
func (p *Project) openSurfaces(ctx context.Context, env string, flows []*flow.Flow) *openedSurfaces {
	o := &openedSurfaces{surfaces: map[string]*flow.Surface{}, failed: map[string]string{}}
	bindings := p.cfg.Environments[env]
	for _, f := range flows {
		for _, name := range f.Surfaces {
			b, bound := bindings[name]
			if !bound || o.surfaces[name] != nil || o.failed[name] != "" {
				continue
			}
			t := b.Surface.Type
			inst, err := t.Open(ctx, surface.Binding{Surface: name, Root: p.root, Config: b.Config})
			if err == nil {
				if err = inst.Ping(ctx); err != nil {
					_ = inst.Close()
				}
			}
			if err != nil {
				o.failed[name] = fmt.Sprintf("surface %q (%s) could not be opened: %v", name, t.Name, err)
				continue
			}
			o.surfaces[name] = &flow.Surface{Name: name, Type: t, Config: b.Config, Instance: inst, Timeout: b.Timeout}
		}
	}
	return o
}

// forFlow gives the surfaces f uses or, when it cannot run, its verdict:
// skipped for an unbound surface, error for one that could not be opened.
func (o *openedSurfaces) forFlow(f *flow.Flow, env string) (map[string]*flow.Surface, *FlowVerdict) {
	out := map[string]*flow.Surface{}
	for _, name := range f.Surfaces {
		if reason := o.failed[name]; reason != "" {
			return nil, &FlowVerdict{ID: f.ID, Verdict: VerdictError, Reason: reason, Kind: KindEnvironment}
		}
		s := o.surfaces[name]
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

func (o *openedSurfaces) close() {
	for _, s := range o.surfaces {
		_ = s.Instance.Close()
	}
}

// load finds the selected flows and loads them all, checking each
// statically. It returns Problems, as the error, when any problem blocks a
// run.
func (p *Project) load(selected []string) ([]*flow.Flow, error) {
	flows, problems, err := p.checkFlows(selected, "")
	if err != nil {
		return nil, err
	}
	if problems.Blocking() {
		return nil, problems
	}
	return flows, nil
}

// checkFlows loads the selected flows, or every flow when none is
// selected, and gives every problem the static check finds in them,
// checking them against env too when it is set. Only flows without
// blocking problems are returned.
func (p *Project) checkFlows(selected []string, env string) ([]*flow.Flow, Problems, error) {
	all, err := p.flowIDs()
	if err != nil {
		return nil, nil, err
	}
	ids := all
	if len(selected) > 0 {
		known := make(map[string]bool, len(all))
		for _, id := range all {
			known[id] = true
		}
		ids = nil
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
	}
	var problems Problems
	if _, ok := p.cfg.Surfaces[dataSurface]; ok {
		problems = append(problems, problem.New(problem.DataSurface, p.configFile(), syntax.Position{},
			fmt.Sprintf("a surface is named %q, but verify's data parameter is reserved for what setup returns", dataSurface),
			"rename the surface under surfaces: and in every environment"))
	}
	surfaces := flow.Surfaces{Type: func(name string) *surface.Type {
		s, ok := p.cfg.Surfaces[name]
		if !ok || name == dataSurface {
			return nil
		}
		return s.Type
	}}
	if env != "" {
		if bindings, ok := p.cfg.Environments[env]; ok {
			surfaces.Env = &flow.Env{Name: env, Binding: func(name string) (any, bool) {
				b, ok := bindings[name]
				if !ok {
					return nil, false
				}
				return b.Config, true
			}}
		} else {
			hint := "add it under environments: in .assay/config.yaml; no environment is configured yet"
			if len(p.cfg.Environments) > 0 {
				hint = "environments are " + strings.Join(slices.Sorted(maps.Keys(p.cfg.Environments)), ", ")
			}
			problems = append(problems, problem.New(problem.UnknownEnvironment, p.configFile(), syntax.Position{},
				fmt.Sprintf("there is no environment %q", env), hint))
		}
	}
	var flows []*flow.Flow
	for _, id := range ids {
		f, found, err := flow.Load(id, p.root, p.flowPath(id), surfaces)
		if err != nil {
			return nil, nil, err
		}
		problems = append(problems, found...)
		if f != nil {
			flows = append(flows, f)
		}
	}
	problems = append(problems, p.flowcodeCollisions(all, ids)...)
	return flows, problems, nil
}

// dataSurface is the reserved name no surface may have.
const dataSurface = "data"

func (p *Project) configFile() string {
	return filepath.ToSlash(filepath.Join(DirName, config.FileName))
}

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
			file := filepath.ToSlash(filepath.Join(DirName, "flows", id+".star"))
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

// checkReplay checks that a run can replay id: it is a run id, and no run
// with it is recorded.
func (p *Project) checkReplay(id string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("%w %q: want YYYYMMDD-HHMMSS-xxxx (UTC start time, 4 lowercase base36 chars)", ErrInvalidRunID, id)
	}
	if _, err := time.Parse(runIDTime, id[:len(runIDTime)]); err != nil {
		return fmt.Errorf("%w %q: %s is not a date and time", ErrInvalidRunID, id, id[:len(runIDTime)])
	}
	if dir := p.runDir(id); exists(dir) {
		return fmt.Errorf("%w: %s", ErrRunExists, dir)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (p *Project) runDir(id string) string { return filepath.Join(p.dir, "runs", id) }

// newRunDir creates the run directory under runs/ for the run id replay,
// or for a fresh run id when replay is empty, and returns the id.
func (p *Project) newRunDir(replay string) (id, dir string, err error) {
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
