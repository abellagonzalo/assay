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
	"github.com/abellagonzalo/assay/internal/record"
)

// maxExecutionSteps bounds the Starlark work one flow may do. It is a backstop against
// runaway computation, not a timeout.
const maxExecutionSteps = 50_000_000

// fileOptions is the Starlark dialect flows are written in: `set` is on;
// `while`, top-level control flow, global reassignment and recursion are off.
var fileOptions = &syntax.FileOptions{Set: true}

// Flow is a loaded, compiled flow file.
type Flow struct {
	ID          string
	Path        string
	Description string
	// Surfaces are the surfaces verify declares, by parameter name, in order.
	Surfaces []string
	prog     *starlark.Program
}

// Load parses and compiles the flow file at path. It rejects files without a
// module docstring and code the flow dialect forbids.
func Load(id, path string) (*Flow, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := fileOptions.Parse(path, src, 0)
	if err != nil {
		return nil, err
	}
	desc, ok := docstring(f)
	if !ok {
		return nil, fmt.Errorf("%s: flow %s has no module docstring; start the file with a \"\"\"…\"\"\" string that describes what the flow checks", path, id)
	}
	surfaces, err := phaseSurfaces(f, "verify")
	if err != nil {
		return nil, err
	}
	prog, err := starlark.FileProgram(f, predeclared.Has)
	if err != nil {
		return nil, err
	}
	return &Flow{ID: id, Path: path, Description: desc, Surfaces: surfaces, prog: prog}, nil
}

// phaseSurfaces reads the surfaces a phase declares: the plain parameters
// after ctx in its def.
func phaseSurfaces(f *syntax.File, phase string) ([]string, error) {
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || def.Name.Name != phase {
			continue
		}
		if len(def.Params) == 0 {
			return nil, fmt.Errorf("%s: %s must take ctx as its first parameter", def.Def, phase)
		}
		var names []string
		for i, p := range def.Params {
			id, ok := p.(*syntax.Ident)
			if !ok {
				start, _ := p.Span()
				return nil, fmt.Errorf("%s: %s parameters must be plain names (ctx, then the surfaces it uses), without defaults, * or **", start, phase)
			}
			if i > 0 {
				names = append(names, id.Name)
			}
		}
		return names, nil
	}
	return nil, nil
}

// docstring returns the module docstring: a string literal as the file's
// first statement.
func docstring(f *syntax.File) (string, bool) {
	if len(f.Stmts) == 0 {
		return "", false
	}
	stmt, ok := f.Stmts[0].(*syntax.ExprStmt)
	if !ok {
		return "", false
	}
	lit, ok := stmt.X.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return "", false
	}
	s := strings.TrimSpace(lit.Value.(string))
	return s, s != ""
}

// Run executes the flow, recording its phases, steps, calls and
// expectations, and returns its verdict and, unless it passed, the reason
// and the error kind. surfaces holds an opened surface for each name in
// fl.Surfaces.
func (fl *Flow) Run(ctx context.Context, rec *record.Recorder, surfaces map[string]*Surface) (evidence.Verdict, string, evidence.ErrorKind) {
	st := &state{ctx: ctx, rec: rec}
	thread := &starlark.Thread{Name: fl.ID}
	thread.SetMaxExecutionSteps(maxExecutionSteps)
	thread.SetLocal(stateKey, st)

	globals, err := fl.prog.Init(thread, predeclared)
	if err != nil {
		return classify(err)
	}
	verify, ok := globals["verify"].(*starlark.Function)
	if !ok {
		return evidence.VerdictError, fmt.Sprintf("%s: flow must define verify(ctx, <surfaces…>)", fl.Path), evidence.KindAuthor
	}
	args := starlark.Tuple{&ctxValue{st: st}}
	for _, name := range fl.Surfaces {
		args = append(args, &surfaceValue{s: surfaces[name]})
	}

	rec.Phase = "verify"
	start := time.Now()
	rec.Emit(evidence.PhaseStarted, nil)
	_, err = starlark.Call(thread, verify, args, nil)
	st.closeStep()
	rec.Finish(evidence.PhaseFinished, start, nil)
	rec.Phase = ""
	if err != nil {
		return classify(err)
	}
	return evidence.VerdictPass, "", ""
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

const stateKey = "assay.flow.state"

// state is the per-flow run state the builtins share.
type state struct {
	ctx       context.Context
	rec       *record.Recorder
	stepStart time.Time
}

func stateOf(thread *starlark.Thread) *state {
	return thread.Local(stateKey).(*state)
}

func (st *state) openStep(title string) {
	st.closeStep()
	st.rec.Step = title
	st.stepStart = time.Now()
	st.rec.Emit(evidence.StepStarted, nil)
}

func (st *state) closeStep() {
	if st.rec.Step == "" {
		return
	}
	st.rec.Finish(evidence.StepFinished, st.stepStart, nil)
	st.rec.Step = ""
}
