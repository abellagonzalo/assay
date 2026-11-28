// Package assay runs reproducible QA flows. Open a project, then Run its
// flows; each run writes its evidence to .assay/runs/<run_id>/.
package assay

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/config"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/record"
)

// DirName is the name of the project directory, found by walking up from the
// directory given to Open.
const DirName = ".assay"

// Outcome is how a run ended.
type Outcome = evidence.Outcome

// The run outcomes.
const (
	OutcomeCompleted = evidence.OutcomeCompleted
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

// ErrNoProject is returned by Open when no .assay/ directory is found.
var ErrNoProject = errors.New("no " + DirName + " directory found")

// ErrUnknownFlow is returned by Run when a requested flow does not exist.
var ErrUnknownFlow = errors.New("unknown flow")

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
			cfg, err := config.Load(filepath.Join(d, DirName))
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

// RunOptions configures a run.
type RunOptions struct {
	// Flows are the ids of the flows to run, e.g. "orders/refund_paid".
	// Empty means every flow.
	Flows []string
	// OnEvent, if set, observes each event right after it is recorded.
	OnEvent func(evidence.Event)
}

// RunResult is what a run produced.
type RunResult struct {
	RunID   string
	Outcome Outcome
	Flows   []FlowVerdict
	// RunDir is the run directory holding the evidence.
	RunDir string
}

// FlowVerdict is one flow's verdict. Reason explains any verdict but pass.
type FlowVerdict struct {
	ID      string
	Verdict Verdict
	Reason  string
}

// Run runs the selected flows sequentially, each in isolation, and records
// the run's evidence. It returns an error, and runs nothing, if a flow does
// not exist or cannot be loaded.
func (p *Project) Run(ctx context.Context, opts RunOptions) (*RunResult, error) {
	flows, err := p.load(opts.Flows)
	if err != nil {
		return nil, err
	}
	runID, runDir, err := p.newRunDir()
	if err != nil {
		return nil, err
	}
	rec, err := record.Create(runDir, opts.OnEvent)
	if err != nil {
		return nil, err
	}

	runStart := time.Now()
	ids := make([]string, len(flows))
	for i, f := range flows {
		ids[i] = f.ID
	}
	rec.Emit(evidence.RunStarted, &evidence.RunStartedData{Schema: evidence.SchemaVersion, RunID: runID, Flows: ids})

	res := &RunResult{RunID: runID, Outcome: OutcomeCompleted, RunDir: runDir}
	for _, f := range flows {
		rec.Flow = f.ID
		flowStart := time.Now()
		rec.Emit(evidence.FlowStarted, &evidence.FlowStartedData{Description: f.Description})
		verdict, reason := f.Run(rec)
		rec.Finish(evidence.FlowFinished, flowStart, &evidence.FlowFinishedData{Verdict: verdict, Reason: reason})
		rec.Flow = ""
		rec.Sync()
		res.Flows = append(res.Flows, FlowVerdict{ID: f.ID, Verdict: verdict, Reason: reason})
	}

	rec.Finish(evidence.RunFinished, runStart, &evidence.RunFinishedData{Outcome: res.Outcome})
	rec.Sync()
	if err := rec.Close(); err != nil {
		return res, fmt.Errorf("writing evidence: %w", err)
	}
	return res, nil
}

// load finds the selected flows and loads them all, reporting every flow
// that cannot be loaded.
func (p *Project) load(selected []string) ([]*flow.Flow, error) {
	all, err := p.flowIDs()
	if err != nil {
		return nil, err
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
				return nil, fmt.Errorf("%w: %s", ErrUnknownFlow, id)
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	var flows []*flow.Flow
	var errs []error
	for _, id := range ids {
		f, err := flow.Load(id, p.flowPath(id))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		flows = append(flows, f)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return flows, nil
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

// newRunDir creates a fresh directory under runs/ and returns its run id.
func (p *Project) newRunDir() (id, dir string, err error) {
	runs := filepath.Join(p.dir, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return "", "", err
	}
	for {
		id = placeholderRunID()
		dir = filepath.Join(runs, id)
		err = os.Mkdir(dir, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return id, dir, err
	}
}

// placeholderRunID gives a time-sortable run id with a random suffix. The
// run identity ticket defines the final format and its reproducibility.
func placeholderRunID() string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	suffix := make([]byte, 4)
	for i := range suffix {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		suffix[i] = alphabet[n.Int64()]
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + string(suffix)
}
