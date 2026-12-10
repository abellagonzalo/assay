package assay_test

import (
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// runShellFlow runs src as the one flow of a project with a shell surface.
func runShellFlow(t *testing.T, src string) (assay.FlowVerdict, []evidence.Event) {
	t.Helper()
	res := run(t, project(t, map[string]string{"config.yaml": terminalConfig, "flows/flow.star": src}))
	return flowVerdict(t, res), readEvents(t, res.RunDir)
}

func TestTitleIsAcceptedByEveryCallAndKeptInItsArgs(t *testing.T) {
	v, events := runShellFlow(t, `"""Titles a call."""

def verify(ctx, shell):
    ctx.step("Greet")
    shell.run("echo hi", title = "Say hi")
`)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	for _, e := range events {
		if cs, ok := e.Payload.(*evidence.CallStartedData); ok {
			if cs.Args["title"] != "Say hi" {
				t.Errorf("call_started args = %v, want title \"Say hi\"", cs.Args)
			}
			return
		}
	}
	t.Fatal("no call_started")
}

func TestTitleMustBeAString(t *testing.T) {
	v, _ := runShellFlow(t, `"""Titles a call with a number."""

def verify(ctx, shell):
    ctx.step("Greet")
    n = 3
    shell.run("echo hi", title = n)
`)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "title") {
		t.Errorf("verdict = %q kind %q (%s), want an author error naming title", v.Verdict, v.Kind, v.Reason)
	}
}

func TestCheckFlagsATitleThatIsNotAString(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/t.star": `"""Titles a call with a number."""

def verify(ctx, shell):
    ctx.step("Greet")
    shell.run("echo hi", title = 3)
`,
	})
	wantProblem(t, check(t, root), "param_type", ".assay/flows/t.star", 5, 34)
}
