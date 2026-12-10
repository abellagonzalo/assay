// Package evidence reads the evidence of a run: the events.jsonl file the
// engine writes to each run directory. It is read-only; only the engine writes
// evidence.
package evidence

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/abellagonzalo/assay/internal/payload"
)

// SchemaVersion is the version of the event format this package reads and
// the engine writes.
const SchemaVersion = 1

// EventsFile is the name of the evidence file inside a run directory.
const EventsFile = "events.jsonl"

// Type names the kind of an event.
type Type string

// The event types.
const (
	RunStarted     Type = "run_started"
	RunFinished    Type = "run_finished"
	FlowStarted    Type = "flow_started"
	FlowFinished   Type = "flow_finished"
	PhaseStarted   Type = "phase_started"
	PhaseFinished  Type = "phase_finished"
	StepStarted    Type = "step_started"
	StepFinished   Type = "step_finished"
	Expect         Type = "expect"
	Log            Type = "log"
	Problem        Type = "problem"
	StepNotReached Type = "step_not_reached"
	CallStarted    Type = "call_started"
	CallFinished   Type = "call_finished"
	UID            Type = "uid"
	Clock          Type = "clock"
	// DeferRegistered records a cleanup registered with ctx.defer, and
	// CleanupFinished how it went; Finding records what a human should act
	// on that is not a verdict.
	DeferRegistered Type = "defer_registered"
	CleanupFinished Type = "cleanup_finished"
	Finding         Type = "finding"
	// PollStarted and PollFinished bracket a poll, and PollAttempt records
	// how each of its attempts went; the events of each attempt carry the
	// attempt's number.
	PollStarted  Type = "poll_started"
	PollAttempt  Type = "poll_attempt"
	PollFinished Type = "poll_finished"
	// PreflightProblem records one problem pre-flight found before any
	// flow started.
	PreflightProblem Type = "preflight_problem"
	// SecretResolved records one distinct ${…} reference pre-flight
	// resolved for the run.
	SecretResolved Type = "secret_resolved"
)

// Verdict is the outcome of one flow in a run.
type Verdict string

// The verdicts.
const (
	VerdictPass    Verdict = "pass"
	VerdictFail    Verdict = "fail"
	VerdictError   Verdict = "error"
	VerdictSkipped Verdict = "skipped"
)

// ErrorKind says who can fix an error verdict: the author (fix the flow) or
// a human with access to the environment.
type ErrorKind string

// The error kinds.
const (
	KindAuthor      ErrorKind = "author"
	KindEnvironment ErrorKind = "environment"
)

// Outcome is how a run ended.
type Outcome string

// The run outcomes: every selected flow got a verdict of its own; the
// run was cut short, by its timeout or an interrupt, and the flows it did
// not reach were skipped; or pre-flight found a problem that blocks the
// run, and every flow was skipped without starting.
const (
	OutcomeCompleted       Outcome = "completed"
	OutcomeAborted         Outcome = "aborted"
	OutcomePreflightFailed Outcome = "preflight_failed"
)

// Event is one entry in a run's evidence. Seq numbers events from 1 in the
// order they happened. Flow, Phase and Step give the context the event
// happened in, when it has one. Payload holds the fields specific to Type,
// as one of the *Data types of this package, or nil for types without any.
type Event struct {
	Seq        int64
	TS         time.Time
	Type       Type
	Flow       string
	Phase      string
	Step       string
	Attempt    int
	DurationMS *int64
	Payload    any
}

// RunStartedData is the payload of a run_started event: what it takes to
// reproduce the run. EngineVersion is the version of the assay module the
// binary was built with. Git is the commit the repo was at, if it is a git
// repo. Seed is what every flow's ctx.random seed derives from, with the
// flow's id: the run id, so that a replay makes the same choices. Args are
// the command-line arguments the run was started with. RerunOf is the id
// of the earlier run this one reruns the failed flows of, if it is a
// rerun. ConfigFiles are the config files that contributed to the run,
// relative to the repo root, and Config is the effective config they make once merged; both
// are empty when the config could not be read at all. SurfaceTypes are
// the surface types the binary registers, and Sources each file the run
// loads (for now, its flows) with its sha256.
type RunStartedData struct {
	Schema        int            `json:"schema"`
	EngineVersion string         `json:"engine_version"`
	Git           *Git           `json:"git,omitempty"`
	RunID         string         `json:"run_id"`
	Env           string         `json:"env,omitempty"`
	RerunOf       string         `json:"rerun_of,omitempty"`
	Seed          string         `json:"seed"`
	Args          []string       `json:"args,omitempty"`
	Flows         []string       `json:"flows"`
	ConfigFiles   []string       `json:"config_files,omitempty"`
	Config        map[string]any `json:"config,omitempty"`
	SurfaceTypes  []SurfaceType  `json:"surface_types"`
	Sources       []Source       `json:"sources"`
}

