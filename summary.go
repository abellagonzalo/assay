package assay

import (
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/report"
)

// Summary is the run summary, as `assay run --json` prints it: enough for
// an author to fix a flow without reading the evidence.
type Summary struct {
	RunID string `json:"run_id"`
	// RunDir is the absolute path of the run directory.
	RunDir string `json:"run_dir"`
	// RerunOf is the id of the earlier run this one reran the failed
	// flows of; absent unless it is a rerun.
	RerunOf string  `json:"rerun_of,omitempty"`
	Env     string  `json:"env,omitempty"`
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason,omitempty"`
	// FlowsRan counts the flows that got a verdict from running: all but
	// the skipped. When it is 0, nothing was judged.
	FlowsRan int              `json:"flows_ran"`
	Flows    []FlowSummary    `json:"flows"`
	Findings []FindingSummary `json:"findings"`
	// Problems are what pre-flight found, in the shape of check's.
	Problems []Problem `json:"problems"`
}

// FlowSummary is one flow's verdict. Reason explains any verdict but
// pass; Kind says who can fix an error; Failure details a fail.
type FlowSummary struct {
	ID      string          `json:"id"`
	Verdict Verdict         `json:"verdict"`
	Reason  string          `json:"reason,omitempty"`
	Kind    ErrorKind       `json:"kind,omitempty"`
	Failure *FailureSummary `json:"failure,omitempty"`
}

// FailureSummary is what went wrong in a flow that failed. Event is the
// seq of the expect event, for a failed expectation, and Call the
// exchange of the call whose result held the value it judged (absent
// when no call's result provably held it), or of the call that failed.
type FailureSummary struct {
	Event        int64        `json:"event,omitempty"`
	Label        string       `json:"label,omitempty"`
	Matcher      string       `json:"matcher,omitempty"`
	Negated      bool         `json:"negated,omitempty"`
	Message      string       `json:"message,omitempty"`
	Expected     any          `json:"expected,omitempty"`
	Actual       any          `json:"actual,omitempty"`
	Paths        []string     `json:"paths,omitempty"`
	PathsOmitted int          `json:"paths_omitted,omitempty"`
	File         string       `json:"file,omitempty"`
	Line         int32        `json:"line,omitempty"`
	Col          int32        `json:"col,omitempty"`
	Stack        []string     `json:"stack,omitempty"`
	Call         *CallSummary `json:"call,omitempty"`
}

// CallSummary is a call's exchange: what the flow sent and what came back.
type CallSummary struct {
	Seq       int64          `json:"seq"`
	Surface   string         `json:"surface"`
	Type      string         `json:"surface_type"`
	Primitive string         `json:"primitive"`
	Args      map[string]any `json:"args"`
	Result    any            `json:"result,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
	Error     string         `json:"error,omitempty"`
}

// FindingSummary is a finding: something for a human to act on that
// changed no verdict.
type FindingSummary struct {
	Flow      string   `json:"flow,omitempty"`
	Message   string   `json:"message"`
	Leftovers []string `json:"leftovers,omitempty"`
}

// Summarize gives the summary of a run, reading the evidence in its run
// directory for what a failed flow needs.
func Summarize(res *RunResult) (*Summary, error) {
	s := &Summary{
		RunID: res.RunID, RunDir: res.RunDir, RerunOf: res.RerunOf, Env: res.Env, Outcome: res.Outcome, Reason: res.Reason,
		Flows: []FlowSummary{}, Findings: []FindingSummary{}, Problems: append([]Problem{}, res.Problems...),
	}
	var run *evidence.Run
	for _, f := range res.Flows {
		fs := FlowSummary{ID: f.ID, Verdict: f.Verdict, Reason: f.Reason, Kind: f.Kind}
		if f.Verdict != VerdictSkipped {
			s.FlowsRan++
		}
		if f.Verdict == VerdictFail {
			if run == nil {
				var err error
				if run, err = evidence.ReadRun(res.RunDir); err != nil {
					return nil, err
				}
			}
			fs.Failure = failureOf(run, f.ID)
		}
		s.Flows = append(s.Flows, fs)
	}
	for _, f := range res.Findings {
		s.Findings = append(s.Findings, FindingSummary{Flow: f.Flow, Message: f.Message, Leftovers: f.Leftovers})
	}
	return s, nil
}

func failureOf(run *evidence.Run, flow string) *FailureSummary {
	expect, start, finish := report.Culprit(run, flow)
	var out FailureSummary
	if expect != nil {
		d := expect.Payload.(*evidence.ExpectData)
		out = FailureSummary{Event: expect.Seq, Label: d.Label, Matcher: d.Matcher, Negated: d.Negated, Message: d.Message,
			Expected: d.Expected, Actual: d.Actual, Paths: d.Paths, PathsOmitted: d.PathsOmitted,
			File: d.File, Line: d.Line, Col: d.Col, Stack: d.Stack}
	}
	if start != nil && finish != nil {
		cs, cf := start.Payload.(*evidence.CallStartedData), finish.Payload.(*evidence.CallFinishedData)
		out.Call = &CallSummary{Seq: start.Seq, Surface: cs.Surface, Type: cs.Type, Primitive: cs.Primitive, Args: cs.Args,
			Result: cf.Result, Detail: cf.Detail, Error: cf.Error}
	}
	return &out
}
