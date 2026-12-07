// Package cli is the assay command line. A binary's main calls Main.
package cli

import (
	"context"
	"encoding/json"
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

const usage = `usage: assay [-C <dir>] <command> [arguments]

-C <dir> runs the command as if assay were started in <dir>; it works with
every command, before or after the command's name.

commands:
  init [--private]
                  scaffold .assay/ in the current directory: a commented
                  config, .gitignore, helpers/, resources/, a starter flow and
                  the Catalog. Refuses when .assay/ already exists. --private
                  writes the same, minus .gitignore, into the repo's git
                  directory (.git/assay/) instead: a private project, just for
                  you, that every worktree finds and git never tracks. A repo
                  has one project or the other, never both
  dir             print the project directory: .assay/, or the private one
  version         print the engine version
  check [--env <env>] [--json] [selector...]
                  check flows statically, touching no environment; exits 1 if
                  any problem blocks a run. --env also checks the flows
                  against that environment's config: it exists, the surfaces
                  they use are bound, and their primitives suit the bindings.
                  Unlike run, check never falls back to $ASSAY_ENV or
                  defaults.environment; it hints at the one it did not check.
                  --json prints the problems as JSON
  catalog [--check]
                  write .assay/CATALOG.md: the surfaces, environments, secret
                  names, helpers and resources this repo offers an author,
                  without any URL, DSN or secret value. Commit it. --check
                  writes nothing and exits 1 when the file is missing or
                  stale. A run warns when a committed Catalog is stale
  run [--env <env>] [--run-id <id>] [--tag <tag>]... [--timeout <d>]
      [--flow-timeout <d>] [--out <dir>] [--json] [-v] [--debug] [selector...]
  run [--env <env>] --rerun-failed [<run>]
                  run flows against an environment (default: $ASSAY_ENV, then
                  defaults.environment) and record their evidence in
                  .assay/runs/<run_id>, or in --out, which must not exist or
                  be empty; --run-id replays an earlier run's identity.
                  The live console is on stderr (one line per flow; -v adds
                  steps and calls, --debug engine diagnostics) and only the
                  final result is on stdout, as text or, with --json, as a
                  summary with each fail's expectation, location, stack and
                  producing call. Colour only on a terminal, never with NO_COLOR
  reference [<section>]
                  print the engine reference, generated from this binary: the
                  author contract, the DSL, each surface type, the problem
                  codes and canonical examples. A section (contract, dsl, a
                  surface type's name, problems, examples) prints only itself.
                  Needs no project
  report [--format markdown|junit] [<run>]
                  re-render report.md (or, with --format junit, junit.xml)
                  from a run's evidence; <run> is a run id under
                  .assay/runs/ or the path of a run directory (default: the
                  newest run)
  show [--run <run>] [--json] <e42>
                  print one event of a run's evidence; for a call, both its
                  call_started and call_finished, with text artifacts inlined.
                  --json prints the raw events. <run> is a run id or the path
                  of a run directory (default: the newest run)

--rerun-failed starts a new run, with its own identity, of the flows that
failed or errored in <run> (a run id or run directory; default: the newest
run), in that run's environment unless --env says otherwise. The new run
records rerun_of; the earlier run is never changed. It takes no selectors
or --tag.

selectors pick flows by id (checkout/pay), by path (.assay/flows/checkout/),
or by glob over ids (checkout/*, **); none picks every flow. --tag, repeatable,
keeps the flows with any of the given tags.

--flow-timeout bounds each flow (default: defaults.timeouts.flow, then 10m);
a flow's own flow(timeout=) header overrides it. --timeout bounds the whole run, which then ends aborted.
The first SIGINT, or a SIGTERM, ends the current flow as interrupted, runs its
cleanups and skips the rest; a second SIGINT kills assay at once.
`

// Main runs the assay command line with os.Args and exits the process.
// Options customise the engine, e.g. assay.WithSurfaceTypes, so that a
// team's own binary is a main of a few lines.
func Main(opts ...assay.Option) {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, opts...))
}

func run(args []string, stdout, stderr io.Writer, opts ...assay.Option) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	args, err := applyDashC(args)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitUsage
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	switch args[0] {
	case "init":
		return initCmd(args[1:], stdout, stderr)
	case "version":
		return versionCmd(args[1:], stdout, stderr)
	case "dir":
		return dirCmd(args[1:], stdout, stderr, opts)
	case "run":
		return runCmd(args[1:], stdout, stderr, opts)
	case "check":
		return checkCmd(args[1:], stdout, stderr, opts)
	case "catalog":
		return catalogCmd(args[1:], stdout, stderr, opts)
	case "reference":
		return referenceCmd(args[1:], stdout, stderr, opts)
	case "report":
		return reportCmd(args[1:], stdout, stderr, opts)
	case "show":
		return showCmd(args[1:], stdout, stderr, opts)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return ExitOK
	}
	fmt.Fprintf(stderr, "assay: unknown command %q\n\n%s", args[0], usage)
	return ExitUsage
}

func runCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	fs := flag.NewFlagSet("assay run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "the environment to run against (default: $ASSAY_ENV, then defaults.environment)")
	runID := fs.String("run-id", "", "replay with this run's identity: the same uids and random choices (refused if the run exists)")
	var tags tagList
	fs.Var(&tags, "tag", "run only flows with this tag; repeat to run flows with any of several")
	timeout := fs.Duration("timeout", 0, "bound the whole run; when it fires the run ends aborted (default: none)")
	flowTimeout := fs.Duration("flow-timeout", 0, "bound each flow whose header sets no timeout (default: defaults.timeouts.flow, then 10m)")
	out := fs.String("out", "", "record the run in this directory, which must not exist or be empty (default: .assay/runs/<run_id>)")
	asJSON := fs.Bool("json", false, "print the final result on stdout as JSON")
	verbose := fs.Bool("v", false, "also show each step and call on the live console")
	rerunFailed := fs.Bool("rerun-failed", false, "rerun the flows that failed or errored in an earlier run, given as its run id or run directory (default: the newest), as a new linked run in its environment")
	debug := fs.Bool("debug", false, "also print engine diagnostics on stderr; they are never evidence")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay run [--env <env>] [--run-id <id>] [--tag <tag>]... [--timeout <d>] [--flow-timeout <d>] [--out <dir>] [--json] [-v] [--debug] [selector...]\n       assay run [--env <env>] --rerun-failed [<run>]\n")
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
	p, err := assay.Open(cwd, opts...)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitPreflight
	}
	var flows []string
	rerunOf := ""
	if *rerunFailed {
		if len(tags) > 0 || fs.NArg() > 1 {
			fmt.Fprintln(stderr, "assay run: --rerun-failed takes the flows of an earlier run, so it cannot be combined with selectors or --tag; it takes at most one argument, the run to rerun")
			return ExitUsage
		}
		if rerunOf, err = p.FindRun(fs.Arg(0)); err != nil {
			fmt.Fprintf(stderr, "assay: %v\n", err)
			if fs.NArg() == 1 {
				fmt.Fprintln(stderr, "assay run: with --rerun-failed, an argument is the run to rerun, not a selector")
			}
			return ExitUsage
		}
	} else {
		// Problems that keep a flow's header from being read are
		// reported by the run's pre-flight.
		if flows, _, err = p.Select(fs.Args(), tags); err != nil {
			fmt.Fprintf(stderr, "assay: %v\n", err)
			if errors.Is(err, assay.ErrUsage) {
				return ExitUsage
			}
			return ExitPreflight
		}
	}
	if *debug {
		debugf(stderr, "project root %s", p.Root())
		debugf(stderr, "%d flows selected", len(flows))
	}
	ctx, stop := interruptible()
	defer stop()
	console := newConsole(stderr, *verbose)
	res, err := p.Run(ctx, assay.RunOptions{
		Env:         *env,
		Flows:       flows,
		RerunOf:     rerunOf,
		RunID:       *runID,
		Timeout:     *timeout,
		FlowTimeout: *flowTimeout,
		OnEvent:     console.event,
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
	if *debug {
		debugf(stderr, "run directory %s", res.RunDir)
	}
	if *asJSON {
		if err := printJSON(stdout, res, stderr); err != nil {
			// The run's verdicts still decide the exit code.
			fmt.Fprintf(stderr, "assay: summarizing the run: %v\n", err)
		}
	} else {
		summarize(stdout, p.Root(), res)
	}
	return exitCode(res)
}

func checkCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	fs := flag.NewFlagSet("assay check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "also check against this environment's config, still resolving no ${…} and connecting to nothing; no fallback to $ASSAY_ENV or defaults.environment")
	asJSON := fs.Bool("json", false, "print the problems on stdout as JSON")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay check [--env <env>] [--json] [selector...]\n")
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
	p, err := assay.Open(cwd, opts...)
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
	if *asJSON {
		if problems == nil {
			problems = assay.Problems{}
		}
		if err := writeJSON(stdout, struct {
			Problems assay.Problems `json:"problems"`
		}{problems}); err != nil {
			fmt.Fprintf(stderr, "assay: %v\n", err)
			return ExitFail
		}
		if problems.Blocking() {
			return ExitFail
		}
		return ExitOK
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

func reportCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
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
	dir, err := findRun(ref, opts)
	if err == nil {
		err = assay.Render(dir, assay.Format(*format), opts...)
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
func findRun(ref string, opts []assay.Option) (string, error) {
	if ref != "" {
		if _, err := os.Stat(filepath.Join(ref, evidence.EventsFile)); err == nil {
			return filepath.Abs(ref)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	p, err := assay.Open(cwd, opts...)
	if errors.Is(err, assay.ErrNoProject) && ref != "" {
		return "", fmt.Errorf("%w %q: it is not a run directory, and %v", assay.ErrUnknownRun, ref, err)
	}
	if err != nil {
		return "", err
	}
	return p.FindRun(ref)
}

// interruptible gives a context that the first SIGINT, or a SIGTERM,
// cancels, which interrupts the run. A second SIGINT kills the tunnels'
// processes, which would outlive assay, and then assay itself, at once, by
// SIGINT's default handling.
func interruptible() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	stop := make(chan struct{})
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			cancel()
		case <-stop:
			return
		}
		for {
			select {
			case sig := <-sigs:
				if sig != os.Interrupt {
					continue
				}
				assay.KillTunnels()
				signal.Reset(os.Interrupt)
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
				return
			case <-stop:
				return
			}
		}
	}()
	return ctx, func() {
		signal.Stop(sigs)
		close(stop)
		cancel()
	}
}

// tagList is a repeatable string flag.
type tagList []string

func (t *tagList) String() string     { return strings.Join(*t, ",") }
func (t *tagList) Set(v string) error { *t = append(*t, v); return nil }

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
	if noFlowRan(res) {
		fmt.Fprintln(w, zeroFlows)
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

// zeroFlows is the notice for a run that judged nothing, which still
// exits 0.
const zeroFlows = "0 flows ran: every selected flow was skipped, or none was selected"

// noFlowRan says a run that ended normally judged no flow at all.
func noFlowRan(res *assay.RunResult) bool {
	if res.Outcome != assay.OutcomeCompleted {
		return false
	}
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictSkipped {
			return false
		}
	}
	return true
}

// printJSON prints the run's summary as JSON on w, and the zero-flows
// notice on notices.
func printJSON(w io.Writer, res *assay.RunResult, notices io.Writer) error {
	s, err := assay.Summarize(res)
	if err != nil {
		return err
	}
	if noFlowRan(res) {
		fmt.Fprintln(notices, zeroFlows)
	}
	return writeJSON(w, s)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func catalogCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	fs := flag.NewFlagSet("assay catalog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	check := fs.Bool("check", false, "write nothing; exit 1 if .assay/CATALOG.md is missing or stale")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay catalog [--check]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "assay catalog: takes no arguments")
		return ExitUsage
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	p, err := assay.Open(cwd, opts...)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	file := p.CatalogLocation()
	if *check {
		state, err := p.CatalogState()
		if err != nil {
			fmt.Fprintf(stderr, "assay: %v\n", err)
			return ExitFail
		}
		if state != assay.CatalogFresh {
			hint := "run assay catalog and commit the result"
			if p.Private() {
				hint = "run assay catalog"
			}
			fmt.Fprintf(stderr, "assay: %s is %s: %s\n", file, state, hint)
			return ExitFail
		}
		fmt.Fprintf(stdout, "%s is fresh\n", file)
		return ExitOK
	}
	if err := p.WriteCatalog(); err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	fmt.Fprintf(stdout, "wrote %s\n", file)
	return ExitOK
}

func referenceCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	fs := flag.NewFlagSet("assay reference", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: assay reference [<section>]\n\nsections: %s\n", strings.Join(assay.ReferenceSections(opts...), ", "))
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
	out, err := assay.Reference(fs.Arg(0), opts...)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitUsage
	}
	if _, err := stdout.Write(out); err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	return ExitOK
}

// applyDashC removes the global -C <dir> (or -C=<dir>) from args, wherever it
// stands, and changes into the directory, so that every verb works there.
// With several, the last wins.
func applyDashC(args []string) ([]string, error) {
	var rest []string
	dir, set := "", false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			rest = append(rest, args[i:]...)
			i = len(args)
		case a == "-C":
			if i+1 >= len(args) {
				return nil, errors.New("-C needs a directory")
			}
			dir, set = args[i+1], true
			i++
		case strings.HasPrefix(a, "-C="):
			dir, set = strings.TrimPrefix(a, "-C="), true
		default:
			rest = append(rest, a)
		}
	}
	if set {
		if err := os.Chdir(dir); err != nil {
			return nil, fmt.Errorf("-C: %w", err)
		}
	}
	return rest, nil
}

func initCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("assay init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	private := fs.Bool("private", false, "keep the project in the repo's git directory, just for you")
	fs.Usage = func() { fmt.Fprint(stderr, "usage: assay [-C <dir>] init [--private]\n") }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "assay init: takes no arguments")
		return ExitUsage
	}
	scaffold := assay.Init
	if *private {
		scaffold = assay.InitPrivate
	}
	dir, err := scaffold(".")
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	fmt.Fprintf(stdout, "wrote %s; try assay check, then assay run\n", displayPath(dir))
	return ExitOK
}

// displayPath gives path relative to the working directory when it is
// under it, and absolute otherwise.
func displayPath(path string) string {
	cwd, err := os.Getwd()
	if err != nil {
		return path
	}
	if rel, err := filepath.Rel(cwd, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return path
}

func dirCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "assay dir: takes no arguments")
		return ExitUsage
	}
	p, err := assay.Open(".", opts...)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitFail
	}
	fmt.Fprintln(stdout, p.Dir())
	return ExitOK
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "assay version: takes no arguments")
		return ExitUsage
	}
	fmt.Fprintf(stdout, "assay %s\n", assay.Version())
	return ExitOK
}