// Git is the commit a repo was at, and whether its working tree had
// changes, tracked or not, that the commit does not hold.
type Git struct {
	Commit string `json:"commit"`
	Dirty  bool   `json:"dirty"`
}

// SurfaceType is a registered surface type and its version.
type SurfaceType struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Source is a file a run loaded, relative to the repo root, and its
// sha256 in hex.
type Source struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// SecretResolvedData is the payload of a secret_resolved event: where a
// reference's value came from and whether it resolved. Arg is the
// variable's name, the command's text or the file's path. The value is
// never recorded, nor anything derived from it.
type SecretResolvedData struct {
	Source   string `json:"source"`
	Arg      string `json:"arg"`
	Resolved bool   `json:"resolved"`
}

// RunFinishedData is the payload of a run_finished event. Reason says why
// an aborted run was cut short: which timeout fired, or "interrupted".
// Redactions counts, for every label a value was registered for
// redaction under, how many times its values were redacted from the
// evidence: a named secret's name, a reference such as ${env:TOKEN},
// ctx.redact, or the surface and primitive that registered a value,
// such as api.with_headers. A label whose values were never redacted
// counts 0.
type RunFinishedData struct {
	Outcome    Outcome        `json:"outcome"`
	Reason     string         `json:"reason,omitempty"`
	Redactions map[string]int `json:"redactions,omitempty"`
}

// FlowStartedData is the payload of a flow_started event. Seed is the
// seed of the flow's ctx.random, derived from the run id and the flow id,
// in hex.
type FlowStartedData struct {
	Description string `json:"description"`
	Seed        string `json:"seed"`
}

// UIDData is the payload of a uid event: a name the flow minted with
// ctx.uid, and the prefix it asked for.
type UIDData struct {
	UID    string `json:"uid"`
	Prefix string `json:"prefix"`
}

// ClockData is the payload of a clock event: the wall-clock time ctx.now()
// returned to the flow.
type ClockData struct {
	Time time.Time `json:"time"`
}

// DeferRegisteredData is the payload of a defer_registered event: a
// cleanup a flow registered with ctx.defer. Name is the callable's
// qualified name; Args and Kwargs are the arguments it will be called
// with. File (relative to the repo root), Line and Col locate the
// ctx.defer call.
type DeferRegisteredData struct {
	Name string `json:"name"`
	// Args is a list and Kwargs a dict, each an Artifact instead when its
	// JSON takes over 64 KiB: a flow can pass any number of them.
	Args   any    `json:"args"`
	Kwargs any    `json:"kwargs,omitempty"`
	File   string `json:"file"`
	Line   int32  `json:"line"`
	Col    int32  `json:"col"`
}

// CleanupOutcome is how a cleanup went.
type CleanupOutcome string

// The cleanup outcomes: the cleanup returned, it failed, it was cut short
// when the cleanup grace budget ran out, or it was never called because
// the budget had run out.
const (
	CleanupOK          CleanupOutcome = "ok"
	CleanupFailed      CleanupOutcome = "cleanup_failed"
	CleanupNotFinished CleanupOutcome = "not_finished"
	CleanupNotRun      CleanupOutcome = "not_run"
)

// CleanupFinishedData is the payload of a cleanup_finished event. Defer is
// the seq of the cleanup's defer_registered. Error says why a cleanup
// failed or did not run.
type CleanupFinishedData struct {
	Defer   int64          `json:"defer"`
	Outcome CleanupOutcome `json:"outcome"`
	Error   string         `json:"error,omitempty"`
}

// FindingData is the payload of a finding event: something a human should
// act on that never changes a verdict. A cleanup that failed or did not
// run gives one that cites, in Defer and Cleanup, its defer_registered and
// cleanup_finished events, and lists in Leftovers the uids the flow minted
// that appear in the cleanup's arguments: the data it may have left
// behind.
type FindingData struct {
	Message   string         `json:"message"`
	Defer     int64          `json:"defer,omitempty"`
	Cleanup   int64          `json:"cleanup,omitempty"`
	Outcome   CleanupOutcome `json:"outcome,omitempty"`
	Leftovers []string       `json:"leftovers,omitempty"`
}

