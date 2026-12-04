// Package record writes a run's evidence: it numbers, timestamps and appends
// events to events.jsonl as they happen.
package record

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/payload"
	"github.com/abellagonzalo/assay/internal/redact"
)

// TextLimit is the longest text an event holds; longer text, and any
// bytes that are not UTF-8 text, are stored as artifacts.
const TextLimit = 64 << 10

// Recorder appends events to one run's events.jsonl. It is not safe for
// concurrent use; flows run sequentially.
type Recorder struct {
	dir     string
	f       *os.File
	seq     int64
	onEvent func(evidence.Event)
	err     error

	// Redactor redacts every event before it is written, and so every
	// artifact stored from it.
	Redactor *redact.Redactor

	// Current context, stamped on every event.
	Flow, Phase, Step string
	Attempt           int
}

// Create creates events.jsonl in runDir. onEvent, if not nil, sees each event
// after it is written. Every event is redacted by redactor before it is
// written.
func Create(runDir string, redactor *redact.Redactor, onEvent func(evidence.Event)) (*Recorder, error) {
	f, err := os.OpenFile(filepath.Join(runDir, evidence.EventsFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &Recorder{dir: runDir, f: f, onEvent: onEvent, Redactor: redactor}, nil
}

// Emit records an event of type t with the current context and returns its
// seq.
func (r *Recorder) Emit(t evidence.Type, payload any) int64 {
	return r.EmitWith(r.Redactor, t, payload)
}

// EmitWith is Emit redacting the event with redactor in place of the
// Recorder's own, such as one that also treats a call's own keys as
// sensitive.
func (r *Recorder) EmitWith(redactor *redact.Redactor, t evidence.Type, payload any) int64 {
	return r.write(redactor, evidence.Event{Type: t, Payload: payload})
}

// Finish records a *_finished event whose matching *_started happened at
// start, and returns its seq; start must carry a monotonic clock reading
// (from time.Now).
func (r *Recorder) Finish(t evidence.Type, start time.Time, payload any) int64 {
	return r.FinishWith(r.Redactor, t, start, payload)
}

// FinishWith is Finish redacting the event with redactor in place of the
// Recorder's own, such as one that also treats a call's own keys as
// sensitive.
func (r *Recorder) FinishWith(redactor *redact.Redactor, t evidence.Type, start time.Time, payload any) int64 {
	ms := time.Since(start).Milliseconds()
	return r.write(redactor, evidence.Event{Type: t, DurationMS: &ms, Payload: payload})
}

func (r *Recorder) write(redactor *redact.Redactor, e evidence.Event) int64 {
	r.seq++
	e.Seq = r.seq
	e.TS = time.Now().UTC()
	e.Flow, e.Phase, e.Step, e.Attempt = r.Flow, r.Phase, r.Step, r.Attempt
	e = redactor.Value(e).(evidence.Event)
	e.Payload = r.externalize(e.Payload)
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

// externalize gives a copy of the payload p points to in which every text
// over TextLimit, every string and all bytes that are not UTF-8 text (which
// JSON cannot hold unchanged), and every list or dict whose JSON takes over
// TextLimit, are stored as artifacts and replaced by references to them.
// Bytes that are UTF-8 text are recorded as text, and map keys starting
// with "$" get one more. The producer's payload is left as it was.
func (r *Recorder) externalize(p any) any {
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return p
	}
	c := reflect.New(v.Elem().Type())
	c.Elem().Set(v.Elem())
	s := c.Elem()
	r.cutPlain(s)
	for i := range s.NumField() {
		f := s.Field(i)
		if !f.CanSet() || !payload.Dynamic(f.Type()) || f.IsZero() {
			continue
		}
		// A field typed as a dict or list must stay one, so only what it
		// holds can be stored. Such fields are bounded by what the engine
		// declares (a primitive's parameters, a surface type's detail, the
		// config file), not by a flow's values.
		switch x := f.Interface().(type) {
		case map[string]any:
			if f.Kind() == reflect.Map {
				m := make(map[string]any, len(x))
				for k, e := range x {
					m[k] = payload.Value(e, r.value)
				}
				f.Set(reflect.ValueOf(escapeKeys(m)))
				continue
			}
		case []any:
			if f.Kind() == reflect.Slice {
				l := make([]any, len(x))
				for i, e := range x {
					l[i] = payload.Value(e, r.value)
				}
				f.Set(reflect.ValueOf(l))
				continue
			}
		}
		if out := payload.Value(f.Interface(), r.value); out == nil {
			f.SetZero()
		} else {
			f.Set(reflect.ValueOf(out))
		}
	}
	return c.Interface()
}

// value gives what an event holds for x, a value inside a payload's dynamic
// field whose own values have been given already.
func (r *Recorder) value(x any) any {
	switch x := x.(type) {
	case string:
		if len(x) > TextLimit || !utf8.ValidString(x) {
			return r.store([]byte(x), textArtifact)
		}
	case []byte:
		if utf8.Valid(x) {
			if len(x) > TextLimit {
				return r.store(x, textArtifact)
			}
			return string(x)
		}
		return r.store(x, bytesArtifact)
	case map[string]any:
		return r.storeIfLarge(escapeKeys(x))
	case []any:
		return r.storeIfLarge(x)
	}
	return x
}

// storeIfLarge stores the list or dict x as a JSON artifact if its JSON
// takes over TextLimit, and gives the reference to it; otherwise it gives
// x. The lists and dicts inside x were stored already if they were large,
// so each value is written once.
func (r *Recorder) storeIfLarge(x any) any {
	data, err := json.Marshal(x)
	if err != nil || len(data) <= TextLimit {
		return x // a value JSON cannot hold fails the event's own encoding
	}
	return r.store(data, jsonArtifact)
}

// artifactKind is what an artifact holds.
type artifactKind int

const (
	textArtifact  artifactKind = iota // a string
	bytesArtifact                     // bytes
	jsonArtifact                      // a list or dict, as JSON
)

// escapeKeys gives m with one more "$" before each key that starts with
// one, so that no value a flow or surface produced reads back as an
// artifact reference.
func escapeKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if strings.HasPrefix(k, "$") {
			k = "$" + k
		}
		out[k] = v
	}
	return out
}

