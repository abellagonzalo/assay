// Package flow is the Starlark binding: it loads flow files and runs their
// phases, recording what happens through a record.Recorder.
package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/flowdoc"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/internal/record"
	"github.com/abellagonzalo/assay/internal/redact"
	"github.com/abellagonzalo/assay/surface"
)

// maxExecutionSteps bounds the Starlark work one flow may do. It is a backstop against
// runaway computation, not a timeout.
const maxExecutionSteps = 50_000_000

// MaxExecutionSteps is maxExecutionSteps, for the engine reference.
const MaxExecutionSteps = maxExecutionSteps

// fileOptions is the Starlark dialect flows are written in: `set` is on;
// `while`, top-level control flow, global reassignment and recursion are off.
var fileOptions = &syntax.FileOptions{Set: true}

// The phases, as named in evidence.
const (
	setupPhase  = "setup"
	verifyPhase = "verify"
)

// dataParam is the reserved verify parameter that receives what setup
// returned.
const dataParam = "data"

// Flow is a loaded, compiled flow file.
type Flow struct {
	ID   string
	Path string
	// File is Path as problems cite it; see Layout.Label.
	File string
	// layout is where the project's files are, which helper and resource
	// paths resolve against.
	layout      Layout
	Description string
	// Timeout is the flow timeout its header sets, or 0 when it sets none.
	Timeout time.Duration
	// Tags are the tags its header sets, for selection.
	Tags []string
	// Surfaces are the surfaces setup and verify declare, by parameter
	// name, in order of first use.
	Surfaces []string
	// Secrets are the declared secrets it reads with ctx.secret, in order
	// of first use.
	Secrets []string
	// setupParams and verifyParams are each phase's parameters after ctx.
	setupParams, verifyParams []string
	// steps are verify's ctx.step calls with a literal title, in source
	// order.
	steps []stepCall
	// helpers are the helper modules it loads, directly or through others.
	helpers *helperSet
	prog    *starlark.Program
}

// stepCall is a ctx.step call in a flow's source.
type stepCall struct {
	title string
	pos   syntax.Position
}

// Uses are the declared surfaces and secrets a flow uses.
type Uses struct {
	Surfaces, Secrets []string
}

// Load parses and compiles the flow file at path, in the project laid out
// as l, and checks it statically, against the surfaces and secrets config
// declares and, if surfaces.Env is set, an environment's bindings and
// secrets. It collects every problem it finds instead of stopping at the
// first. The flow is nil when any problem blocks it from running. The
// uses it gives are the declared surfaces the flow's phases take and the
// declared secrets it reads, even when the flow is blocked, so a run can
// still check they resolve and are reachable; there are none for a flow
// that does not parse. The error is for a file that cannot be read.
func Load(id string, l Layout, path string, surfaces Surfaces) (*Flow, Uses, []evidence.ProblemData, error) {
	file := l.Label(path)
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, Uses{}, nil, err
	}
	// Positions print as problems cite files.
	tree, err := fileOptions.Parse(file, src, 0)
	if err != nil {
		return nil, Uses{}, parseProblems(file, src, err), nil
	}
	c := &checker{file: file}
	// The header is evaluated on its own copy of the syntax tree, because
	// compiling the program resolves the tree it is given.
	hf, err := fileOptions.Parse(file, src, 0)
	if err != nil {
		return nil, Uses{}, nil, err
	}
	h := c.readHeader(hf)
	desc, lit := docstring(tree)
	if lit == nil {
		c.add(problem.MissingDocstring, syntax.MakePosition(&file, 1, 1),
			fmt.Sprintf("flow %s has no module docstring", id),
			`start the file with a """…""" string that describes what the flow checks`)
	} else {
		c.checkDocSections(lit)
	}
	c.checkFunctions(tree)
	setup := c.phaseParams(tree, setupPhase)
	verify := c.phaseParams(tree, verifyPhase)
	var declared []param
	seen := map[string]bool{}
	for _, params := range [][]param{setup, verify} {
		for _, p := range params {
			if p.name == dataParam || seen[p.name] {
				continue
			}
			seen[p.name] = true
			if surfaces.Type(p.name) != nil {
				declared = append(declared, p)
			} else {
				c.add(problem.UndeclaredSurface, p.pos,
					fmt.Sprintf("phase parameter %q names no surface declared in config", p.name),
					"declare it under surfaces: in config.yaml, or use one of the declared surfaces")
			}
		}
	}
	c.checkResources(l, tree)
	loader := newHelperLoader(l)
	loader.checkLoads(c, tree)
	secretDeclared := surfaces.Secret
	if secretDeclared == nil {
		secretDeclared = func(string) bool { return false }
	}
	c.checkCtxLiterals(tree, secretDeclared)
	prims := c.checkSchemas(tree, surfaces.Type, loader.set)
	if surfaces.Env != nil {
		c.checkEnv(surfaces.Env, declared, prims)
	}
	c.checkRecursion(tree)
	c.lint(tree)
	prog, err := starlark.FileProgram(tree, predeclared.Has)
	if err != nil {
		c.resolveProblems(err)
	}
	uses := Uses{Surfaces: names(declared), Secrets: names(c.secrets)}
	if c.blocking() {
		return nil, uses, c.problems, nil
	}
	return &Flow{ID: id, Path: path, File: file, layout: l, Description: desc, Timeout: h.timeout, Tags: h.tags, Surfaces: uses.Surfaces, Secrets: uses.Secrets,
		setupParams: names(setup), verifyParams: names(verify), steps: stepCalls(tree, verifyPhase), helpers: loader.set, prog: prog}, uses, c.problems, nil
}

