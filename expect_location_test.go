package assay_test

import (
	"reflect"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
)

func TestAnExpectEventRecordsWhereItWasCalledAndTheStarlarkStack(t *testing.T) {
	root := helperProject(t, `"""Judges in a helper."""

load("@helpers/check.star", "check_one")

def verify(ctx):
    ctx.step("One")
    check_one(1)
`, map[string]string{"check.star": `"""Checks."""

def check_one(n):
    """Expects n to be 2."""
    expect(n, "n").to_equal(2)
`})
	res := run(t, root)

	var got *evidence.ExpectData
	for _, e := range readEvents(t, res.RunDir) {
		if d, ok := e.Payload.(*evidence.ExpectData); ok {
			got = d
		}
	}
	if got == nil {
		t.Fatal("no expect event")
	}
	if got.File != ".assay/helpers/check.star" || got.Line != 5 {
		t.Errorf("location = %s:%d, want .assay/helpers/check.star:5", got.File, got.Line)
	}
	want := []string{".assay/helpers/check.star:5:28 in check_one", ".assay/flows/f.star:7:14 in verify"}
	if !reflect.DeepEqual(got.Stack, want) {
		t.Errorf("stack = %q, want %q", got.Stack, want)
	}
}
