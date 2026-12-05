package assay_test

import (
	"context"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// loadError runs a project holding one flow, flows/f.star, and gives the
// problems its pre-flight failed on.
func loadError(t *testing.T, src string) error {
	t.Helper()
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": src})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != assay.OutcomePreflightFailed {
		t.Fatalf("Run accepted the flow: %+v", res.Flows)
	}
	return res.Problems
}

func TestFlowHeaderIsOptionalAndValidated(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":       minimalConfig,
		"flows/plain.star":  tagged(""),
		"flows/header.star": tagged(`flow(timeout = 90, tags = ["smoke"])`),
		"flows/short.star":  tagged(`flow(timeout = time.minute)`),
	})
	res := run(t, root)
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictPass {
			t.Errorf("%s: %s (%s), want pass", f.ID, f.Verdict, f.Reason)
		}
	}
}

func TestBadFlowHeadersAreRejected(t *testing.T) {
	cases := []struct {
		name, header string
		want         []string
	}{
		{"called twice", "flow(tags = [\"a\"])\nflow(tags = [\"b\"])", []string{"at most one header", "f.star:4:5", "f.star:3:5"}},
		{"unknown argument", `flow(retries = 3)`, []string{"retries"}},
		{"positional argument", `flow("2m")`, []string{"keyword"}},
		{"bad timeout", `flow(timeout = "soon")`, []string{"timeout"}},
		{"non-positive timeout", `flow(timeout = "0s")`, []string{"positive"}},
		{"tags not a list", `flow(tags = "smoke")`, []string{"tags"}},
		{"tag not a string", `flow(tags = [1])`, []string{"tags[0]"}},
		{"empty tag", `flow(tags = [""])`, []string{"non-empty"}},
		{"tag with a space", `flow(tags = ["two words"])`, []string{"two words"}},
		{"duplicate tag", `flow(tags = ["a", "a"])`, []string{"twice"}},
		{"not a literal", "T = [\"a\"]\nflow(tags = T)", []string{"T"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := loadError(t, tagged(c.header))
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not mention %q", err, w)
				}
			}
		})
	}
}

func TestFlowHeaderInsideAFunctionIsRejected(t *testing.T) {
	err := loadError(t, `"""Calls the header late."""

def verify(ctx):
    flow(tags = ["late"])
    ctx.step("x")
`)
	if !strings.Contains(err.Error(), "top level") || !strings.Contains(err.Error(), "f.star:4") {
		t.Errorf("error = %v, want one saying the header belongs at top level, located", err)
	}
}

func TestAssigningTheFlowHeaderGivesAHint(t *testing.T) {
	err := loadError(t, tagged(`flow = flow(tags = ["smoke"])`))
	for _, w := range []string{"f.star:3:1", "flow header", "referenced before assignment", `flow(timeout = "2m", tags = ["smoke"])`} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not mention %q", err, w)
		}
	}
}

func TestFlowHeaderInsideALambdaIsRejected(t *testing.T) {
	err := loadError(t, tagged(`late = lambda: flow(tags = ["late"])`))
	if !strings.Contains(err.Error(), "top level") {
		t.Errorf("error = %v, want one saying the header belongs at top level", err)
	}
}

func TestFlowHeaderArgumentsMustBeLiterals(t *testing.T) {
	err := loadError(t, tagged("T = [\"a\"]\nflow(tags = T)"))
	if strings.Count(err.Error(), "f.star") != 1 || !strings.Contains(err.Error(), "literal") {
		t.Errorf("error = %v, want it located once and saying header arguments must be literals", err)
	}
}
