package assay_test

import (
	"context"
	"errors"
	"fmt"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// check opens the project at root and checks every flow.
func check(t *testing.T, root string) assay.Problems {
	t.Helper()
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	problems, err := p.Check(context.Background(), assay.CheckOptions{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return problems
}

// at is a problem's code and location, as tests compare them.
func at(p assay.Problem) string {
	return fmt.Sprintf("%s@%s:%d:%d", p.Code, p.File, p.Line, p.Col)
}

// wantProblem fails unless problems hold exactly one problem with code, at
// file:line:col, of severity error, and gives it.
func wantProblem(t *testing.T, problems assay.Problems, code, file string, line, col int) assay.Problem {
	t.Helper()
	want := fmt.Sprintf("%s@%s:%d:%d", code, file, line, col)
	var got []string
	var found []assay.Problem
	for _, p := range problems {
		got = append(got, at(p))
		if p.Code == code {
			found = append(found, p)
		}
	}
	if len(found) != 1 || at(found[0]) != want {
		t.Fatalf("problems = %v, want one %s", got, want)
	}
	if found[0].Severity != assay.SeverityError || found[0].Message == "" {
		t.Fatalf("problem = %+v, want severity error with a message", found[0])
	}
	return found[0]
}

const flowFile = ".assay/flows/f.star"

// checkFlow checks a project holding one flow, flows/f.star.
func checkFlow(t *testing.T, src string) assay.Problems {
	t.Helper()
	return check(t, project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": src}))
}

func TestCleanProjectHasNoProblems(t *testing.T) {
	problems := checkFlow(t, `"""Passes."""

def verify(ctx):
    ctx.step("One is one")
    expect(1, "one").to_equal(1)
`)
	if len(problems) != 0 || problems.Blocking() {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestMissingDocstringIsAProblem(t *testing.T) {
	problems := checkFlow(t, `def verify(ctx):
    ctx.step("x")
`)
	p := wantProblem(t, problems, "missing_docstring", flowFile, 1, 1)
	if !strings.Contains(p.Hint, `"""`) {
		t.Errorf("hint = %q, want it to show a docstring", p.Hint)
	}
	if !problems.Blocking() {
		t.Error("Blocking() = false, want true")
	}
}

func TestPythonConstructsGiveHints(t *testing.T) {
	cases := []struct {
		name, code, line string
		col              int
		hint             string
	}{
		{"f-string", "python_fstring", `    x = f"id={ctx}"`, 9, "%"},
		{"with", "python_with", `    with open("x") as f:`, 5, "ctx.defer"},
		{"try", "python_try", `    try:`, 5, "check=False"},
		{"class", "python_class", `    class A:`, 5, "dict"},
		{"import", "python_import", `    import json`, 5, "load("},
		{"from import", "python_import", `    from os import path`, 5, "load("},
		{"decorator", "python_decorator", `    @cached`, 5, "call"},
		{"assert", "python_assert", `    assert 1 == 1`, 5, "expect("},
		{"raise", "python_raise", `    raise ValueError("x")`, 5, "fail("},
		{"global", "python_global", `    global x`, 5, "return"},
		{"nonlocal", "python_global", `    nonlocal x`, 5, "return"},
		{"del", "python_del", `    del x[0]`, 5, "pop"},
		{"yield", "python_yield", `    yield 1`, 5, "list"},
		{"async", "python_async", `    async def g():`, 5, "poll"},
		{"await", "python_async", `    x = await g()`, 9, "poll"},
		{"is", "python_is", `    x = 1 is None`, 11, "=="},
		{"walrus", "python_walrus", `    if (x := 1):`, 11, "own line"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			problems := checkFlow(t, "\"\"\"Uses Python.\"\"\"\n\ndef verify(ctx):\n"+c.line+"\n        pass\n")
			p := wantProblem(t, problems, c.code, flowFile, 4, c.col)
			if !strings.Contains(p.Hint, c.hint) {
				t.Errorf("hint = %q, want it to mention %q", p.Hint, c.hint)
			}
		})
	}
}

func TestEveryPythonConstructInAFileIsReported(t *testing.T) {
	problems := checkFlow(t, `"""Uses a lot of Python."""

import json

def verify(ctx):
    msg = f"x"  # an f-string: f"y"
    assert msg == "x", "not 'assert'"
`)
	var got []string
	for _, p := range problems {
		got = append(got, at(p))
	}
	want := []string{
		"python_import@" + flowFile + ":3:1",
		"python_fstring@" + flowFile + ":6:11",
		"python_assert@" + flowFile + ":7:5",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("problems = %v, want %v", got, want)
	}
}

func TestSyntaxErrorWithoutAPythonConstructIsAProblem(t *testing.T) {
	problems := checkFlow(t, `"""Does not parse."""

def verify(ctx):
    x = (1,
`)
	if len(problems) != 1 || problems[0].Code != "syntax_error" || problems[0].File != flowFile || problems[0].Line == 0 {
		t.Fatalf("problems = %v, want one located syntax_error", problems)
	}
}

// verifyBody is a flow whose verify holds body, at line 4 onward.
func verifyBody(body string) string {
	return "\"\"\"Checks something.\"\"\"\n\ndef verify(ctx):\n" + body
}

func TestDisabledFeaturesAreProblems(t *testing.T) {
	cases := []struct {
		name, src, code string
		line, col       int
		hint            string
	}{
		{"while", verifyBody("    while True:\n        pass\n"), "dialect_while", 4, 5, "poll("},
		{"top-level for", "\"\"\"Loops.\"\"\"\n\nfor x in []:\n    pass\n\ndef verify(ctx):\n    pass\n", "dialect_top_level_control", 3, 1, "function"},
		{"top-level if", "\"\"\"Branches.\"\"\"\n\nif True:\n    pass\n\ndef verify(ctx):\n    pass\n", "dialect_top_level_control", 3, 1, "function"},
		{"global reassignment", "\"\"\"Reassigns.\"\"\"\n\nx = 1\nx = 2\n\ndef verify(ctx):\n    pass\n", "dialect_global_reassign", 4, 1, "new name"},
		{"direct recursion", "\"\"\"Recurses.\"\"\"\n\ndef fact(n):\n    return 1 if n <= 1 else n * fact(n - 1)\n\ndef verify(ctx):\n    pass\n", "dialect_recursion", 3, 5, "for loop"},
		{"undefined name", verifyBody("    expect(nope, \"x\").to_equal(1)\n"), "undefined_name", 4, 12, "load("},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := wantProblem(t, checkFlow(t, c.src), c.code, flowFile, c.line, c.col)
			if !strings.Contains(p.Hint, c.hint) {
				t.Errorf("hint = %q, want it to mention %q", p.Hint, c.hint)
			}
		})
	}
}

func TestMutualRecursionNamesEachFunction(t *testing.T) {
	problems := checkFlow(t, `"""Recurses through two functions."""

def even(n):
    return True if n == 0 else odd(n - 1)

def odd(n):
    return False if n == 0 else even(n - 1)

def verify(ctx):
    pass
`)
	var got []string
	for _, p := range problems {
		got = append(got, at(p)+" "+p.Message)
	}
	if len(problems) != 2 || !strings.Contains(got[0], ":3:5 even calls itself through odd") || !strings.Contains(got[1], ":6:5 odd calls itself through even") {
		t.Fatalf("problems = %v, want even and odd each reported", got)
	}
}

func TestStructuralErrorsAreProblems(t *testing.T) {
	cases := []struct {
		name, src, code string
		line, col       int
	}{
		{"no verify", "\"\"\"Checks nothing.\"\"\"\n\ndef setup(ctx):\n    pass\n", "missing_verify", 1, 1},
		{"teardown", verifyBody("    pass\n\ndef teardown(ctx):\n    pass\n"), "reserved_function", 6, 5},
		{"run", verifyBody("    pass\n\ndef run(ctx):\n    pass\n"), "reserved_function", 6, 5},
		{"undeclared surface", verifyBody("    pass\n\ndef setup(ctx, nowhere):\n    pass\n"), "undeclared_surface", 6, 16},
		{"data in setup", verifyBody("    pass\n\ndef setup(ctx, data):\n    pass\n"), "data_in_setup", 6, 16},
		{"verify without ctx", "\"\"\"No ctx.\"\"\"\n\ndef verify():\n    pass\n", "bad_phase_params", 3, 1},
		{"phase default", "\"\"\"Default.\"\"\"\n\ndef verify(ctx, api = 1):\n    pass\n", "bad_phase_params", 3, 17},
		{"uid prefix", verifyBody("    ctx.uid(\"Cust\")\n"), "uid_prefix", 4, 13},
		{"uid prefix by keyword", verifyBody("    ctx.uid(prefix = \"a-b\")\n"), "uid_prefix", 4, 22},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblem(t, checkFlow(t, c.src), c.code, flowFile, c.line, c.col)
		})
	}
}

func TestValidUIDPrefixIsNoProblem(t *testing.T) {
	if problems := checkFlow(t, verifyBody("    ctx.uid(\"abcdefghijkl\")\n")); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestDataAsASurfaceNameIsAProblem(t *testing.T) {
	problems := check(t, project(t, map[string]string{
		"config.yaml":  "version: 1\nsurfaces:\n  data:\n    type: terminal\n",
		"flows/f.star": verifyBody("    pass\n"),
	}))
	wantProblem(t, problems, "data_surface", ".assay/config.yaml", 0, 0)
}

func TestFlowHeaderMistakesAreProblems(t *testing.T) {
	cases := []struct {
		name, header, code string
		line, col          int
		msg                string
	}{
		{"called twice", "flow(tags = [\"a\"])\nflow(tags = [\"b\"])", "header_repeated", 4, 5, flowFile + ":3:5"},
		{"assigned", `flow = flow(tags = ["smoke"])`, "header_assigned", 3, 1, "referenced before assignment"},
		{"positional argument", `flow("2m")`, "header_args", 3, 5, "keyword"},
		{"unknown argument", `flow(retries = 3)`, "header_args", 3, 5, "retries"},
		{"bad timeout", `flow(timeout = "soon")`, "header_timeout", 3, 5, "timeout"},
		{"non-positive timeout", `flow(timeout = "0s")`, "header_timeout", 3, 5, "positive"},
		{"tags not a list", `flow(tags = "smoke")`, "header_tags", 3, 5, "list"},
		{"tag not a string", `flow(tags = [1])`, "header_tags", 3, 5, "tags[0]"},
		{"empty tag", `flow(tags = [""])`, "header_tags", 3, 5, "non-empty"},
		{"tag with a comma", `flow(tags = ["a,b"])`, "header_tags", 3, 5, "commas"},
		{"duplicate tag", `flow(tags = ["a", "a"])`, "header_tags", 3, 5, "twice"},
		{"not a literal", "T = [\"a\"]\nflow(tags = T)", "header_not_literal", 4, 13, "literal"},
		{"repeated argument", `flow(tags = ["a"], tags = ["b"])`, "header_args", 3, 20, "repeated"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := wantProblem(t, checkFlow(t, tagged(c.header)), c.code, flowFile, c.line, c.col)
			if !strings.Contains(p.Message+p.Hint, c.msg) {
				t.Errorf("problem %v does not mention %q", p, c.msg)
			}
		})
	}
	t.Run("nested", func(t *testing.T) {
		wantProblem(t, checkFlow(t, verifyBody("    flow(tags = [\"late\"])\n")), "header_nested", flowFile, 4, 9)
		wantProblem(t, checkFlow(t, tagged(`late = lambda: flow(tags = ["late"])`)), "header_nested", flowFile, 3, 20)
	})
}

func TestProblemsAcrossFilesAreAllReported(t *testing.T) {
	problems := check(t, project(t, map[string]string{
		"config.yaml":     minimalConfig,
		"flows/a.star":    "def verify(ctx):\n    pass\n",
		"flows/b/c.star":  verifyBody("    with x:\n        pass\n"),
		"flows/ok.star":   verifyBody("    pass\n"),
		"flows/d.star":    "\"\"\"Two problems.\"\"\"\n\ndef run(ctx):\n    pass\n",
		"helpers/x.star":  "not a flow(",
		"flows/notes.txt": "not a flow either",
	}))
	var got []string
	for _, p := range problems {
		got = append(got, at(p))
	}
	want := []string{
		"missing_docstring@.assay/flows/a.star:1:1",
		"python_with@.assay/flows/b/c.star:4:5",
		"reserved_function@.assay/flows/d.star:3:5",
		"missing_verify@.assay/flows/d.star:1:1",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("problems = %v, want %v", got, want)
	}
}

// c1541 and c6169 are flow ids whose sha256 starts with the same 6 hex
// chars, 926595, so they share a flowcode.
func TestFlowcodeCollisionNamesBothFlows(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":      minimalConfig,
		"flows/c1541.star": verifyBody("    pass\n"),
		"flows/c6169.star": verifyBody("    pass\n"),
		"flows/other.star": verifyBody("    pass\n"),
	})
	problems := check(t, root)
	if len(problems) != 2 {
		t.Fatalf("problems = %v, want one per colliding flow", problems)
	}
	for i, id := range []string{"c1541", "c6169"} {
		p := problems[i]
		if p.Code != "flowcode_collision" || p.Severity != assay.SeverityError || p.File != ".assay/flows/"+id+".star" ||
			!strings.Contains(p.Message, "c1541") || !strings.Contains(p.Message, "c6169") || !strings.Contains(p.Message, "926595") {
			t.Errorf("problem = %+v, want a flowcode_collision in %s naming both flows and the flowcode", p, id)
		}
	}

	// Checking only a flow outside the collision reports nothing; running
	// a colliding flow is refused.
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	if problems, err := p.Check(context.Background(), assay.CheckOptions{Flows: []string{"other"}}); err != nil || len(problems) != 0 {
		t.Errorf("Check(other) = %v, %v; want no problems", problems, err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{Flows: []string{"c1541"}})
	if err != nil {
		t.Fatal(err)
	}
	if codes := problemCodes(res.Problems); res.Outcome != assay.OutcomePreflightFailed || codes != "flowcode_collision" {
		t.Errorf("Run(c1541) ended %s with %q, want preflight_failed on the collision", res.Outcome, codes)
	}
}

