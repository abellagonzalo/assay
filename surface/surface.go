// Package surface is the extension point for surface types. A surface type
// declares its config, how to open it per run, and the primitives it offers
// flows; the engine does everything else (Starlark conversion, check=,
// timeout=, redact= and title=, call events) the same way for every surface type. The built-in
// surface types under surfaces/ use only this package.
package surface

import (
	"context"
	"fmt"
	"io"
	"path"
)

// Type is a surface type, such as terminal or http.
type Type struct {
	// Name is the type name config uses: `surfaces: {x: {type: <Name>}}`.
	Name string
	// Version is the surface type's own version.
	Version string
	// Config is a zero value of the struct a binding decodes into. Its fields
	// are tagged `assay:"<key>[,required]"`, with optional `desc:"…"` and
	// `default:"…"` tags. Supported field types are string, bool, int,
	// float64, time.Duration, []string, map[string]string and nested structs
	// tagged the same way, which config writes as a mapping. Keys the struct
	// does not declare are config errors.
	//
	// A top-level string field tagged `assay:"<key>,endpoint"` (the options
	// combine, e.g. "dsn,required,endpoint") is an endpoint field: a binding
	// may then set via to reach the surface through a tunnel the engine
	// opens, writing {endpoint} in that field. The engine merges, resolves
	// ${…} and replaces {endpoint} before decoding, so Open sees only final
	// values. A type without an endpoint field cannot take via.
	Config any
	// Open opens the surface for one run, for a binding whose config has been
	// merged and decoded.
	Open func(ctx context.Context, b Binding) (Instance, error)
	// Primitives are the operations the surface type offers flows.
	Primitives []Primitive
}

// Binding is what Open receives: how the selected environment reaches one
// surface.
type Binding struct {
	// Surface is the surface's name in config, e.g. "shell".
	Surface string
	// Root is the repo root: the directory holding .assay/ or, for a
	// private project, the top of the worktree the run started in.
	Root string
	// Config is the decoded config, a value of the Type's Config struct type.
	Config any
}

// Instance is an opened surface. It lives for one run.
type Instance interface {
	// Ping checks that the surface is reachable.
	Ping(ctx context.Context) error
	io.Closer
}

// FlowInstance is a surface's state for one flow, such as a consumer that
// starts at the flow's start so that it sees only what the flow causes.
type FlowInstance interface {
	io.Closer
}

// FlowOpener is implemented by an Instance that wants a FlowInstance per
// flow. The engine calls OpenFlow when a flow that uses the surface starts,
// before its setup, and closes the result after the flow's cleanups, whatever
// the verdict. A flow whose FlowInstance cannot be opened ends in error, kind
// environment, without running. Primitives reach it with Call.FlowInstance.
// A derived surface shares its parent's FlowInstance.
type FlowOpener interface {
	OpenFlow(ctx context.Context, flowID string) (FlowInstance, error)
}

// Primitive is one operation a surface type offers flows, such as
// terminal's run. The engine adds check=, timeout=, redact= and title= to every
// primitive; Params must not declare them.
type Primitive struct {
	Name   string
	Params []Param
	// Returns is the object the primitive returns, or nil when it returns a
	// plain value or derives a surface.
	Returns *Object
	// Derives marks a primitive that returns a derived surface, such as
	// HTTP's with_headers: Func returns a new Instance, and the flow receives
	// a surface of the same type and name. A derived surface shares its
	// parent's lifecycle: the engine never pings or closes it.
	Derives bool
	// Func performs one call.
	Func func(c *Call) (any, error)
	// Check, if set, reports why this primitive cannot be used with a
	// binding's config (e.g. a write on a read-only binding).
	Check func(cfg any) error
	// Summary, if set, gives the one-line form of a call for reports.
	Summary func(args map[string]any, result any) string
	// Render, if set, gives a call's evidence body for reports, as the
	// surface would show it, such as a console transcript or an HTTP
	// message. A primitive without it, or a Rendering with no blocks,
	// gets its args and result as pretty-printed JSON.
	Render func(r Recorded) Rendering
}

// Recorded is a call as its evidence holds it, for Render: redacted, and
// with every value the engine stored as an artifact read back. Numbers
// read back from evidence may be float64 where the call gave int64.
type Recorded struct {
	// Args are the call's arguments.
	Args map[string]any
	// Result is the call's result, as a Value of the primitive's Returns
	// object when it has one, or nil when the call returned none.
	Result any
	// Detail is what the call recorded with Call.Record.
	Detail map[string]any
	// Error is why the call failed, or "".
	Error string
	// Root is the repo root the run started from, or "" when the report
	// does not know it.
	Root string
}

// Rendering is a call's evidence body as a report shows it.
type Rendering struct {
	// Blocks are the body, in order.
	Blocks []Block
	// Meta are short facts about the call for the line above its body,
	// such as "exit 1" or "204 No Content", in order.
	Meta []string
}

// Block is one fenced block of a Rendering.
type Block struct {
	// Lang is the block's info string, such as "console", "http" or
	// "sql", or "" for a plain block.
	Lang string
	// Text is the block's content.
	Text string
}