// stepCalls finds the ctx.step calls with a literal title in a phase's
// body, in source order.
func stepCalls(f *syntax.File, phase string) []stepCall {
	var out []stepCall
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || def.Name.Name != phase || len(def.Params) == 0 {
			continue
		}
		ctx, ok := def.Params[0].(*syntax.Ident)
		if !ok {
			continue
		}
		for _, body := range def.Body {
			syntax.Walk(body, func(n syntax.Node) bool {
				call, ok := n.(*syntax.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				dot, ok := call.Fn.(*syntax.DotExpr)
				if !ok || dot.Name.Name != "step" {
					return true
				}
				if x, ok := dot.X.(*syntax.Ident); !ok || x.Name != ctx.Name {
					return true
				}
				if lit, ok := call.Args[0].(*syntax.Literal); ok && lit.Token == syntax.STRING {
					out = append(out, stepCall{title: lit.Value.(string), pos: call.Lparen})
				}
				return true
			})
		}
	}
	return out
}

// param is a phase parameter after ctx.
type param struct {
	name string
	pos  syntax.Position
}

func names(params []param) []string {
	out := make([]string, len(params))
	for i, p := range params {
		out[i] = p.name
	}
	return out
}

// phaseParams reads a phase's parameters after ctx: the surfaces it uses
// and, in verify, the reserved data parameter. They must be plain names;
// only verify may take data. It gives nil when the file has no such phase.
func (c *checker) phaseParams(f *syntax.File, phase string) []param {
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || def.Name.Name != phase {
			continue
		}
		usage := fmt.Sprintf("write def %s(ctx, <surfaces…>)", phase)
		if phase == verifyPhase {
			usage = "write def verify(ctx, <surfaces…>, data), with data only if setup returns something"
		}
		if len(def.Params) == 0 {
			c.add(problem.BadPhaseParams, def.Def, fmt.Sprintf("%s must take ctx as its first parameter", phase), usage)
			return nil
		}
		var params []param
		seen := map[string]bool{}
		for i, p := range def.Params {
			id, ok := p.(*syntax.Ident)
			if !ok {
				start, _ := p.Span()
				c.add(problem.BadPhaseParams, start,
					fmt.Sprintf("%s parameters must be plain names (ctx, then the surfaces it uses), without defaults, * or **", phase), usage)
				continue
			}
			if seen[id.Name] {
				c.add(problem.BadPhaseParams, id.NamePos, fmt.Sprintf("%s takes %s twice", phase, id.Name), usage)
				continue
			}
			seen[id.Name] = true
			if i == 0 {
				continue
			}
			if id.Name == dataParam && phase != verifyPhase {
				c.add(problem.DataInSetup, id.NamePos,
					fmt.Sprintf("%q is reserved for what setup returns; only verify can take it", dataParam),
					"remove data from setup's parameters and return what verify needs")
				continue
			}
			params = append(params, param{id.Name, id.NamePos})
		}
		return params
	}
	return nil
}

// docstring returns the module docstring, trimmed, and its literal: a
// string literal as the file's first statement. The literal is nil when
// there is none or it is blank.
func docstring(f *syntax.File) (string, *syntax.Literal) {
	if len(f.Stmts) == 0 {
		return "", nil
	}
	stmt, ok := f.Stmts[0].(*syntax.ExprStmt)
	if !ok {
		return "", nil
	}
	lit, ok := stmt.X.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return "", nil
	}
	s := strings.TrimSpace(lit.Value.(string))
	if s == "" {
		return "", nil
	}
	return s, lit
}

