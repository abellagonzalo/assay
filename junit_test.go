package assay_test

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// junitSuites is junit.xml as a CI dashboard reads it.
type junitSuites struct {
	XMLName xml.Name     `xml:"testsuites"`
	Suites  []junitSuite `xml:"testsuite"`
}

type junitSuite struct {
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Errors    int             `xml:"errors,attr"`
	Skipped   int             `xml:"skipped,attr"`
	Cases     []junitCase     `xml:"testcase"`
	SystemErr string          `xml:"system-err"`
	Props     []junitProperty `xml:"properties>property"`
}

type junitProperty struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type junitCase struct {
	Classname string        `xml:"classname,attr"`
	Name      string        `xml:"name,attr"`
	Time      string        `xml:"time,attr"`
	Failure   *junitOutcome `xml:"failure"`
	Error     *junitOutcome `xml:"error"`
	Skipped   *junitOutcome `xml:"skipped"`
	SystemErr string        `xml:"system-err"`
}

type junitOutcome struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Body    string `xml:",chardata"`
}

// verdict gives the verdict a testcase shows: pass, or the element it
// holds, failure, error or skipped.
func (c junitCase) verdict() string {
	switch {
	case c.Failure != nil:
		return "failure"
	case c.Error != nil:
		return "error"
	case c.Skipped != nil:
		return "skipped"
	}
	return "pass"
}

func parseJUnit(t *testing.T, path string) junitSuite {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc junitSuites
	if err := xml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("junit.xml does not parse: %v\n%s", err, data)
	}
	if len(doc.Suites) != 1 {
		t.Fatalf("want one testsuite per run, got %d:\n%s", len(doc.Suites), data)
	}
	return doc.Suites[0]
}

// renderJUnitFixture renders the fixture run directory
// testdata/report/<name> as JUnit in a copy and gives the parsed suite.
func renderJUnitFixture(t *testing.T, name string) junitSuite {
	t.Helper()
	dir := copyDir(t, filepath.Join("testdata", "report", name))
	if err := assay.Render(dir, assay.FormatJUnit); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return parseJUnit(t, filepath.Join(dir, assay.JUnitFile))
}

// byName gives the testcases of suite keyed by classname/name.
func byName(suite junitSuite) map[string]junitCase {
	cases := map[string]junitCase{}
	for _, c := range suite.Cases {
		cases[c.Classname+"/"+c.Name] = c
	}
	return cases
}

func TestJUnitHasATestcasePerFlowWithItsVerdict(t *testing.T) {
	suite := renderJUnitFixture(t, "completed")
	if !strings.Contains(suite.Name, "20261204-164137-krfr") {
		t.Errorf("suite name = %q, want it to name the run", suite.Name)
	}
	if suite.Tests != 4 || suite.Failures != 1 || suite.Errors != 1 || suite.Skipped != 1 {
		t.Errorf("counts = %d tests, %d failures, %d errors, %d skipped; want 4, 1, 1, 1", suite.Tests, suite.Failures, suite.Errors, suite.Skipped)
	}
	cases := byName(suite)
	if len(cases) != 4 {
		t.Fatalf("testcases = %v, want a/fail, a/pass, b/err and c/skip", suite.Cases)
	}
	for id, want := range map[string]struct {
		verdict string
		message []string
	}{
		"a/pass": {"pass", nil},
		"a/fail": {"failure", []string{"e10", `"list"`, "to_contain", `expected "c"`}},
		"b/err":  {"error", []string{"e46", "connection refused"}},
		"c/skip": {"skipped", []string{"e52", `surface "db" is not bound`}},
	} {
		c, ok := cases[id]
		if !ok {
			t.Errorf("no testcase %s", id)
			continue
		}
		if c.verdict() != want.verdict {
			t.Errorf("%s: verdict %s, want %s", id, c.verdict(), want.verdict)
		}
		for _, o := range []*junitOutcome{c.Failure, c.Error, c.Skipped} {
			if o == nil {
				continue
			}
			for _, w := range want.message {
				if !strings.Contains(o.Message, w) {
					t.Errorf("%s: message %q does not hold %q", id, o.Message, w)
				}
			}
		}
	}
	if f := cases["a/fail"].Failure; f != nil && !strings.Contains(f.Body, `actual:   ["a","b"]`) {
		t.Errorf("a/fail: failure body does not show the actual value:\n%s", f.Body)
	}
	if e := cases["b/err"].Error; e != nil && e.Type != "environment" {
		t.Errorf("b/err: error type = %q, want its kind, environment", e.Type)
	}
	if got := cases["a/pass"].Time; got != "1.277" {
		t.Errorf("a/pass: time = %q, want 1.277", got)
	}
}