// FlowFinishedData is the payload of a flow_finished event. Reason explains
// a verdict other than pass.
type FlowFinishedData struct {
	Verdict Verdict   `json:"verdict"`
	Reason  string    `json:"reason,omitempty"`
	Kind    ErrorKind `json:"kind,omitempty"` // set for error verdicts
}

// StepStartedData is the payload of a step_started event. An implicit
// step is the untitled one the engine opens for work done in verify before
// its first ctx.step. A step_not_reached event names, in its Step, a
// titled step verify did not reach because it ended early.
type StepStartedData struct {
	Implicit bool `json:"implicit,omitempty"`
}

// LogData is the payload of a log event: a message the flow recorded with
// ctx.log, and the data it attached, if any.
type LogData struct {
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Severity says whether a problem blocks: errors do, warnings and hints
// never do.
type Severity string

// The severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityHint    Severity = "hint"
)

// ProblemData is the payload of a problem or preflight_problem event: a
// coded, located issue the engine found while running a flow or, for
// preflight_problem, before any flow started. Code is stable; File (relative
// to the repo root), Line and Col locate the cause.
type ProblemData struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	File     string   `json:"file,omitempty"`
	Line     int32    `json:"line,omitempty"`
	Col      int32    `json:"col,omitempty"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint,omitempty"`
}

// String gives the problem as one line, file:line:col: severity code:
// message, then its hint, if any, on an indented line.
func (p ProblemData) String() string {
	var b strings.Builder
	if p.File != "" {
		b.WriteString(p.File)
		if p.Line > 0 {
			fmt.Fprintf(&b, ":%d", p.Line)
			if p.Col > 0 {
				fmt.Fprintf(&b, ":%d", p.Col)
			}
		}
		b.WriteString(": ")
	}
	fmt.Fprintf(&b, "%s %s: %s", p.Severity, p.Code, p.Message)
	if p.Hint != "" {
		b.WriteString("\n    hint: " + p.Hint)
	}
	return b.String()
}

// CallStartedData is the payload of a call_started event: one call of a
// surface's primitive, with the arguments the flow passed.
type CallStartedData struct {
	Surface   string         `json:"surface"`
	Type      string         `json:"surface_type"`
	Primitive string         `json:"primitive"`
	Args      map[string]any `json:"args"`
}

// CallFinishedData is the payload of a call_finished event. Call is the seq
// of its call_started. Result is the value the call returned, also when it
// failed with a protocol error. Detail is exchange detail the surface type
// recorded, such as the argv actually run. Error describes a call that did
// not succeed.
type CallFinishedData struct {
	Call   int64          `json:"call"`
	Result any            `json:"result,omitempty"`
	Detail map[string]any `json:"detail,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// ExpectData is the payload of an expect event: one expectation, the value
// it observed in full, and whether it held. Message explains a failure;
// Paths lists, for a failed to_equal, the paths where actual and expected
// differ, up to 100; PathsOmitted counts the others. Every expect event is
// an expectation the flow judged; a poll's attempts are recorded as
// poll_attempt events instead.
type ExpectData struct {
	Label        string   `json:"label"`
	Matcher      string   `json:"matcher"`
	Negated      bool     `json:"negated,omitempty"` // the matcher was reached through .not_
	Expected     any      `json:"expected"`
	Actual       any      `json:"actual"`
	OK           bool     `json:"ok"`
	Message      string   `json:"message,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	PathsOmitted int      `json:"paths_omitted,omitempty"`
	// Call is the seq of the call_started of the call whose result held
	// the judged value, or 0 when no call's result provably held it. It
	// is recorded only on a failed expectation.
	Call int64 `json:"call,omitempty"`
	// File (relative to the repo root), Line and Col locate the matcher
	// call, and Stack is the Starlark call stack there, innermost first,
	// each frame as file:line:col in function.
	File  string   `json:"file,omitempty"`
	Line  int32    `json:"line,omitempty"`
	Col   int32    `json:"col,omitempty"`
	Stack []string `json:"stack,omitempty"`
}

