package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/surface"
)

func TestColourIsOffForANonTerminalAndWheneverNoColorIsSet(t *testing.T) {
	var sb strings.Builder
	if useColour(&sb, "") {
		t.Error("colour on for a writer that is not a terminal")
	}
	if useColour(&sb, "1") {
		t.Error("colour on with NO_COLOR set")
	}
}

func TestAVerdictIsColouredOnlyWhenAsked(t *testing.T) {
	if got := verdictWord(false, assay.VerdictFail); got != "fail   " {
		t.Errorf("plain = %q", got)
	}
	if got := verdictWord(true, assay.VerdictFail); !strings.HasPrefix(got, "\x1b[") {
		t.Errorf("coloured = %q", got)
	}
}

func TestACustomBinaryListsItsSurfaceTypesInTheReference(t *testing.T) {
	ty := &surface.Type{
		Name:   "bus",
		Config: struct{}{},
		Open:   func(context.Context, surface.Binding) (surface.Instance, error) { return nil, nil },
	}
	var stdout, stderr strings.Builder
	if code := run([]string{"reference"}, &stdout, &stderr, assay.WithSurfaceTypes(ty)); code != ExitOK {
		t.Fatalf("exit = %d (%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Surface type `bus`") {
		t.Errorf("reference lacks the custom surface type:\n%s", stdout.String())
	}

	stdout.Reset()
	if code := run([]string{"reference", "bus"}, &stdout, &stderr, assay.WithSurfaceTypes(ty)); code != ExitOK || !strings.HasPrefix(stdout.String(), "## Surface type `bus`") {
		t.Errorf("reference bus: exit %d, output %q", code, stdout.String())
	}

	stderr.Reset()
	dup := *ty
	dup.Name = "http"
	if code := run([]string{"reference"}, &stdout, &stderr, assay.WithSurfaceTypes(&dup)); code != ExitUsage || !strings.Contains(stderr.String(), "built in") {
		t.Errorf("a built-in name: exit %d, stderr %q, want usage error", code, stderr.String())
	}
}
