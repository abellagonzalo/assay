package assay

import (
	"bytes"
	"embed"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/abellagonzalo/assay/internal/config"
	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/internal/record"
	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/http"
	"github.com/abellagonzalo/assay/surfaces/sql"
	"github.com/abellagonzalo/assay/surfaces/terminal"
)

//go:embed reference/*.md
var referenceFiles embed.FS

// referenceProse reads one of the embedded reference texts, with the
// engine's limits and defaults filled in, so that the numbers it states
// are the engine's own.
func referenceProse(name string) string {
	data, err := referenceFiles.ReadFile("reference/" + name + ".md")
	if err != nil {
		panic(err)
	}
	return referenceNumbers.Replace(string(data))
}

var referenceNumbers = strings.NewReplacer(
	"{{STEPS}}", thousands(flow.MaxExecutionSteps),
	"{{CALL_TIMEOUT}}", "`"+flow.DefaultCallTimeout.String()+"`",
	"{{POLL_TIMEOUT}}", "`"+flow.DefaultPollTimeout.String()+"`",
	"{{POLL_INTERVAL}}", "`"+flow.DefaultPollInterval.String()+"`",
	"{{GRACE}}", "`"+shortDuration(flow.DefaultCleanupGrace)+"`",
	"{{FLOW_TIMEOUT}}", "`"+shortDuration(DefaultFlowTimeout)+"`",
	"{{TERMINAL_CAP}}", size(terminal.StreamCap),
	"{{HTTP_CAP}}", size(http.BodyCap),
	"{{SQL_CAP}}", thousands(sql.RowCap)+" rows",
	"{{BACKSTOP}}", size(flow.Backstop),
	"{{TEXT_LIMIT}}", size(record.TextLimit),
	"{{MAX_REDIRECTS}}", strconv.Itoa(http.MaxRedirects),
)

// thousands writes n with a comma between its groups of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// size writes a byte count in KiB or MiB.
func size(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// shortDuration writes d as 10m or 60s, without the zero units Go adds.
func shortDuration(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0 && d >= 2*time.Minute:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", d/time.Second)
}

// referenceTypeNotes are the notes on a built-in surface type that its
// declaration cannot carry.
var referenceTypeNotes = map[string]string{"terminal": "terminal", "http": "http", "sql": "sql"}

// ReferenceSections names the sections of the engine reference, in the
// order Reference prints them: the author contract, the DSL, one section
// per registered surface type, the problem codes and the examples.
//
// Options register custom surface types, which get a section each.
func ReferenceSections(opts ...Option) []string {
	types, err := surfaceTypesOf(opts)
	if err != nil {
		types = builtinTypes
	}
	return referenceSections(types)
}

func referenceSections(types []*surface.Type) []string {
	out := []string{"contract", "dsl"}
	for _, t := range types {
		out = append(out, t.Name)
	}
	return append(out, "problems", "examples")
}

// Reference renders the engine reference: what an author needs to know to
// write a flow, generated from the engine itself so that it always
// matches this binary. An empty section gives every section; otherwise
// section is one of ReferenceSections. An unknown section is a usage
// error.
func Reference(section string, opts ...Option) ([]byte, error) {
	types, err := surfaceTypesOf(opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUsage, err)
	}
	var b bytes.Buffer
	if section == "" {
		b.WriteString("# assay engine reference\n")
	}
	found := section == ""
	for _, name := range referenceSections(types) {
		if section != "" && section != name {
			continue
		}
		found = true
		b.WriteString("\n")
		b.WriteString(referenceSection(types, name))
	}
	if !found {
		return nil, fmt.Errorf("%w: unknown reference section %q; the sections are %s", ErrUsage, section, strings.Join(referenceSections(types), ", "))
	}
	return bytes.TrimLeft(b.Bytes(), "\n"), nil
}

func referenceSection(types []*surface.Type, name string) string {
	switch name {
	case "contract", "dsl", "examples":
		return referenceProse(name)
	case "problems":
		return referenceProblems()
	}
	for _, t := range types {
		if t.Name == name {
			return referenceSurfaceType(t)
		}
	}
	panic("assay: no reference section " + name)
}

// referenceProblems documents every problem code in the registry.
func referenceProblems() string {
	var b strings.Builder
	b.WriteString("## Problem codes\n\n")
	b.WriteString("Every problem, from `assay check`, from pre-flight or from a run, has one shape: `{code, severity, file, line, col, message, hint}`. The codes are stable. An `error` blocks a run; a `warning` or a `hint` never does. Use the `hint` to fix the flow.\n\n")
	b.WriteString("`assay check` without `--env` checks no environment. It never falls back to `ASSAY_ENV` or `defaults.environment`, unlike `run`; pass `--env <name>` to check against one. When either is set, it reports a non-blocking `environment_not_checked` hint naming the environment and where it came from (`ASSAY_ENV` first, as `run` picks), with a hint to pass `--env <name>`.\n\n")
	b.WriteString("| Code | Severity | Meaning |\n| --- | --- | --- |\n")
	for _, info := range problem.Registry {
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", info.Code, info.Severity, cell(info.Summary))
	}
	return b.String()
}