// PollStartedData is the payload of a poll_started event: how long the
// poll may wait, how long it waits between attempts, and whether running
// out fails the flow.
type PollStartedData struct {
	Timeout  string `json:"timeout"`
	Interval string `json:"interval"`
	Check    bool   `json:"check"`
}

// PollOutcome is how a poll ended.
type PollOutcome string

// The poll outcomes: an attempt matched, the poll ran out of time, or an
// error in its callbacks ended it at once.
const (
	PollMatched   PollOutcome = "matched"
	PollExhausted PollOutcome = "exhausted"
	PollError     PollOutcome = "error"
)

// PollAttemptData is the payload of a poll_attempt event: how one attempt
// of a poll went. Poll is the seq of its poll_started and ElapsedMS is the
// time since the poll started. Exactly one of Value,
// the short form of what the poll's fn returned, and Failure, why a
// surface call in fn failed, is set. Calls are the seqs of the
// call_started events made during the attempt. The attempt's number,
// counted from 1, is the event's Attempt, as for every event made during
// the attempt.
type PollAttemptData struct {
	Poll      int64   `json:"poll"`
	ElapsedMS int64   `json:"elapsed_ms"`
	Matched   bool    `json:"matched"`
	Value     string  `json:"value,omitempty"`
	Failure   string  `json:"failure,omitempty"`
	Calls     []int64 `json:"calls"`
}

// PollFinishedData is the payload of a poll_finished event. Poll is the
// seq of its poll_started; Attempts counts the attempts made and Value is
// the short form of what the last one returned.
type PollFinishedData struct {
	Poll     int64       `json:"poll"`
	Outcome  PollOutcome `json:"outcome"`
	Attempts int         `json:"attempts"`
	Value    string      `json:"value,omitempty"`
	Error    string      `json:"error,omitempty"`
}

func newPayload(t Type) any {
	switch t {
	case RunStarted:
		return &RunStartedData{}
	case RunFinished:
		return &RunFinishedData{}
	case FlowStarted:
		return &FlowStartedData{}
	case FlowFinished:
		return &FlowFinishedData{}
	case StepStarted:
		return &StepStartedData{}
	case Expect:
		return &ExpectData{}
	case Log:
		return &LogData{}
	case Problem, PreflightProblem:
		return &ProblemData{}
	case SecretResolved:
		return &SecretResolvedData{}
	case CallStarted:
		return &CallStartedData{}
	case CallFinished:
		return &CallFinishedData{}
	case UID:
		return &UIDData{}
	case Clock:
		return &ClockData{}
	case DeferRegistered:
		return &DeferRegisteredData{}
	case CleanupFinished:
		return &CleanupFinishedData{}
	case Finding:
		return &FindingData{}
	case PollStarted:
		return &PollStartedData{}
	case PollAttempt:
		return &PollAttemptData{}
	case PollFinished:
		return &PollFinishedData{}
	}
	return nil
}

type envelope struct {
	Seq        int64     `json:"seq"`
	TS         time.Time `json:"ts"`
	Type       Type      `json:"type"`
	Flow       string    `json:"flow,omitempty"`
	Phase      string    `json:"phase,omitempty"`
	Step       string    `json:"step,omitempty"`
	Attempt    int       `json:"attempt,omitempty"`
	DurationMS *int64    `json:"duration_ms,omitempty"`
}

// MarshalJSON writes the event as one flat JSON object: the envelope fields
// followed by the payload's fields.
func (e Event) MarshalJSON() ([]byte, error) {
	head, err := json.Marshal(envelope{e.Seq, e.TS, e.Type, e.Flow, e.Phase, e.Step, e.Attempt, e.DurationMS})
	if err != nil {
		return nil, err
	}
	if e.Payload == nil {
		return head, nil
	}
	body, err := json.Marshal(e.Payload)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(body, []byte("{}")) {
		return head, nil
	}
	out := append(head[:len(head)-1], ',')
	return append(out, body[1:]...), nil
}

// UnmarshalJSON reads an event written by MarshalJSON.
func (e *Event) UnmarshalJSON(data []byte) error {
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	*e = Event{Seq: env.Seq, TS: env.TS, Type: env.Type, Flow: env.Flow, Phase: env.Phase, Step: env.Step, Attempt: env.Attempt, DurationMS: env.DurationMS}
	if p := newPayload(env.Type); p != nil {
		if err := json.Unmarshal(data, p); err != nil {
			return fmt.Errorf("%s payload: %w", env.Type, err)
		}
		payload.Map(p, readArtifact)
		e.Payload = p
	}
	return nil
}

