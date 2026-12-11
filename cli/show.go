package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

func showCmd(args []string, stdout, stderr io.Writer, opts []assay.Option) int {
	fs := flag.NewFlagSet("assay show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	runRef := fs.String("run", "", "the run to read: a run id or a run directory (default: the newest run)")
	asJSON := fs.Bool("json", false, "print the raw events as they are in events.jsonl")
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: assay show [--run <run>] [--json] <e42>\n")
		fs.PrintDefaults()
	}
	// Flags may follow the event, as in `assay show e42 --run <run>`.
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return ExitOK
			}
			return ExitUsage
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(rest) != 1 {
		fs.Usage()
		return ExitUsage
	}
	seq, err := parseSeq(rest[0])
	if err != nil {
		fmt.Fprintf(stderr, "assay: %v\n", err)
		return ExitUsage
	}
	dir, err := findRun(*runRef, opts)
	if err != nil {
		return showFail(stderr, err)
	}
	run, err := evidence.ReadRun(dir)
	if err != nil {
		return showFail(stderr, err)
	}
	events, err := showEvents(run, seq)
	if err != nil {
		return showFail(stderr, err)
	}
	if *asJSON {
		raw, err := rawLines(dir, events)
		if err != nil {
			return showFail(stderr, err)
		}
		for _, l := range raw {
			stdout.Write(l)
			fmt.Fprintln(stdout)
		}
		return ExitOK
	}
	for i, e := range events {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		if err := printEvent(stdout, run, e); err != nil {
			return showFail(stderr, err)
		}
	}
	return ExitOK
}

func showFail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "assay: %v\n", err)
	if errors.Is(err, assay.ErrUsage) {
		return ExitUsage
	}
	return ExitFail
}

var errUnknownEvent = fmt.Errorf("%w: no such event", assay.ErrUsage)

func parseSeq(s string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "e"), 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w: give an event as e<seq>, such as e42, not %q", assay.ErrUsage, s)
	}
	return n, nil
}

// showEvents gives the event with the seq, preceded by its call_started or
// followed by its call_finished when it is one half of a call.
func showEvents(run *evidence.Run, seq int64) ([]evidence.Event, error) {
	var found *evidence.Event
	for i := range run.Events {
		if run.Events[i].Seq == seq {
			found = &run.Events[i]
			break
		}
	}
	if found == nil {
		last := int64(0)
		if n := len(run.Events); n > 0 {
			last = run.Events[n-1].Seq
		}
		return nil, fmt.Errorf("%w e%d: the run has events e1 to e%d", errUnknownEvent, seq, last)
	}
	var started int64
	switch d := found.Payload.(type) {
	case *evidence.CallStartedData:
		started = found.Seq
	case *evidence.CallFinishedData:
		started = d.Call
	default:
		return []evidence.Event{*found}, nil
	}
	var out []evidence.Event
	for _, e := range run.Events {
		switch d := e.Payload.(type) {
		case *evidence.CallStartedData:
			if e.Seq == started {
				out = append(out, e)
			}
		case *evidence.CallFinishedData:
			if d.Call == started {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// rawLines gives the lines of events.jsonl that hold events.
func rawLines(dir string, events []evidence.Event) ([][]byte, error) {
	f, err := os.Open(filepath.Join(dir, evidence.EventsFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	want := map[int64]bool{}
	for _, e := range events {
		want[e.Seq] = true
	}
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<30)
	for sc.Scan() {
		var h struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal(sc.Bytes(), &h) == nil && want[h.Seq] {
			out = append(out, bytes.Clone(sc.Bytes()))
		}
	}
	return out, sc.Err()
}

// printEvent prints an event as indented JSON, followed by the body of
// each text artifact it refers to. A body is untrusted output from the
// system under test: one that is not valid UTF-8 is not shown, and the
// control characters of the rest are escaped.
func printEvent(w io.Writer, run *evidence.Run, e evidence.Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return err
	}
	pretty, err := json.MarshalIndent(generic, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "e%d %s\n%s\n", e.Seq, e.Type, pretty)
	var arts []evidence.Artifact
	collectArtifacts(generic, &arts)
	for _, a := range arts {
		if !a.Text {
			continue
		}
		body, err := run.ReadArtifact(a)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "\n--- %s (%d bytes) ---\n", a.Path, a.Size)
		if !utf8.Valid(body) {
			fmt.Fprintln(w, "(binary, not shown: the body is not valid UTF-8)")
			continue
		}
		fmt.Fprint(w, escapeControls(string(body)))
		if !bytes.HasSuffix(body, []byte("\n")) {
			fmt.Fprintln(w)
		}
	}
	return nil
}

func collectArtifacts(v any, out *[]evidence.Artifact) {
	switch v := v.(type) {
	case map[string]any:
		if p, ok := v["$artifact"].(string); ok {
			a := evidence.Artifact{Path: p}
			if f, ok := v["size"].(float64); ok {
				a.Size = int64(f)
			}
			a.SHA256, _ = v["sha256"].(string)
			a.ContentType, _ = v["content_type"].(string)
			a.Text, _ = v["text"].(bool)
			a.JSON, _ = v["json"].(bool)
			*out = append(*out, a)
			return
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectArtifacts(v[k], out)
		}
	case []any:
		for _, x := range v {
			collectArtifacts(x, out)
		}
	}
}

// escapeControls makes an untrusted body safe to print on a terminal: it
// writes C0 controls and DEL as \xNN and C1 controls as \uNNNN, keeping
// newlines, tabs and every other character as they are.
func escapeControls(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r <= 0x9f:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
