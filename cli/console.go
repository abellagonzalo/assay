package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// console prints the live console of a run on w, which is stderr: a line
// per pre-flight problem and per finished flow and, when verbose, per
// step and call. Colour is for a terminal only.
type console struct {
	w       io.Writer
	verbose bool
	colour  bool
}

func newConsole(w io.Writer, verbose bool) *console {
	return &console{w: w, verbose: verbose, colour: useColour(w, os.Getenv("NO_COLOR"))}
}

func (c *console) event(e evidence.Event) {
	switch e.Type {
	case evidence.PreflightProblem:
		fmt.Fprintln(c.w, e.Payload.(*evidence.ProblemData))
	case evidence.FlowFinished:
		ff := e.Payload.(*evidence.FlowFinishedData)
		fmt.Fprintf(c.w, "%s %s (%dms)\n", verdictWord(c.colour, ff.Verdict), e.Flow, *e.DurationMS)
	case evidence.StepStarted:
		if c.verbose && e.Step != "" {
			fmt.Fprintf(c.w, "  step: %s\n", e.Step)
		}
	case evidence.CallStarted:
		if c.verbose {
			cs := e.Payload.(*evidence.CallStartedData)
			fmt.Fprintf(c.w, "    call: %s.%s\n", cs.Surface, cs.Primitive)
		}
	case evidence.CallFinished:
		if cf := e.Payload.(*evidence.CallFinishedData); c.verbose && cf.Error != "" {
			fmt.Fprintf(c.w, "      failed: %s\n", cf.Error)
		}
	}
}

// debugf prints an engine diagnostic on w. Diagnostics are for whoever
// runs assay, and are never evidence.
func debugf(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, "debug: "+format+"\n", args...)
}

// verdictWord gives a verdict padded to a column, coloured when colour.
func verdictWord(colour bool, v assay.Verdict) string {
	word := fmt.Sprintf("%-7s", v)
	if !colour {
		return word
	}
	code := map[assay.Verdict]string{
		assay.VerdictPass: "32", assay.VerdictFail: "31", assay.VerdictError: "1;31", assay.VerdictSkipped: "33",
	}[v]
	return "\x1b[" + code + "m" + word + "\x1b[0m"
}

// useColour says whether to colour what is printed on w: only on a
// terminal, and never when NO_COLOR is set to anything.
func useColour(w io.Writer, noColor string) bool {
	return noColor == "" && isTerminal(w)
}

// isTerminal says whether w is a terminal, rather than a pipe, a file or
// /dev/null.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(fi, null)
}
