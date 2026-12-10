package report

import (
	"slices"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/payload"
	"github.com/abellagonzalo/assay/surface"
)

// Render gives a call's evidence body from its surface type's render
// hook, or false when the surface type has none. The call's result
// reaches it as recorded: a result object as a map of its fields.
type Render func(surfaceType, primitive string, rec surface.Recorded) (surface.Rendering, bool)

// callBody is a call's evidence body as a report shows it, and the paths
// of the artifacts, relative to the run directory, it read back, sorted.
type callBody struct {
	surface.Rendering
	Artifacts []string
}

// callBody renders the call e starts through its surface type's render
// hook, with every value stored as an artifact read back. A surface type
// without a hook, or a hook that gives no blocks, gets the call's args
// and result as pretty-printed JSON, as recorded, with the paths of its
// artifacts.
func (r *markdown) callBody(e evidence.Event) callBody {
	cs := e.Payload.(*evidence.CallStartedData)
	var cf *evidence.CallFinishedData
	for _, x := range r.after(e) {
		if d, ok := x.Payload.(*evidence.CallFinishedData); ok && d.Call == e.Seq {
			cf = d
		}
	}
	var out callBody
	rec := surface.Recorded{Args: r.readBack(cs.Args, &out.Artifacts).(map[string]any)}
	// title= names the exhibit; it is not part of the call's body.
	delete(rec.Args, "title")
	if cf != nil {
		rec.Result = r.readBack(cf.Result, &out.Artifacts)
		rec.Detail, _ = r.readBack(cf.Detail, &out.Artifacts).(map[string]any)
		rec.Error = cf.Error
	}
	if r.render != nil {
		if rendering, ok := r.render(cs.Type, cs.Primitive, rec); ok && len(rendering.Blocks) > 0 {
			out.Rendering = rendering
			out.Artifacts = sorted(out.Artifacts)
			return out
		}
	}
	out.Artifacts = sorted(out.Artifacts)
	out.Blocks = []surface.Block{{Lang: "json", Text: pretty(trimArgs(cs.Args))}}
	if cf != nil && cf.Result != nil {
		out.Blocks = append(out.Blocks, surface.Block{Lang: "json", Text: pretty(r.trimResult(cs, cf.Result))})
	}
	return out
}

// sorted gives paths sorted, each once.
func sorted(paths []string) []string {
	slices.Sort(paths)
	return slices.Compact(paths)
}

// readBack gives v with every artifact in it read back: text as a string,
// bytes as []byte and a list or dict as its value, itself read back. It
// adds each artifact's path to paths. An artifact that cannot be read is
// left as it is.
func (r *markdown) readBack(v any, paths *[]string) any {
	if v == nil {
		return nil
	}
	return payload.Value(v, func(x any) any {
		a, ok := x.(evidence.Artifact)
		if !ok {
			return x
		}
		if a.JSON {
			value, err := r.run.ReadValue(a)
			if err != nil {
				return a
			}
			*paths = append(*paths, a.Path)
			return r.readBack(value, paths)
		}
		data, err := r.run.ReadArtifact(a)
		if err != nil {
			return a
		}
		*paths = append(*paths, a.Path)
		if a.Text {
			return string(data)
		}
		return data
	})
}