// checkDocSections warns of each paragraph of the module docstring that
// opens with a heading other than the sections flowdoc knows.
func (c *checker) checkDocSections(lit *syntax.Literal) {
	_, unknown := flowdoc.Parse(lit.Value.(string))
	for _, u := range unknown {
		c.add(problem.UnknownDocSection, syntax.MakePosition(&c.file, lit.TokenPos.Line+int32(u.Line), int32(u.Col)),
			fmt.Sprintf("the docstring's paragraph headed %q is not a section", u.Heading+":"),
			"the sections are "+strings.Join(flowdoc.Headings, ", ")+", each a line Heading: then text, a paragraph or - items; reword the paragraph so it does not open with Word:, or use one of them")
	}
}

// Result is how a flow's run ended: its verdict and, unless it passed, the
// reason and the error kind, plus the findings its cleanups left, which
// never change the verdict. The reason and each finding's message are
// redacted.
type Result struct {
	Verdict  evidence.Verdict
	Reason   string
	Kind     evidence.ErrorKind
	Findings []evidence.FindingData
}

// Run executes the flow, recording its phases, steps, calls and
// expectations, then runs its cleanups whatever the verdict. surfaces
// holds an opened surface for each name in fl.Surfaces, and secrets the
// value of each secret in fl.Secrets. The flow's uids and random choices
// derive from runID.
func (fl *Flow) Run(ctx context.Context, rec *record.Recorder, runID string, surfaces map[string]*Surface, secrets map[string]string) Result {
	st := &state{ctx: ctx, rec: rec, layout: fl.layout, file: fl.File, identity: newIdentity(runID, fl.ID), secrets: secrets, modules: map[string]starlark.StringDict{}}
	// A call's redact= keys extend the Recorder's Redactor for the rest of
	// the flow, cleanups included; the next flow starts with the run's.
	runRedactor := rec.Redactor
	defer func() { rec.Redactor = runRedactor }()
	var res Result
	surfaces, closeFlow, err := fl.openFlowInstances(st, surfaces)
	if err != nil {
		res.Verdict, res.Reason, res.Kind = evidence.VerdictError, err.Error(), evidence.KindEnvironment
		if st.ctx.Err() != nil {
			res.Reason = StopReason(st.ctx)
		}
	} else {
		res.Verdict, res.Reason, res.Kind = fl.runPhases(st, surfaces)
	}

	// Cleanups run whatever ended the phases, even a timeout or an
	// interrupt, so they get a context of their own, bounded by the grace
	// budget.
	grace, cancel := context.WithTimeoutCause(context.WithoutCancel(ctx), CleanupGrace, &Timeout{Scope: ScopeCleanup, Limit: CleanupGrace})
	defer cancel()
	st.ctx = grace
	cleanupFindings := fl.runCleanups(st)
	closeFlow()
	res.Findings = append(st.findings, cleanupFindings...)
	// The reason can quote a result, a secret or a registered value, and
	// the caller prints it: it is redacted here, while the Redactor still
	// holds the flow's keys, as its flow_finished event will hold it.
	res.Reason = rec.Redactor.String(res.Reason)
	return res
}

// openFlowInstances opens the flow's instance of each surface it uses
// whose Instance wants one, and gives copies of the surfaces that hold
// them, with a function that closes them in reverse order. A surface that
// cannot open its instance ends the flow, and those already opened are
// closed.
func (fl *Flow) openFlowInstances(st *state, surfaces map[string]*Surface) (map[string]*Surface, func(), error) {
	out := make(map[string]*Surface, len(surfaces))
	var opened []surface.FlowInstance
	closeAll := func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}
	for _, name := range fl.Surfaces {
		s := surfaces[name]
		if s == nil {
			continue
		}
		copied := *s
		out[name] = &copied
		opener, ok := s.Instance.(surface.FlowOpener)
		if !ok {
			continue
		}
		fi, err := opener.OpenFlow(st.ctx, fl.ID)
		if err != nil {
			closeAll()
			return nil, func() {}, fmt.Errorf("surface %q (%s) could not open its instance for the flow: %v", name, s.Type.Name, err)
		}
		copied.FlowInstance = fi
		opened = append(opened, fi)
	}
	return out, closeAll, nil
}

// thread gives a Starlark thread for running the flow's code with st. The
// thread is cancelled when st.ctx ends, so that even code that makes no
// call stops; the caller calls release once done with it.
func (fl *Flow) thread(st *state) (thread *starlark.Thread, release func()) {
	thread = &starlark.Thread{Name: fl.ID}
	thread.SetMaxExecutionSteps(maxExecutionSteps)
	thread.SetLocal(stateKey, st)
	thread.Load = fl.loadModule(st)
	ctx := st.ctx
	stop := context.AfterFunc(ctx, func() { thread.Cancel(StopReason(ctx)) })
	return thread, func() { stop() }
}

