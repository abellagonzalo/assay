// Package cli is the assay command line. A binary's main calls Main.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// Exit codes.
const (
	ExitOK        = 0  // every flow pass or skipped
	ExitFail      = 1  // any flow fail
	ExitError     = 2  // any flow error
	ExitPreflight = 3  // the run could not start: config or flow problems
	ExitUsage     = 64 // bad verb, flag or selection
)

const usage = `usage: assay <command> [arguments]

commands:
  run [--env <env>] [--run-id <id>] [--tag <tag>]... [selector...]
                  run flows against an environment (default: $ASSAY_ENV, then
                  defaults.environment) and record their evidence; --run-id
                  replays an earlier run's identity

selectors pick flows by id (checkout/pay), by path (.assay/flows/checkout/),
or by glob over ids (checkout/*, **); none picks every flow. --tag, repeatable,
keeps the flows with any of the given tags.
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
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay run [--env <env>] [--run-id <id>] [--tag <tag>]... [selector...]\n")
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
		return ExitPreflight
	}
	p, err := assay.Open(cwd)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitPreflight
	}
	flows, err := p.Select(fs.Args(), tags)
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		if errors.Is(err, assay.ErrUsage) {
			return ExitUsage
		}
		return ExitPreflight
	}
	res, err := p.Run(context.Background(), assay.RunOptions{
		Env:     *env,
		Flows:   flows,
		RunID:   *runID,
		OnEvent: func(e evidence.Event) { live(stderr, e) },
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

// tagList is a repeatable string flag.
type tagList []string

func (t *tagList) String() string     { return strings.Join(*t, ",") }
func (t *tagList) Set(v string) error { *t = append(*t, v); return nil }

// live prints a line on the console as each flow finishes.
func live(w io.Writer, e evidence.Event) {
	if e.Type != evidence.FlowFinished {
		return
	}
	ff := e.Payload.(*evidence.FlowFinishedData)
	fmt.Fprintf(w, "%-7s %s (%dms)\n", ff.Verdict, e.Flow, *e.DurationMS)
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
	fmt.Fprintf(w, "run %s %s against %s: %d pass, %d fail, %d error, %d skipped (%s)\n", res.RunID, res.Outcome, env,
		counts[assay.VerdictPass], counts[assay.VerdictFail], counts[assay.VerdictError], counts[assay.VerdictSkipped], dir)
}

// exitCode gives the most severe code the run's verdicts call for.
func exitCode(res *assay.RunResult) int {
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
