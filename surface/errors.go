package surface

import "fmt"

// Class is how a surface error maps to a verdict.
type Class int

// The error classes.
const (
	// ClassProtocol: the system answered, but not as hoped (non-zero exit,
	// HTTP status ≥ 400). Under check=True the flow fails; under check=False
	// it receives Result.
	ClassProtocol Class = iota + 1
	// ClassTransport: the system could not be reached (spawn, connect, DNS,
	// TLS). Always error, kind environment.
	ClassTransport
	// ClassAuthor: the flow used the primitive wrongly. Error, kind author.
	ClassAuthor
	// ClassCapExceeded: the result is over the surface type's cap. Error,
	// kind environment, with a hint; the result is never truncated.
	ClassCapExceeded
)

// Error is a classified surface error. Build one with Protocol, Transport,
// AuthorError or CapExceeded.
type Error struct {
	Class   Class
	Result  any    // Protocol: what check=False returns
	Code    string // AuthorError: a stable problem code
	Message string
	Hint    string
	Err     error // Transport: the underlying error
}

func (e *Error) Error() string {
	msg := e.Message
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	if e.Hint != "" {
		msg = fmt.Sprintf("%s (hint: %s)", msg, e.Hint)
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// Protocol reports that the system answered with a failure. Under check=True
// the flow fails citing msg; under check=False the flow receives result.
func Protocol(result any, msg string) error {
	return &Error{Class: ClassProtocol, Result: result, Message: msg}
}

// Transport reports that the system could not be reached.
func Transport(err error) error {
	return &Error{Class: ClassTransport, Err: err}
}

// AuthorError reports that the flow used the primitive wrongly.
func AuthorError(code, msg, hint string) error {
	return &Error{Class: ClassAuthor, Code: code, Message: msg, Hint: hint}
}

// CapExceeded reports a result over the surface type's cap. hint says how to
// narrow it.
func CapExceeded(msg, hint string) error {
	return &Error{Class: ClassCapExceeded, Message: msg, Hint: hint}
}
