package main_test

import (
	"strings"
	"testing"
)

func TestReferencePrintsEverySectionOnStdoutWithoutAProject(t *testing.T) {
	r := assay(t, t.TempDir(), "reference")

	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", r.code, r.stderr)
	}
	for _, want := range []string{"## Contract", "## DSL", "## Surface type `http`", "## Problem codes", "## Examples"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
}

func TestReferenceWithASectionPrintsOnlyIt(t *testing.T) {
	r := assay(t, t.TempDir(), "reference", "http")

	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "## Surface type `http`") || strings.Contains(r.stdout, "## Surface type `sql`") {
		t.Errorf("stdout is not only the http section:\n%s", r.stdout)
	}
}

func TestReferenceRejectsAnUnknownSectionAndExtraArguments(t *testing.T) {
	for _, args := range [][]string{{"reference", "nope"}, {"reference", "http", "sql"}} {
		r := assay(t, t.TempDir(), args...)
		if r.code != 64 {
			t.Errorf("%v: exit = %d, want 64", args, r.code)
		}
		if r.stdout != "" {
			t.Errorf("%v: stdout = %q, want nothing", args, r.stdout)
		}
	}
}