// runPhases runs setup, if the flow has one, and verify, and gives the
// verdict.
func (fl *Flow) runPhases(st *state, surfaces map[string]*Surface) (evidence.Verdict, string, evidence.ErrorKind) {
	thread, release := fl.thread(st)
	defer release()
	// Once the flow's context has ended, whatever error that caused is
	// reported as why it ended: a timeout of some scope, or an interrupt.
	judge := func(classify func(error) (evidence.Verdict, string, evidence.ErrorKind), err error) (evidence.Verdict, string, evidence.ErrorKind) {
		if st.ctx.Err() != nil {
			return evidence.VerdictError, StopReason(st.ctx), evidence.KindEnvironment
		}
		return classify(err)
	}
	globals, err := fl.prog.Init(thread, predeclared)
	if err != nil {
		return judge(classify, err)
	}
	verify, ok := globals[verifyPhase].(*starlark.Function)
	if !ok {
		return evidence.VerdictError, fmt.Sprintf("%s: flow must define verify(ctx, <surfaces…>)", fl.Path), evidence.KindAuthor
	}

	var data starlark.Value = starlark.None
	if setup, ok := globals[setupPhase].(*starlark.Function); ok {
		data, err = fl.runPhase(thread, st, setupPhase, setup, fl.setupParams, surfaces, nil)
		if err != nil {
			return judge(classifySetup, err)
		}
	}
	if _, err := fl.runPhase(thread, st, verifyPhase, verify, fl.verifyParams, surfaces, data); err != nil {
		return judge(classify, err)
	}
	return evidence.VerdictPass, "", ""
}

// runPhase calls a phase function with ctx, its surfaces and, where it
// takes it, data, and records the phase.
func (fl *Flow) runPhase(thread *starlark.Thread, st *state, phase string, fn *starlark.Function, params []string, surfaces map[string]*Surface, data starlark.Value) (starlark.Value, error) {
	args := starlark.Tuple{&ctxValue{st: st}}
	for _, name := range params {
		if name == dataParam {
			args = append(args, data)
			continue
		}
		args = append(args, &surfaceValue{s: surfaces[name]})
	}

	st.rec.Phase = phase
	start := time.Now()
	st.rec.Emit(evidence.PhaseStarted, nil)
	res, err := starlark.Call(thread, fn, args, nil)
	st.closeStep()
	if err != nil && phase == verifyPhase {
		fl.recordNotReached(st)
	}
	st.rec.Finish(evidence.PhaseFinished, start, nil)
	st.rec.Phase = ""
	return res, err
}

// recordNotReached records, after verify ended early, each titled step
// written after the step it ended in. Steps whose title is not a literal
// cannot be named, so they are not recorded.
func (fl *Flow) recordNotReached(st *state) {
	for _, s := range fl.steps {
		if s.pos.Line > st.stepPos.Line || s.pos.Line == st.stepPos.Line && s.pos.Col > st.stepPos.Col {
			st.rec.Step = s.title
			st.rec.Emit(evidence.StepNotReached, nil)
		}
	}
	st.rec.Step = ""
}

// classify maps an error that ended a phase to a verdict.
func classify(err error) (evidence.Verdict, string, evidence.ErrorKind) {
	var failed *expectationFailed
	if errors.As(err, &failed) {
		return evidence.VerdictFail, failed.Error(), ""
	}
	var call *callError
	if errors.As(err, &call) {
		return call.verdict, call.msg, call.kind
	}
	var evalErr *starlark.EvalError
	if errors.As(err, &evalErr) {
		return evidence.VerdictError, evalErr.Backtrace(), evidence.KindAuthor
	}
	return evidence.VerdictError, err.Error(), evidence.KindAuthor
}

// classifySetup maps an error that ended setup to a verdict. Setup only
// prepares data, so a failure there means the flow could not be judged:
// what would fail verify is an environment error in setup.
func classifySetup(err error) (evidence.Verdict, string, evidence.ErrorKind) {
	verdict, reason, kind := classify(err)
	if verdict == evidence.VerdictFail {
		verdict, kind = evidence.VerdictError, evidence.KindEnvironment
	}
	return verdict, "setup: " + reason, kind
}

const stateKey = "assay.flow.state"

