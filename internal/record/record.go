// Package record writes a run's evidence: it numbers, timestamps and appends
// events to events.jsonl as they happen.
package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/abellagonzalo/assay/evidence"
)

// Recorder appends events to one run's events.jsonl. It is not safe for
// concurrent use; flows run sequentially.
type Recorder struct {
	f       *os.File
	seq     int64
	onEvent func(evidence.Event)
	err     error

	// Current context, stamped on every event.
	Flow, Phase, Step string
	Attempt           int
}

// Create creates events.jsonl in runDir. onEvent, if not nil, sees each event
// after it is written.
func Create(runDir string, onEvent func(evidence.Event)) (*Recorder, error) {
	f, err := os.OpenFile(filepath.Join(runDir, evidence.EventsFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Recorder{f: f, onEvent: onEvent}, nil
}

// Emit records an event of type t with the current context and returns its
// seq.
func (r *Recorder) Emit(t evidence.Type, payload any) int64 {
	return r.write(evidence.Event{Type: t, Payload: payload})
}

// Finish records a *_finished event whose matching *_started happened at
// start, and returns its seq; start must carry a monotonic clock reading
// (from time.Now).
func (r *Recorder) Finish(t evidence.Type, start time.Time, payload any) int64 {
	ms := time.Since(start).Milliseconds()
	return r.write(evidence.Event{Type: t, DurationMS: &ms, Payload: payload})
}

func (r *Recorder) write(e evidence.Event) int64 {
	r.seq++
	e.Seq = r.seq
	e.TS = time.Now().UTC()
	e.Flow, e.Phase, e.Step, e.Attempt = r.Flow, r.Phase, r.Step, r.Attempt
	line, err := json.Marshal(e)
	if err == nil {
		_, err = r.f.Write(append(line, '\n'))
	}
	if err != nil && r.err == nil {
		r.err = err
	}
	if r.onEvent != nil {
		r.onEvent(e)
	}
	return e.Seq
}

// Sync flushes written events to stable storage.
func (r *Recorder) Sync() {
	if err := r.f.Sync(); err != nil && r.err == nil {
		r.err = err
	}
}

// Close closes the file and returns the first write error, if any.
func (r *Recorder) Close() error {
	if err := r.f.Close(); err != nil && r.err == nil {
		r.err = err
	}
	return r.err
}
