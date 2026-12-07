package flow_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/abellagonzalo/assay/internal/flow"
	"github.com/abellagonzalo/assay/surface"
)

// queue is a surface type the engine knows nothing of, as a custom binary
// would register it.
var queue = surface.Type{
	Name: "queue",
	Primitives: []surface.Primitive{{
		Name:    "publish",
		Params:  []surface.Param{{Name: "topic", Kind: surface.String, Required: true}},
		Returns: &surface.Object{Name: "Receipt", Fields: []surface.Field{{Name: "offset", Kind: surface.Int}}},
		Check: func(cfg any) error {
			if cfg == "paused" {
				return errors.New("the binding is paused")
			}
			return nil
		},
	}},
}

func TestCustomSurfaceTypesAreCheckedLikeBuiltins(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "f.star")
	src := `"""Publishes."""

def verify(ctx, q):
    ctx.step("s")
    r = q.publish(topic = 1, key = "k")
    q.pubish("t")
    expect(r.ofset, "offset").to_equal(0)
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	surfaces := flow.Surfaces{
		Type: func(name string) *surface.Type {
			if name == "q" {
				return &queue
			}
			return nil
		},
		Env: &flow.Env{Name: "dev", Binding: func(string) (any, bool) { return "paused", true }},
	}
	_, _, problems, err := flow.Load("f", flow.Layout{Root: root, Dir: filepath.Join(root, ".assay")}, path, surfaces)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range problems {
		got = append(got, p.Code)
	}
	slices.Sort(got)
	want := []string{"param_type", "primitive_unavailable", "unknown_attribute", "unknown_param", "unknown_primitive"}
	if !slices.Equal(got, want) {
		t.Fatalf("problem codes = %v, want %v", got, want)
	}
}
