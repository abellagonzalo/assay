package main_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
)

func TestSigkillMidFlowLeavesEvidenceThatRendersAsIncomplete(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml": terminalConfig,
		".assay/flows/a.star": `"""Creates a customer, then waits long enough to be killed."""

def delete_customer(ctx, name):
    ctx.log("deleted " + name)

def verify(ctx, shell):
    ctx.step("Wait")
    name = ctx.uid("cust")
    ctx.defer(delete_customer, ctx, name)
    shell.run("sleep 30")
`,
	})
	cmd := exec.Command(binary, "run")
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForCall(t, root)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	var registered int64
	var uid string
	for _, e := range runEvents(t, root) {
		switch d := e.Payload.(type) {
		case *evidence.DeferRegisteredData:
			registered = e.Seq
		case *evidence.UIDData:
			uid = d.UID
		case *evidence.CleanupFinishedData, *evidence.RunFinishedData:
			t.Fatalf("the incomplete run recorded %s", e.Type)
		}
	}
	if registered == 0 || uid == "" {
		t.Fatalf("the incomplete run recorded no defer_registered or uid")
	}

	dirs, _ := filepath.Glob(filepath.Join(root, ".assay", "runs", "*"))
	if r := assay(t, root, "report", dirs[0]); r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	got := readReport(t, dirs[0])
	if !strings.Contains(got, "**Outcome:** incomplete") {
		t.Errorf("report does not mark the run incomplete:\n%s", got)
	}
	findings := got[strings.Index(got, "## Findings"):strings.Index(got, "## Summary")]
	unknown := regexp.MustCompile(fmt.Sprintf(`(?m)^- .*delete_customer.*registered \[e%d\]\(#e%d\).*outcome unknown.*\n  - Leftovers: `+"`%s`$", registered, registered, regexp.QuoteMeta(uid)))
	if !unknown.MatchString(findings) {
		t.Errorf("findings do not show the cleanup registered at e%d as outcome unknown with leftover %s:\n%s", registered, uid, findings)
	}
}