// state is the per-flow run state the builtins share.
type state struct {
	// modules are the helper modules the run has executed, by module.
	modules map[string]starlark.StringDict
	ctx     context.Context
	rec     *record.Recorder
	file    string // the flow file, as problems cite it
	layout  Layout // where the project's files are
	// identity mints the flow's uids and makes its random choices.
	identity *identity
	// secrets are the values of the secrets the flow reads.
	secrets map[string]string
	// inStep says a step is open; stepPos is where the latest titled step
	// was opened.
	inStep    bool
	stepPos   syntax.Position
	stepStart time.Time
	// cleanups is the flow's cleanup stack, in registration order;
	// inCleanup says one is running, and cleanupSite is where it was
	// registered.
	cleanups    []deferred
	inCleanup   bool
	cleanupSite syntax.Position
	// polls are the polls whose callbacks are running, innermost last.
	polls []*activePoll
	// findings are those the flow's calls recorded; unclassifiedSeen are
	// the primitives that already gave one.
	findings         []evidence.FindingData
	unclassifiedSeen map[string]bool
	// produced are the calls made outside poll attempts, oldest first,
	// with what each gave the flow.
	produced []*produced
}

// activePoll is a poll whose callbacks are running: the seq of its
// poll_started, when it started and must end, the seqs of the calls its
// current attempt has made, and whether its end cut that attempt short.
type activePoll struct {
	seq         int64
	start, ends time.Time
	calls       []int64
	cutShort    bool
}

// capTimeout gives the timeout a surface call runs with: its own, or the
// time left before the innermost running poll must end, if that is
// shorter. An inner poll never ends after an outer one. It also gives the
// poll whose end capped the timeout, or nil.
func (st *state) capTimeout(timeout time.Duration) (time.Duration, *activePoll) {
	if len(st.polls) == 0 {
		return timeout, nil
	}
	p := st.polls[len(st.polls)-1]
	left := max(time.Until(p.ends).Round(time.Millisecond), time.Millisecond)
	if left >= timeout {
		return timeout, nil
	}
	return left, p
}

// noteCutShort records that a call capped by p's end timed out: the
// current attempt of p, and of every running poll that ends when it does,
// was cut short by its poll's end.
func (st *state) noteCutShort(p *activePoll) {
	for _, q := range st.polls {
		if q.ends.Equal(p.ends) {
			q.cutShort = true
		}
	}
}

// noteCall adds a call_started, seq, to the current attempt of every
// running poll.
func (st *state) noteCall(seq int64) {
	for _, p := range st.polls {
		p.calls = append(p.calls, seq)
	}
}

// callerPos gives where the builtin running on thread was called from: its
// Starlark caller or, for a builtin a cleanup calls directly from Go,
// where that cleanup was registered.
func callerPos(thread *starlark.Thread) syntax.Position {
	if thread.CallStackDepth() > 1 {
		return thread.CallFrame(1).Pos
	}
	return stateOf(thread).cleanupSite
}

func stateOf(thread *starlark.Thread) *state {
	return thread.Local(stateKey).(*state)
}

// openStep closes the current step, if any, and opens one titled title
// (or an implicit one, for ""), called at pos.
func (st *state) openStep(title string, pos syntax.Position) {
	st.closeStep()
	st.rec.Step = title
	st.inStep = true
	if title != "" {
		st.stepPos = pos
	}
	st.stepStart = time.Now()
	st.rec.Emit(evidence.StepStarted, &evidence.StepStartedData{Implicit: title == ""})
}

func (st *state) closeStep() {
	if !st.inStep {
		return
	}
	st.rec.Finish(evidence.StepFinished, st.stepStart, nil)
	st.rec.Step = ""
	st.inStep = false
}

// emitWork records an event for work a flow did: an expectation, a log or
// a call. Work done in verify before its first ctx.step opens an implicit
// untitled step, with a warning located at the builtin's caller.
func (st *state) emitWork(thread *starlark.Thread, t evidence.Type, payload any) int64 {
	return st.emitWorkWith(thread, st.rec.Redactor, t, payload)
}

// emitWorkWith is emitWork redacting the event with redactor in place of
// the run's own.
func (st *state) emitWorkWith(thread *starlark.Thread, redactor *redact.Redactor, t evidence.Type, payload any) int64 {
	if !st.inStep && st.rec.Phase == verifyPhase {
		pos := callerPos(thread)
		st.rec.Emit(evidence.Problem, ptr(problem.New(problem.ImplicitStep, st.file, pos,
			"verify does work before its first ctx.step, so it is recorded in an untitled step",
			"start verify with ctx.step(\"…\") to title its first step")))
		st.openStep("", pos)
	}
	return st.rec.EmitWith(redactor, t, payload)
}