func TestCheckRefusesAnUnknownFlow(t *testing.T) {
	p, err := assay.Open(project(t, map[string]string{"config.yaml": minimalConfig}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(context.Background(), assay.CheckOptions{Flows: []string{"nope"}}); !errors.Is(err, assay.ErrUnknownFlow) {
		t.Fatalf("Check error = %v, want ErrUnknownFlow", err)
	}
}

func TestCheckTouchesNoEnvironment(t *testing.T) {
	t.Setenv(assay.EnvVar, "")
	hits := 0
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { hits++ }))
	defer srv.Close()
	marker := filepath.Join(t.TempDir(), "ran")
	problems := check(t, project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  sh: { type: terminal }
environments:
  local:
    api: { base_url: "` + srv.URL + `/${cmd:touch ` + marker + `}" }
    sh: {}
`,
		"flows/f.star": `"""Calls the API."""

def verify(ctx, api, sh):
    ctx.step("Ping")
    api.get("/ping")
    sh.run("touch ` + marker + `")
`,
	}))
	if len(problems) != 1 || problems[0].Code != "environment_not_checked" || problems[0].Severity != assay.SeverityHint {
		t.Fatalf("problems = %v, want only the environment_not_checked hint", problems)
	}
	if hits != 0 {
		t.Errorf("Check made %d requests, want none", hits)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("Check ran a command")
	}
}

// problemCodes gives the codes of problems, space-separated.
func problemCodes(problems assay.Problems) string {
	var codes []string
	for _, p := range problems {
		codes = append(codes, p.Code)
	}
	return strings.Join(codes, " ")
}

func TestAMistakeIsReportedOnce(t *testing.T) {
	cases := map[string]string{
		"repeated header argument": tagged(`flow(tags = ["a"], tags = ["b"])`),
		"undefined header name":    tagged(`flow(tags = NOPE)`),
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			if problems := checkFlow(t, src); len(problems) != 1 {
				t.Fatalf("problems = %v, want one", problems)
			}
		})
	}
}

func TestUIDPrefixCheckIsOnlyForCtx(t *testing.T) {
	problems := checkFlow(t, `"""Calls uid on something else."""

def make(c):
    return c.uid("Bad")

def verify(ctx):
    other = struct(uid = lambda p: p)
    other.uid("Bad2")
    make(ctx)
`)
	wantProblem(t, problems, "uid_prefix", flowFile, 4, 18)
}

func TestDuplicatePhaseParameterIsOneProblem(t *testing.T) {
	cases := map[string]string{
		"ctx twice":     "\"\"\"Dup.\"\"\"\n\ndef verify(ctx, ctx):\n    pass\n",
		"surface twice": "\"\"\"Dup.\"\"\"\n\ndef verify(ctx, sh, sh):\n    pass\n",
	}
	cols := map[string]int{"ctx twice": 17, "surface twice": 21}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{
				"config.yaml":  "version: 1\nsurfaces:\n  sh: { type: terminal }\n",
				"flows/f.star": src,
			}))
			if len(problems) != 1 {
				t.Fatalf("problems = %v, want one", problems)
			}
			wantProblem(t, problems, "bad_phase_params", flowFile, 3, cols[name])
		})
	}
}
