// Package flow is the Starlark binding: it loads flow files and runs their
// phases, recording what happens through a record.Recorder.
package flow

import (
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

// maxSteps bounds the Starlark work one flow may do. It is a backstop against
// runaway computation, not a timeout.
const maxSteps = 50_000_000

// fileOptions is the Starlark dialect flows are written in: `set` is on;
// `while`, top-level control flow, global reassignment and recursion are off.
var fileOptions = &syntax.FileOptions{Set: true}

// Verdict is the outcome of one flow.
type Verdict string

// The verdicts a flow can end with.
const (
	Pass  Verdict = "pass"
	Fail  Verdict = "fail"
	Error Verdict = "error"
)

// Flow is a loaded, compiled flow file.
type Flow struct {
	ID          string
	Path        string
	Description string
	prog        *starlark.Program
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
	prog, err := starlark.FileProgram(f, predeclared.Has)
	if err != nil {
		return nil, err
	}
	return &Flow{ID: id, Path: path, Description: desc, prog: prog}, nil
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

// Run executes the flow, recording its phases, steps and expectations, and
// returns its verdict and, unless it passed, the reason.
func (fl *Flow) Run(rec *record.Recorder) (Verdict, string) {
	st := &state{rec: rec}
	thread := &starlark.Thread{Name: fl.ID}
	thread.SetMaxExecutionSteps(maxSteps)
	thread.SetLocal(stateKey, st)

	globals, err := fl.prog.Init(thread, predeclared)
	if err != nil {
		return classify(err)
	}
	verify, ok := globals["verify"].(*starlark.Function)
	if !ok {
		return Error, fmt.Sprintf("%s: flow must define verify(ctx)", fl.Path)
	}
	if verify.NumParams() != 1 || verify.HasVarargs() || verify.HasKwargs() {
		return Error, fmt.Sprintf("%s: verify must take exactly one parameter, ctx", verify.Position())
	}

	rec.Phase = "verify"
	start := time.Now()
	rec.Emit(evidence.PhaseStarted, nil)
	_, err = starlark.Call(thread, verify, starlark.Tuple{&ctxValue{st: st}}, nil)
	st.closeStep()
	rec.Finish(evidence.PhaseFinished, start, nil)
	rec.Phase = ""
	if err != nil {
		return classify(err)
	}
	return Pass, ""
}

// classify maps an error that ended a phase to a verdict.
func classify(err error) (Verdict, string) {
	var failed *expectationFailed
	if errors.As(err, &failed) {
		return Fail, failed.Error()
	}
	var evalErr *starlark.EvalError
	if errors.As(err, &evalErr) {
		return Error, evalErr.Backtrace()
	}
	return Error, err.Error()
}

const stateKey = "assay.flow.state"

// state is the per-flow run state the builtins share.
type state struct {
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
