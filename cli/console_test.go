package cli

import (
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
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