// store writes data to a file under artifacts/, named by its sha256 so
// that the same value is stored once, and gives the reference to it.
func (r *Recorder) store(data []byte, kind artifactKind) evidence.Artifact {
	sum := sha256.Sum256(data)
	a := evidence.Artifact{Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	ext := ".bin"
	switch kind {
	case jsonArtifact:
		ext, a.ContentType, a.JSON = ".json", "application/json", true
	case textArtifact:
		a.Text = true
		if utf8.Valid(data) {
			ext = ".txt"
		}
	}
	if a.ContentType == "" {
		a.ContentType = http.DetectContentType(data)
	}
	a.Path = path.Join(evidence.ArtifactsDir, a.SHA256+ext)
	if err := r.writeArtifact(filepath.Join(r.dir, filepath.FromSlash(a.Path)), data); err != nil && r.err == nil {
		r.err = err
	}
	return a
}

// writeArtifact writes data to file, durably, unless it exists already.
func (r *Recorder) writeArtifact(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// CutPrefix is how much of a plain text field over TextLimit stays in the
// event.
const CutPrefix = 4 << 10

// cutPlain stores, in the struct v (a copy the producer does not hold),
// every text over TextLimit in a plain string field, such as a message, a
// reason or an error, as an artifact, and keeps in the field its first
// CutPrefix bytes followed by the artifact's path. Such fields hold the
// engine's own words and an author's messages, never a value: dynamic
// fields are externalize's.
func (r *Recorder) cutPlain(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		if s := v.String(); len(s) > TextLimit && v.CanSet() {
			v.SetString(r.storeAndCut(s))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() && !payload.Dynamic(f.Type()) {
				r.cutPlain(f)
			}
		}
	case reflect.Pointer:
		if !v.IsNil() && v.Elem().Kind() == reflect.Struct && v.CanSet() {
			c := reflect.New(v.Elem().Type())
			c.Elem().Set(v.Elem())
			r.cutPlain(c.Elem())
			v.Set(c)
		}
	case reflect.Slice:
		if k := v.Type().Elem().Kind(); v.Len() > 0 && v.CanSet() && (k == reflect.String || k == reflect.Struct || k == reflect.Pointer) {
			c := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(c, v)
			for i := range c.Len() {
				r.cutPlain(c.Index(i))
			}
			v.Set(c)
		}
	}
}

// storeAndCut stores s as an artifact and gives its first CutPrefix bytes,
// cut on a character boundary, with its size and the artifact's path.
func (r *Recorder) storeAndCut(s string) string {
	a := r.store([]byte(s), textArtifact)
	n := CutPrefix
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s… [%d bytes in all, stored whole in %s]", s[:n], len(s), a.Path)
}
