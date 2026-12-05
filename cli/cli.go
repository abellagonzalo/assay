// Package cli is the assay command line. A binary's main calls Main.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// Exit codes.
const (
	ExitOK        = 0  // every flow pass or skipped
	ExitFail      = 1  // any flow fail; for check, any problem that blocks a run; for report, it could not render
	ExitError     = 2  // any flow error
	ExitPreflight = 3  // pre-flight failed: config, environment, flow or reachability problems
	ExitAborted   = 4  // the run was cut short: --timeout, SIGINT or SIGTERM
	ExitUsage     = 64 // bad verb, flag or selection
)

const usage = `usage: assay <command> [arguments]

commands:
  check [--env <env>] [selector...]
                  check flows statically, touching no environment; exits 1 if
                  any problem blocks a run. --env also checks the flows
                  against that environment's config: it exists, the surfaces
                  they use are bound, and their primitives suit the bindings.
                  Unlike run, check never falls back to $ASSAY_ENV or
                  defaults.environment; it hints at the one it did not check
  run [--env <env>] [--run-id <id>] [--tag <tag>]... [--timeout <d>]
      [--flow-timeout <d>] [--out <dir>] [selector...]
                  run flows against an environment (default: $ASSAY_ENV, then
                  defaults.environment) and record their evidence in
                  .assay/runs/<run_id>, or in --out, which must not exist or
                  be empty; --run-id replays an earlier run's identity
  report [--format markdown|junit] [<run>]
                  re-render report.md (or, with --format junit, junit.xml)
                  from a run's evidence; <run> is a run id under
                  .assay/runs/ or the path of a run directory (default: the
                  newest run)

selectors pick flows by id (checkout/pay), by path (.assay/flows/checkout/),
or by glob over ids (checkout/*, **); none picks every flow. --tag, repeatable,
keeps the flows with any of the given tags.

--flow-timeout bounds each flow (default: defaults.timeouts.flow, then 10m);
a flow's own flow(timeout=) header overrides it. --timeout bounds the whole run, which then ends aborted.
The first SIGINT, or a SIGTERM, ends the current flow as interrupted, runs its
cleanups and skips the rest; a second SIGINT kills assay at once.
`

// Main runs the assay command line with os.Args and exits the process.
func Main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	switch args[0] {
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "check":
		return checkCmd(args[1:], stdout, stderr)
	case "report":
		return reportCmd(args[1:], stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return ExitOK
	}
	fmt.Fprintf(stderr, "assay: unknown command %q\n\n%s", args[0], usage)
	return ExitUsage
}

func runCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("assay run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "the environment to run against (default: $ASSAY_ENV, then defaults.environment)")
	runID := fs.String("run-id", "", "replay with this run's identity: the same uids and random choices (refused if the run exists)")
	var tags tagList
	fs.Var(&tags, "tag", "run only flows with this tag; repeat to run flows with any of several")
	timeout := fs.Duration("timeout", 0, "bound the whole run; when it fires the run ends aborted (default: none)")
	flowTimeout := fs.Duration("flow-timeout", 0, "bound each flow whose header sets no timeout (default: defaults.timeouts.flow, then 10m)")
	out := fs.String("out", "", "record the run in this directory, which must not exist or be empty (default: .assay/runs/<run_id>)")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay run [--env <env>] [--run-id <id>] [--tag <tag>]... [--timeout <d>] [--flow-timeout <d>] [--out <dir>] [selector...]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if *timeout < 0 || *flowTimeout < 0 {
		fmt.Fprintln(stderr, "assay run: --timeout and --flow-timeout take durations such as 90s or 10m; 0 means the default")
		return ExitUsage
	}

	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitPreflight
	}
	p, err := assay.Open(cwd)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitPreflight
	}
	// Problems that keep a flow's header from being read are reported by
	// the run's pre-flight.
	flows, _, err := p.Select(fs.Args(), tags)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		if errors.Is(err, assay.ErrUsage) {
			return ExitUsage
		}
		return ExitPreflight
	}
	ctx, stop := interruptible()
	defer stop()
	res, err := p.Run(ctx, assay.RunOptions{
		Env:         *env,
		Flows:       flows,
		RunID:       *runID,
		Timeout:     *timeout,
		FlowTimeout: *flowTimeout,
		OnEvent:     func(e evidence.Event) { live(stderr, e) },
		Args:        append([]string{"run"}, args...),
		Out:         *out,
	})
	if errors.Is(err, assay.ErrUsage) {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitUsage
	}
	if err != nil && res == nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitPreflight
	}
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
	}
	summarize(stdout, p.Root(), res)
	return exitCode(res)
}

func checkCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("assay check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "also check against this environment's config, still resolving no ${…} and connecting to nothing; no fallback to $ASSAY_ENV or defaults.environment")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay check [--env <env>] [selector...]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	p, err := assay.Open(cwd)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	// Selecting by tag would load the flows, so check selects by id,
	// path or glob only.
	var flows []string
	if fs.NArg() > 0 {
		if flows, _, err = p.Select(fs.Args(), nil); err != nil {
			fmt.Fprintf(stderr, "assay: %v\n", err)
			if errors.Is(err, assay.ErrUsage) {
				return ExitUsage
			}
			return ExitFail
		}
	}
	problems, err := p.Check(context.Background(), assay.CheckOptions{Flows: flows, Env: *env})
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		if errors.Is(err, assay.ErrUsage) {
			return ExitUsage
		}
		return ExitFail
	}
	counts := map[assay.Severity]int{}
	for _, pr := range problems {
		counts[pr.Severity]++
		fmt.Fprintln(stdout, pr)
	}
	if len(problems) == 0 {
		fmt.Fprintln(stdout, "no problems")
	} else {
		fmt.Fprintf(stdout, "%d errors, %d warnings, %d hints\n", counts[assay.SeverityError], counts[assay.SeverityWarning], counts[assay.SeverityHint])
	}
	if problems.Blocking() {
		return ExitFail
	}
	return ExitOK
}

func reportCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("assay report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", string(assay.FormatMarkdown), "the report to render: markdown or junit")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay report [--format markdown|junit] [<run>]\n")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return ExitUsage
	}
	ref := fs.Arg(0)
	dir, err := findRun(ref)
	if err == nil {
		err = assay.Render(dir, assay.Format(*format))
	}
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		if errors.Is(err, assay.ErrUsage) {
			return ExitUsage
		}
		return ExitFail
	}
	fmt.Fprintln(stdout, filepath.Join(dir, assay.Format(*format).File()))
	return ExitOK
}

// findRun gives the run directory ref names. The path of a run directory
// needs no project around it, so that a copied run can be rendered
// anywhere.
func findRun(ref string) (string, error) {
	if ref != "" {
		if _, err := os.Stat(filepath.Join(ref, evidence.EventsFile)); err == nil {
			return filepath.Abs(ref)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	p, err := assay.Open(cwd)
	if errors.Is(err, assay.ErrNoProject) && ref != "" {
		return "", fmt.Errorf("%w %q: it is not a run directory, and %v", assay.ErrUnknownRun, ref, err)
	}
	if err != nil {
		return "", err
	}
	return p.FindRun(ref)
}

// interruptible gives a context that the first SIGINT, or a SIGTERM,
// cancels, which interrupts the run. Once it is cancelled, SIGINT gets its
// default handling back, so that a second one kills the process at once.
func interruptible() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			signal.Reset(os.Interrupt)
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(sigs)
		cancel()
	}
}

// tagList is a repeatable string flag.
type tagList []string

func (t *tagList) String() string     { return strings.Join(*t, ",") }
func (t *tagList) Set(v string) error { *t = append(*t, v); return nil }

// live prints a line on the console for each pre-flight problem and as
// each flow finishes.
func live(w io.Writer, e evidence.Event) {
	switch e.Type {
	case evidence.PreflightProblem:
		fmt.Fprintln(w, e.Payload.(*evidence.ProblemData))
	case evidence.FlowFinished:
		ff := e.Payload.(*evidence.FlowFinishedData)
		fmt.Fprintf(w, "%-7s %s (%dms)\n", ff.Verdict, e.Flow, *e.DurationMS)
	}
}

// summarize prints the final result.
func summarize(w io.Writer, root string, res *assay.RunResult) {
	counts := map[assay.Verdict]int{}
	for _, f := range res.Flows {
		counts[f.Verdict]++
		if f.Reason != "" {
			fmt.Fprintf(w, "%-7s %s: %s\n", f.Verdict, f.ID, f.Reason)
		} else {
			fmt.Fprintf(w, "%-7s %s\n", f.Verdict, f.ID)
		}
	}
	if len(res.Flows) == 0 {
		fmt.Fprintln(w, "0 flows ran")
	}
	dir := res.RunDir
	if rel, err := filepath.Rel(root, dir); err == nil {
		dir = rel
	}
	env := res.Env
	if env == "" {
		env = "no environment"
	}
	if res.Reason != "" {
		fmt.Fprintf(w, "run aborted: %s\n", res.Reason)
	}
	if res.Outcome == assay.OutcomePreflightFailed {
		fmt.Fprintln(w, "pre-flight failed: no flow ran; fix the problems above")
	}
	fmt.Fprintf(w, "run %s %s against %s: %d pass, %d fail, %d error, %d skipped (%s)\n", res.RunID, res.Outcome, env,
		counts[assay.VerdictPass], counts[assay.VerdictFail], counts[assay.VerdictError], counts[assay.VerdictSkipped], dir)
}

// exitCode gives the most severe code the run calls for: a failed
// pre-flight outranks an aborted run, which outranks any verdict.
func exitCode(res *assay.RunResult) int {
	if res.Outcome == assay.OutcomePreflightFailed {
		return ExitPreflight
	}
	if res.Outcome == assay.OutcomeAborted {
		return ExitAborted
	}
	code := ExitOK
	for _, f := range res.Flows {
		switch {
		case f.Verdict == assay.VerdictError:
			code = ExitError
		case f.Verdict == assay.VerdictFail && code == ExitOK:
			code = ExitFail
		}
	}
	return code
}