func TestJUnitPutsFindingsInSystemErrWithoutChangingAnyTestcase(t *testing.T) {
	suite := renderJUnitFixture(t, "completed")
	const leftover = "ord-20261204-164137-krfr-94468f-1"
	if !strings.Contains(suite.SystemErr, "e15") || !strings.Contains(suite.SystemErr, leftover) {
		t.Errorf("suite system-err does not cite finding e15 and its leftover:\n%s", suite.SystemErr)
	}
	cases := byName(suite)
	if got := cases["a/fail"].SystemErr; !strings.Contains(got, leftover) {
		t.Errorf("a/fail system-err does not hold its finding:\n%s", got)
	}
	// a/fail's finding leaves it a failure, nothing more; the flows
	// without findings have no system-err.
	if got := cases["a/fail"].verdict(); got != "failure" {
		t.Errorf("a/fail: verdict %s, want failure", got)
	}
	for _, id := range []string{"a/pass", "b/err", "c/skip"} {
		if got := cases[id].SystemErr; got != "" {
			t.Errorf("%s: system-err = %q, want none", id, got)
		}
	}
}

func TestJUnitOfAFailedPreflightHasAnErroredPreflightTestcase(t *testing.T) {
	suite := renderJUnitFixture(t, "preflight_failed")
	if suite.Tests != 3 || suite.Errors != 1 || suite.Skipped != 2 || suite.Failures != 0 {
		t.Errorf("counts = %d tests, %d failures, %d errors, %d skipped; want 3, 0, 1, 2", suite.Tests, suite.Failures, suite.Errors, suite.Skipped)
	}
	cases := byName(suite)
	pre, ok := cases["assay/preflight"]
	if !ok || pre.Error == nil {
		t.Fatalf("no preflight testcase with an <error>: %+v", suite.Cases)
	}
	for _, want := range []string{"e2", "no_environment", "e3", "missing_docstring", ".assay/flows/x.star:1:1", "e4", "short_secret"} {
		if !strings.Contains(pre.Error.Body, want) {
			t.Errorf("preflight error does not list %q:\n%s", want, pre.Error.Body)
		}
	}
	// The flows it kept from starting: x at the root, z under y.
	for id, want := range map[string][2]string{"/x": {"", "x"}, "y/z": {"y", "z"}} {
		c, ok := cases[id]
		if !ok {
			t.Errorf("no testcase with classname %q and name %q", want[0], want[1])
			continue
		}
		if c.Skipped == nil || !strings.Contains(c.Skipped.Message, "preflight") {
			t.Errorf("%s: want <skipped> citing preflight, got %+v", id, c)
		}
	}
}

func TestEveryRunWritesJUnitThatRerenderingReproduces(t *testing.T) {
	res := run(t, project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/orders/refund/paid.star": `"""Passes."""

def verify(ctx):
    ctx.step("Sum")
    expect(1 + 1, "sum").to_equal(2)
`,
		"flows/top.star": `"""Fails."""

def verify(ctx):
    ctx.step("List")
    expect(["a"], "list").to_contain("b")
`,
	}))
	path := filepath.Join(res.RunDir, assay.JUnitFile)
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no %s: %v", assay.JUnitFile, err)
	}
	cases := byName(parseJUnit(t, path))
	if c, ok := cases["orders/refund/paid"]; !ok || c.verdict() != "pass" {
		t.Errorf("want a passing testcase with classname orders/refund and name paid, got %+v", cases)
	}
	if c, ok := cases["/top"]; !ok || c.verdict() != "failure" {
		t.Errorf("want a failed testcase with no classname and name top, got %+v", cases)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := assay.Render(res.RunDir, assay.FormatJUnit); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if again, _ := os.ReadFile(path); string(again) != string(first) {
		t.Errorf("re-rendered junit.xml differs:\n--- written by the run\n%s\n--- re-rendered\n%s", first, again)
	}
}

func TestARunWhosePreflightFailsWritesJUnitWithAnErroredPreflightTestcase(t *testing.T) {
	res := run(t, project(t, map[string]string{
		"config.yaml":        minimalConfig,
		"flows/a/nodoc.star": "def verify(ctx):\n    pass\n",
	}))
	cases := byName(parseJUnit(t, filepath.Join(res.RunDir, assay.JUnitFile)))
	if c := cases["assay/preflight"]; c.Error == nil || !strings.Contains(c.Error.Body, "missing_docstring") {
		t.Errorf("want a preflight testcase whose <error> lists missing_docstring, got %+v", cases)
	}
	if c := cases["a/nodoc"]; c.verdict() != "skipped" {
		t.Errorf("a/nodoc: verdict %s, want skipped", c.verdict())
	}
}