// ArtifactsDir is the directory inside a run directory that holds its
// artifacts.
const ArtifactsDir = "artifacts"

// Artifact refers to a value the engine stored in a file of its own
// rather than in an event: text over 64 KiB, any bytes that are not UTF-8
// text, and any list or dict whose JSON takes over 64 KiB. Nothing is ever
// truncated; the file holds the whole value.
// Path is relative to the run directory, so a run directory can be moved.
// In an event it is written as a JSON object whose "$artifact" key holds
// Path; reading an event gives an Artifact wherever one was written. So
// that no other value is taken for one, the engine writes every map key
// that starts with "$" with one more, which reading removes.
type Artifact struct {
	Path        string `json:"$artifact"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
	// Text says the value was text (a string); otherwise it was bytes.
	Text bool `json:"text,omitempty"`
	// JSON says the value was a list or a dict, stored as JSON; Run.ReadValue
	// reads it back.
	JSON bool `json:"json,omitempty"`
}

// readArtifact gives the Artifact a JSON object read from an event refers
// to or, for any other object, the object with the "$" the engine added
// before each key that starts with one removed.
func readArtifact(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	p, ok := m["$artifact"].(string)
	if !ok {
		out := make(map[string]any, len(m))
		for k, x := range m {
			out[strings.TrimPrefix(k, "$")] = x
		}
		return out
	}
	a := Artifact{Path: p}
	a.Size, _ = jsonInt(m["size"])
	a.SHA256, _ = m["sha256"].(string)
	a.ContentType, _ = m["content_type"].(string)
	a.Text, _ = m["text"].(bool)
	a.JSON, _ = m["json"].(bool)
	return a
}

func jsonInt(v any) (int64, bool) {
	f, ok := v.(float64)
	return int64(f), ok
}

// ReadArtifact reads the file a refers to and checks that it holds what a
// says: its size and sha256.
func (r *Run) ReadArtifact(a Artifact) ([]byte, error) {
	clean := path.Clean(a.Path)
	if path.IsAbs(clean) || !strings.HasPrefix(clean, ArtifactsDir+"/") {
		return nil, fmt.Errorf("artifact %q is not under %s/ in the run directory", a.Path, ArtifactsDir)
	}
	data, err := os.ReadFile(filepath.Join(r.Dir, filepath.FromSlash(clean)))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != a.Size || hex.EncodeToString(sum[:]) != a.SHA256 {
		return nil, fmt.Errorf("artifact %s: holds %d bytes with sha256 %x, want %d bytes with sha256 %s", a.Path, len(data), sum, a.Size, a.SHA256)
	}
	return data, nil
}

// ReadValue reads the list or dict a refers to, as reading an event gives
// it: with an Artifact wherever a value inside it was stored on its own.
func (r *Run) ReadValue(a Artifact) (any, error) {
	if !a.JSON {
		return nil, fmt.Errorf("artifact %s holds no list or dict", a.Path)
	}
	data, err := r.ReadArtifact(a)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("artifact %s: %w", a.Path, err)
	}
	return payload.Value(v, readArtifact), nil
}

// Run is the evidence of one run, read from its run directory.
type Run struct {
	Dir    string
	Events []Event
}

// ReadRun reads the evidence in the run directory dir.
func ReadRun(dir string) (*Run, error) {
	f, err := os.Open(filepath.Join(dir, EventsFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	events, err := ReadEvents(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, EventsFile), err)
	}
	return &Run{Dir: dir, Events: events}, nil
}

// ReadEvents reads events in the events.jsonl format, one JSON object per
// line. The engine ends every event with a newline, so a last line without
// one that does not parse is the event an incomplete run was cut off
// writing: it is ignored, and the events before it are a valid prefix.
func ReadEvents(r io.Reader) ([]Event, error) {
	var events []Event
	br := bufio.NewReaderSize(r, 64*1024)
	for line := 1; ; line++ {
		data, err := br.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return events, err
		}
		if len(bytes.TrimSpace(data)) > 0 {
			var e Event
			if perr := json.Unmarshal(data, &e); perr != nil {
				if err == io.EOF {
					return events, nil
				}
				return events, fmt.Errorf("line %d: %w", line, perr)
			}
			events = append(events, e)
		}
		if err == io.EOF {
			return events, nil
		}
	}
}