// IntOf gives a recorded integer: an int64, or a float64 holding one, as
// evidence read back gives it.
func IntOf(v any) (int64, bool) {
	switch v := v.(type) {
	case int64:
		return v, true
	case float64:
		if v == float64(int64(v)) {
			return int64(v), true
		}
	}
	return 0, false
}

// Kind is the set of value kinds a parameter or field accepts. Kinds combine
// with |, e.g. String|List.
type Kind uint

// The value kinds. Values reach a primitive as these Go types: String
// string, Int int64, Float float64, Bool bool, Bytes []byte, List []any,
// Map map[string]any, Duration time.Duration.
const (
	String Kind = 1 << iota
	Int
	Float
	Bool
	Bytes
	List
	Map
	Duration

	Any = String | Int | Float | Bool | Bytes | List | Map | Duration
)

// Param is one parameter of a primitive or method. Parameters may be passed
// positionally in declaration order or by name.
type Param struct {
	Name     string
	Kind     Kind
	Required bool
	Desc     string
}

// Field is one field of an Object. A Verbose field, such as an HTTP
// response's headers, is left out of the short form the engine gives of a
// value in poll messages and evidence.
type Field struct {
	Name    string
	Kind    Kind
	Desc    string
	Verbose bool
}

// Method is a method of an Object, e.g. CommandResult.json(). Its errors are
// classified like a primitive's under check=True.
type Method struct {
	Name   string
	Params []Param
	Desc   string
	Func   func(self Value, args map[string]any) (any, error)
}

// Object declares a result shape: named fields plus methods.
type Object struct {
	Name    string
	Fields  []Field
	Methods []Method
}

// New makes a value of the object from its fields.
func (o *Object) New(fields map[string]any) Value {
	return Value{Object: o, Fields: fields}
}

// Value is a result object a primitive returns.
type Value struct {
	Object *Object
	Fields map[string]any
}

// Call is one call of a primitive.
type Call struct {
	ctx       context.Context
	instance  Instance
	flow      FlowInstance
	args      map[string]any
	detail    map[string]any
	redaction Redaction
}

// Redaction is how a call reaches the run's redaction: Register registers
// a value, and Sensitive says whether a header name or a JSON or form key
// is sensitive. Either may be nil.
type Redaction struct {
	Register  func(value string)
	Sensitive func(name string) bool
}

// NewCall makes a call. The engine makes calls; surface types only receive
// them.
func NewCall(ctx context.Context, instance Instance, args map[string]any, redaction Redaction) *Call {
	return &Call{ctx: ctx, instance: instance, args: args, redaction: redaction}
}

// WithFlowInstance sets the call's FlowInstance. The engine does; surface
// types only read it.
func (c *Call) WithFlowInstance(f FlowInstance) *Call {
	c.flow = f
	return c
}

// FlowInstance is the flow's instance of the surface, if its Instance
// implements FlowOpener, and nil otherwise.
func (c *Call) FlowInstance() FlowInstance { return c.flow }

// Redact registers a value found at run time, such as a token a call
// received or will send, so that no evidence written after the call
// holds it. Redaction is best-effort: a value under 6 bytes is not
// redacted.
func (c *Call) Redact(value string) {
	if c.redaction.Register != nil {
		c.redaction.Register(value)
	}
}

// Sensitive says whether the call's evidence redacts the value under a
// header name, or a JSON or form key, called name, whatever the value: a
// sensitive key of the run, or one this call or an earlier call of the
// flow was given with redact=.
func (c *Call) Sensitive(name string) bool {
	return c.redaction.Sensitive != nil && c.redaction.Sensitive(name)
}

// Context carries the call's deadline (its timeout=) and cancellation.
func (c *Call) Context() context.Context { return c.ctx }

// Instance is the opened surface the call is made on.
func (c *Call) Instance() Instance { return c.instance }

// Arg returns the argument for a parameter, or nil when it was not given.
func (c *Call) Arg(name string) any { return c.args[name] }

// Record adds exchange detail to the call's evidence, such as the argv or
// the resolved URL actually used.
func (c *Call) Record(key string, value any) {
	if c.detail == nil {
		c.detail = map[string]any{}
	}
	c.detail[key] = value
}

// Detail returns what Record added.
func (c *Call) Detail() map[string]any { return c.detail }

// Resource is a file under .assay/resources/ that a flow passes with
// resource("@resources/<path>"), such as a file to upload. It reaches a
// primitive as this value wherever the flow put it inside a list or dict
// argument. The engine records a resource in evidence as its path, size and
// sha256, never its content.
type Resource struct {
	// Path is the path the flow named it by, e.g. "@resources/inv.pdf".
	Path string
	// Content is the file's bytes, read when the flow called resource().
	Content []byte
	// SHA256 is the hex sha256 of Content.
	SHA256 string
}

// Name is the resource's file name: the last element of its path.
func (r Resource) Name() string { return path.Base(r.Path) }

// String gives the resource as a flow wrote it, without its content.
func (r Resource) String() string { return fmt.Sprintf("resource(%q)", r.Path) }

// MarshalJSON refuses to encode a resource: one sent where a surface takes
// only plain values, such as in an HTTP json= body, is an author's mistake,
// and encoding it would send and record its content.
func (r Resource) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("%s can be sent only where a surface takes a resource, such as http's files=", r)
}
