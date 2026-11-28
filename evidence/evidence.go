// Package evidence reads the evidence of a run: the events.jsonl file the
// engine writes to each run directory. It is read-only; only the engine writes
// evidence.
package evidence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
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
	RunStarted    Type = "run_started"
	RunFinished   Type = "run_finished"
	FlowStarted   Type = "flow_started"
	FlowFinished  Type = "flow_finished"
	PhaseStarted  Type = "phase_started"
	PhaseFinished Type = "phase_finished"
	StepStarted   Type = "step_started"
	StepFinished  Type = "step_finished"
	Expect        Type = "expect"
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

// Outcome is how a run ended.
type Outcome string

// The run outcomes.
const (
	OutcomeCompleted Outcome = "completed"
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
	DurationMS *int64
	Payload    any
}

// RunStartedData is the payload of a run_started event.
type RunStartedData struct {
	Schema int      `json:"schema"`
	RunID  string   `json:"run_id"`
	Flows  []string `json:"flows"`
}

// RunFinishedData is the payload of a run_finished event.
type RunFinishedData struct {
	Outcome Outcome `json:"outcome"`
}

// FlowStartedData is the payload of a flow_started event.
type FlowStartedData struct {
	Description string `json:"description"`
}

// FlowFinishedData is the payload of a flow_finished event. Reason explains
// a verdict other than pass.
type FlowFinishedData struct {
	Verdict Verdict `json:"verdict"`
	Reason  string  `json:"reason,omitempty"`
}

// ExpectData is the payload of an expect event: one expectation, the value
// it observed in full, and whether it held.
type ExpectData struct {
	Label    string `json:"label"`
	Matcher  string `json:"matcher"`
	Expected any    `json:"expected"`
	Actual   any    `json:"actual"`
	OK       bool   `json:"ok"`
	Message  string `json:"message,omitempty"`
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
	case Expect:
		return &ExpectData{}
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
	DurationMS *int64    `json:"duration_ms,omitempty"`
}

// MarshalJSON writes the event as one flat JSON object: the envelope fields
// followed by the payload's fields.
func (e Event) MarshalJSON() ([]byte, error) {
	head, err := json.Marshal(envelope{e.Seq, e.TS, e.Type, e.Flow, e.Phase, e.Step, e.DurationMS})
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
	*e = Event{Seq: env.Seq, TS: env.TS, Type: env.Type, Flow: env.Flow, Phase: env.Phase, Step: env.Step, DurationMS: env.DurationMS}
	if p := newPayload(env.Type); p != nil {
		if err := json.Unmarshal(data, p); err != nil {
			return fmt.Errorf("%s payload: %w", env.Type, err)
		}
		e.Payload = p
	}
	return nil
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
// line.
func ReadEvents(r io.Reader) ([]Event, error) {
	var events []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for line := 1; sc.Scan(); line++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return events, fmt.Errorf("line %d: %w", line, err)
		}
		events = append(events, e)
	}
	return events, sc.Err()
}
