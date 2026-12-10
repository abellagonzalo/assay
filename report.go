package assay

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/report"
	"github.com/abellagonzalo/assay/surface"
)

// Format names a kind of report.
type Format string

// The report formats.
const (
	// FormatMarkdown is report.md: the verdict, a table of the flows
	// numbered F1…Fn, the findings and a section per flow, its evidence
	// as numbered exhibits.
	FormatMarkdown Format = "markdown"
	// FormatJUnit is junit.xml: one testsuite for the run and one
	// testcase per flow, for CI dashboards.
	FormatJUnit Format = "junit"
)

// ReportFile is the name of the Markdown report inside a run directory.
const ReportFile = "report.md"

// JUnitFile is the name of the JUnit report inside a run directory.
const JUnitFile = "junit.xml"

// formats are the report formats, in the order a run renders them.
var formats = []Format{FormatMarkdown, FormatJUnit}

// renderers give, for each format, the file it writes and how it renders
// a run's evidence.
var renderers = map[Format]struct {
	file   string
	render func(run *evidence.Run, types []*surface.Type, root string) []byte
}{
	FormatMarkdown: {ReportFile, func(run *evidence.Run, types []*surface.Type, root string) []byte {
		return report.Markdown(run, func(typ, primitive string, args map[string]any, result any) string {
			return summarize(types, typ, primitive, args, result)
		}, func(typ, primitive, field string) bool {
			return verbose(types, typ, primitive, field)
		}, func(typ, primitive string, rec surface.Recorded) (surface.Rendering, bool) {
			rec.Root = root
			return renderCall(types, typ, primitive, rec)
		})
	}},
	FormatJUnit: {JUnitFile, func(run *evidence.Run, _ []*surface.Type, _ string) []byte { return report.JUnit(run) }},
}

// File gives the name of the file format renders inside a run directory,
// or "" for a format Render does not know.
func (f Format) File() string { return renderers[f].file }

// ErrUnknownFormat is returned by Render for a format it does not know.
// It is a usage error.
var ErrUnknownFormat = fmt.Errorf("%w: unknown report format", ErrUsage)

// ErrUnknownRun is returned by Project.FindRun when no run matches. It is
// a usage error.
var ErrUnknownRun = fmt.Errorf("%w: no such run", ErrUsage)

// Render renders the evidence in the run directory runDir as a report in
// format, written into runDir as format.File(), replacing any report
// there. A report shows nothing the evidence does not hold, so
// rendering the same evidence, in any directory, always gives the same
// file.
//
// Options register the custom surface types the run used, so that a
// report gives their calls' one-line summaries and renders their bodies
// through their render hooks.
func Render(runDir string, format Format, opts ...Option) error {
	types, err := surfaceTypesOf(opts)
	if err != nil {
		return err
	}
	return render(types, "", runDir, format)
}

// render is Render for the registered types and the project's repo root.
func (p *Project) render(runDir string, format Format) error {
	return render(p.types, p.Root(), runDir, format)
}

// render renders a report; root is the repo root, or "" when unknown.
func render(types []*surface.Type, root, runDir string, format Format) error {
	r, ok := renderers[format]
	if !ok {
		return fmt.Errorf("%w %q; formats are %s, %s", ErrUnknownFormat, format, FormatMarkdown, FormatJUnit)
	}
	run, err := evidence.ReadRun(runDir)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(runDir, r.file), r.render(run, types, root), 0o644)
}

// summarize gives a call's one-line form from its surface type's
// Summary, for the surface types this binary registers.
func summarize(types []*surface.Type, typ, primitive string, args map[string]any, result any) string {
	p := primitiveOf(types, typ, primitive)
	if p == nil || p.Summary == nil {
		return ""
	}
	// A result object is recorded as its fields.
	if fields, ok := result.(map[string]any); ok && p.Returns != nil {
		result = p.Returns.New(fields)
	}
	return p.Summary(args, result)
}

// renderCall gives a call's evidence body from its surface type's
// Render, for the surface types this binary registers, or false when it
// has none.
func renderCall(types []*surface.Type, typ, primitive string, rec surface.Recorded) (surface.Rendering, bool) {
	p := primitiveOf(types, typ, primitive)
	if p == nil || p.Render == nil {
		return surface.Rendering{}, false
	}
	// A result object is recorded as its fields.
	if fields, ok := rec.Result.(map[string]any); ok && p.Returns != nil {
		rec.Result = p.Returns.New(fields)
	}
	return p.Render(rec), true
}

// verbose says whether field of the result object a primitive of a
// registered surface type returns is Verbose.
func verbose(types []*surface.Type, typ, primitive, field string) bool {
	p := primitiveOf(types, typ, primitive)
	if p == nil || p.Returns == nil {
		return false
	}
	i := slices.IndexFunc(p.Returns.Fields, func(f surface.Field) bool { return f.Name == field })
	return i >= 0 && p.Returns.Fields[i].Verbose
}

// primitiveOf gives the primitive of a registered surface type, or nil.
func primitiveOf(types []*surface.Type, typ, primitive string) *surface.Primitive {
	i := slices.IndexFunc(types, func(t *surface.Type) bool { return t.Name == typ })
	if i < 0 {
		return nil
	}
	t := types[i]
	j := slices.IndexFunc(t.Primitives, func(p surface.Primitive) bool { return p.Name == primitive })
	if j < 0 {
		return nil
	}
	return &t.Primitives[j]
}

// FindRun gives the run directory ref names: the path of a run
// directory, a run id under .assay/runs/, or, when ref is empty, the
// newest run there.
func (p *Project) FindRun(ref string) (string, error) {
	if ref == "" {
		entries, err := os.ReadDir(filepath.Join(p.dir, "runs"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// Run ids sort by their start time.
		for i := len(entries) - 1; i >= 0; i-- {
			if dir := p.runDir(entries[i].Name()); entries[i].IsDir() && exists(filepath.Join(dir, evidence.EventsFile)) {
				return dir, nil
			}
		}
		return "", fmt.Errorf("%w: %s holds no run yet", ErrUnknownRun, filepath.Join(p.dir, "runs"))
	}
	if exists(filepath.Join(ref, evidence.EventsFile)) {
		return filepath.Abs(ref)
	}
	if runIDPattern.MatchString(ref) && exists(filepath.Join(p.runDir(ref), evidence.EventsFile)) {
		return p.runDir(ref), nil
	}
	return "", fmt.Errorf("%w %q: give a run id under %s or the path of a run directory", ErrUnknownRun, ref, filepath.Join(p.dir, "runs"))
}
