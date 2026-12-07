package main_test

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
)

// killedFlow creates a customer, registers its cleanup, then waits long
// enough to be killed.
const killedFlow = `"""Creates a customer, then waits long enough to be killed."""

def delete_customer(ctx, name):
    ctx.log("deleted " + name)

def verify(ctx, shell):
    ctx.step("Wait")
    name = ctx.uid("cust")
    ctx.defer(delete_customer, ctx, name)
    shell.run("sleep 30")
`

// killRun runs the project at root and SIGKILLs it during flow a's call,
// leaving an incomplete run, whose directory it gives.
func killRun(t *testing.T, root string) string {
	t.Helper()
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
	dirs, _ := filepath.Glob(filepath.Join(root, ".assay", "runs", "*"))
	if len(dirs) != 1 {
		t.Fatalf("runs = %v, want one", dirs)
	}
	return dirs[0]
}

func TestSigkillMidFlowLeavesEvidenceThatRendersAsIncomplete(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":  terminalConfig,
		".assay/flows/a.star": killedFlow,
	})
	dir := killRun(t, root)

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

	if r := assay(t, root, "report", dir); r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	got := readReport(t, dir)
	if !strings.Contains(got, "> [!WARNING]\n> - ⛔ incomplete: no run_finished\n") {
		t.Errorf("report does not mark the run incomplete:\n%s", got)
	}
	findings := got[strings.Index(got, "## Findings"):strings.Index(got, "## <a id=\"flow-")]
	unknown := regexp.MustCompile(fmt.Sprintf(`(?m)^- .*delete_customer.*registered \[e%d\]\(#e%d\).*outcome unknown.*\n  - Leftovers: `+"`%s`$", registered, registered, regexp.QuoteMeta(uid)))
	if !unknown.MatchString(findings) {
		t.Errorf("findings do not show the cleanup registered at e%d as outcome unknown with leftover %s:\n%s", registered, uid, findings)
	}
}

func TestSigkillMidRunRendersJUnitWithATestcasePerSelectedFlow(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml":  terminalConfig,
		".assay/flows/a.star": killedFlow,
		".assay/flows/b.star": passing,
	})
	dir := killRun(t, root)
	if r := assay(t, root, "report", "--format", "junit", dir); r.code != 0 {
		t.Fatalf("report exited %d: %s", r.code, r.stderr)
	}
	data, err := os.ReadFile(filepath.Join(dir, "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Suite struct {
			Tests     int    `xml:"tests,attr"`
			SystemErr string `xml:"system-err"`
			Cases     []struct {
				Name    string    `xml:"name,attr"`
				Error   *struct{} `xml:"error"`
				Skipped *struct {
					Message string `xml:"message,attr"`
				} `xml:"skipped"`
			} `xml:"testcase"`
		} `xml:"testsuite"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("junit.xml does not parse: %v\n%s", err, data)
	}
	if doc.Suite.Tests != 2 || len(doc.Suite.Cases) != 2 {
		t.Fatalf("want a testcase for each of a and b:\n%s", data)
	}
	if a := doc.Suite.Cases[0]; a.Name != "a" || a.Error == nil {
		t.Errorf("want a, which was running, to error:\n%s", data)
	}
	if b := doc.Suite.Cases[1]; b.Name != "b" || b.Skipped == nil || !strings.Contains(b.Skipped.Message, "incomplete") {
		t.Errorf("want b, which never started, skipped as the run is incomplete:\n%s", data)
	}
	if !strings.Contains(doc.Suite.SystemErr, "outcome unknown") || !strings.Contains(doc.Suite.SystemErr, "cust-") {
		t.Errorf("system-err does not show the cleanup with no outcome and its leftover:\n%s", doc.Suite.SystemErr)
	}
}
