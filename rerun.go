package assay

import (
	"fmt"

	"github.com/abellagonzalo/assay/evidence"
)

// failedFlows reads the earlier run opts.RerunOf names, and gives its id,
// its environment and the flows that ended fail or error in it, in the
// order they ran. It only reads that run.
func (p *Project) failedFlows(opts RunOptions) (runID, env string, flows []string, err error) {
	if len(opts.Flows) > 0 {
		return "", "", nil, fmt.Errorf("%w: a rerun takes its flows from the earlier run, so it cannot be combined with a selection", ErrUsage)
	}
	dir, err := p.FindRun(opts.RerunOf)
	if err != nil {
		return "", "", nil, err
	}
	run, err := evidence.ReadRun(dir)
	if err != nil {
		return "", "", nil, err
	}
	for _, e := range run.Events {
		switch d := e.Payload.(type) {
		case *evidence.RunStartedData:
			runID, env = d.RunID, d.Env
		case *evidence.FlowFinishedData:
			if d.Verdict == VerdictFail || d.Verdict == VerdictError {
				flows = append(flows, e.Flow)
			}
		}
	}
	if runID == "" {
		return "", "", nil, fmt.Errorf("%w: %s holds no run_started event", ErrUnknownRun, dir)
	}
	if len(flows) == 0 {
		return "", "", nil, fmt.Errorf("%w: run %s has no flow that failed or errored to rerun", ErrUsage, runID)
	}
	return runID, env, flows, nil
}