// referenceSurfaceType documents a surface type from its declaration:
// its binding fields and its primitives, with their params and results.
func referenceSurfaceType(t *surface.Type) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Surface type `%s`\n\nVersion %s.\n", t.Name, t.Version)
	if notes, ok := referenceTypeNotes[t.Name]; ok {
		b.WriteString("\n" + referenceProse(notes))
	}

	b.WriteString("\n### Binding\n\nAn environment binds a surface of this type with these keys.\n\n")
	b.WriteString("| Key | Kind | Required | Default | Meaning |\n| --- | --- | --- | --- | --- |\n")
	writeBindingFields(&b, reflect.TypeOf(t.Config), "")
	if keys := config.EndpointKeys(t); len(keys) > 0 {
		b.WriteString("\n" + referenceVia(t.Name, keys))
	}

	b.WriteString("\n### Primitives\n")
	for _, p := range t.Primitives {
		b.WriteString("\n")
		writePrimitive(&b, p)
	}
	return b.String()
}

// referenceVia documents via for a surface type whose endpoint fields
// are keys, with an example in its terms.
func referenceVia(typeName string, keys []string) string {
	example, port := fmt.Sprintf("%s:\n      %s: \"{endpoint}\"", typeName, keys[0]), "8080"
	switch typeName {
	case "http":
		example = "api:\n      base_url: \"http://{endpoint}\""
	case "sql":
		example, port = "db:\n      dsn: \"postgres://qa:${env:DB_PW}@{endpoint}/orders\"", "5432"
	}
	var quoted []string
	for _, k := range keys {
		quoted = append(quoted, "`"+k+"`")
	}
	return strings.NewReplacer(
		"{{ENDPOINT_KEYS}}", strings.Join(quoted, " or ")+" binding field",
		"{{EXAMPLE}}", example,
		"{{EXAMPLE_PORT}}", port,
	).Replace(referenceProse("via"))
}

// writeBindingFields lists the fields of a binding struct, nested ones
// as dotted keys.
func writeBindingFields(b *strings.Builder, t reflect.Type, prefix string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key, opts, _ := strings.Cut(f.Tag.Get("assay"), ",")
		if key == "" {
			continue
		}
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeOf(time.Duration(0)) {
			fmt.Fprintf(b, "| `%s%s` | mapping | no | – | %s |\n", prefix, key, cell(f.Tag.Get("desc")))
			writeBindingFields(b, f.Type, prefix+key+".")
			continue
		}
		required := "no"
		if slices.Contains(strings.Split(opts, ","), "required") {
			required = "yes"
		}
		def := "–"
		if d := f.Tag.Get("default"); d != "" {
			def = "`" + d + "`"
		}
		fmt.Fprintf(b, "| `%s%s` | %s | %s | %s | %s |\n", prefix, key, goKind(f.Type), required, def, cell(f.Tag.Get("desc")))
	}
}

func goKind(t reflect.Type) string {
	switch {
	case t == reflect.TypeOf(time.Duration(0)):
		return "duration"
	case t.Kind() == reflect.String:
		return "string"
	case t.Kind() == reflect.Bool:
		return "bool"
	case t.Kind() == reflect.Int:
		return "int"
	case t.Kind() == reflect.Float64:
		return "float"
	case t.Kind() == reflect.Slice:
		return "list of strings"
	case t.Kind() == reflect.Map:
		return "map of strings"
	}
	return t.String()
}

func writePrimitive(b *strings.Builder, p surface.Primitive) {
	sig := make([]string, len(p.Params))
	for i, param := range p.Params {
		sig[i] = param.Name
		if !param.Required {
			sig[i] += "?"
		}
	}
	fmt.Fprintf(b, "#### `%s(%s)`\n\n", p.Name, strings.Join(sig, ", "))
	switch {
	case p.Derives:
		b.WriteString("Returns a new surface of the same type and name; it shares this surface's lifecycle.\n\n")
	case p.Returns != nil:
		fmt.Fprintf(b, "Returns `%s`.\n\n", p.Returns.Name)
	default:
		b.WriteString("Returns a plain value.\n\n")
	}
	if p.Check != nil {
		b.WriteString("Unavailable on a binding that does not allow it (`primitive_unavailable`).\n\n")
	}
	if len(p.Params) > 0 {
		b.WriteString("| Param | Kind | Required | Meaning |\n| --- | --- | --- | --- |\n")
		for _, param := range p.Params {
			req := "no"
			if param.Required {
				req = "yes"
			}
			fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", param.Name, kindNames(param.Kind), req, cell(param.Desc))
		}
		b.WriteString("\n")
	}
	if p.Returns != nil {
		writeObject(b, p.Returns)
	}
}

func writeObject(b *strings.Builder, o *surface.Object) {
	fmt.Fprintf(b, "`%s` has:\n\n| Field | Kind | Meaning |\n| --- | --- | --- |\n", o.Name)
	for _, f := range o.Fields {
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", f.Name, kindNames(f.Kind), cell(f.Desc))
	}
	for _, m := range o.Methods {
		sig := make([]string, len(m.Params))
		for i, param := range m.Params {
			sig[i] = param.Name
		}
		fmt.Fprintf(b, "| `%s(%s)` | method | %s |\n", m.Name, strings.Join(sig, ", "), cell(m.Desc))
	}
	b.WriteString("\n")
}

var kindLabels = []struct {
	kind surface.Kind
	name string
}{
	{surface.String, "string"}, {surface.Int, "int"}, {surface.Float, "float"}, {surface.Bool, "bool"},
	{surface.Bytes, "bytes"}, {surface.List, "list"}, {surface.Map, "dict"}, {surface.Duration, "duration"},
}

func kindNames(k surface.Kind) string {
	if k == surface.Any {
		return "any"
	}
	var names []string
	for _, l := range kindLabels {
		if k&l.kind != 0 {
			names = append(names, l.name)
		}
	}
	return strings.Join(names, " or ")
}
