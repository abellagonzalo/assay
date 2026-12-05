package assay_test

import (
	"context"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

const shellConfig = `version: 1
surfaces:
  shell: { type: terminal }
  api: { type: http }
  db: { type: sql }
environments:
  local:
    shell: {}
    db: { dsn: "postgres://localhost/x" }
`

// checkSchema checks a project with shellConfig holding one flow whose
// verify body is body.
func checkSchema(t *testing.T, body string) assay.Problems {
	t.Helper()
	return check(t, project(t, map[string]string{"config.yaml": shellConfig,
		"flows/f.star": "\"\"\"Uses surfaces.\"\"\"\n\ndef verify(ctx, shell, api, db):\n    ctx.step(\"s\")\n" + body}))
}

// checkSurfaceFlow checks a project with shellConfig holding the flow src.
func checkSurfaceFlow(t *testing.T, src string) assay.Problems {
	t.Helper()
	return check(t, project(t, map[string]string{"config.yaml": shellConfig, "flows/f.star": src}))
}

func TestUnknownPrimitiveIsAProblem(t *testing.T) {
	problems := checkSchema(t, "    shell.runn(\"ls\")\n")
	p := wantProblem(t, problems, "unknown_primitive", flowFile, 5, 11)
	if !strings.Contains(p.Message, "runn") || !strings.Contains(p.Hint, "run") {
		t.Errorf("problem = %+v, want it to name runn and suggest run", p)
	}
}

func TestUnknownKeywordArgumentIsAProblem(t *testing.T) {
	problems := checkSchema(t, "    shell.run(\"ls\", bogus = 1)\n")
	p := wantProblem(t, problems, "unknown_param", flowFile, 5, 21)
	if !strings.Contains(p.Hint, "stdin") || !strings.Contains(p.Hint, "timeout") {
		t.Errorf("hint = %q, want it to list the parameters, check= and timeout= included", p.Hint)
	}
}

func TestEngineParamsAreKnownToEveryPrimitive(t *testing.T) {
	problems := checkSchema(t, "    shell.run(\"ls\", check = False, timeout = \"5s\")\n    api.get(\"/\", timeout = 3)\n")
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestWrongLiteralTypeIsAProblem(t *testing.T) {
	cases := []struct {
		name, line string
		col        int
	}{
		{"positional", `    shell.run(1)`, 15},
		{"keyword", `    shell.run("ls", env = ["A"])`, 27},
		{"engine param", `    shell.run("ls", check = "yes")`, 29},
		{"bad duration", `    shell.run("ls", timeout = "soon")`, 31},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantProblem(t, checkSchema(t, c.line+"\n"), "param_type", flowFile, 5, c.col)
		})
	}
}

func TestMissingAndExtraArgumentsAreProblems(t *testing.T) {
	wantProblem(t, checkSchema(t, "    shell.run(stdin = \"x\")\n"), "missing_param", flowFile, 5, 11)
	wantProblem(t, checkSchema(t, "    shell.run(None)\n"), "missing_param", flowFile, 5, 11)
	wantProblem(t, checkSchema(t, "    shell.run(\"ls\", \"in\", {}, \"/\", 1)\n"), "too_many_args", flowFile, 5, 36)
	// Arguments passed with * or ** cannot be counted.
	if problems := checkSchema(t, "    a = [\"ls\"]\n    shell.run(*a)\n"); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestResultAttributesAreChecked(t *testing.T) {
	problems := checkSchema(t, "    r = shell.run(\"ls\")\n    expect(r.stdot, \"out\").to_equal(\"\")\n    expect(r.json(), \"json\").to_equal({})\n")
	p := wantProblem(t, problems, "unknown_attribute", flowFile, 6, 14)
	if !strings.Contains(p.Hint, "stdout") {
		t.Errorf("hint = %q, want it to suggest stdout", p.Hint)
	}
}

func TestLocalNameBoundOnceFromAResultIsChecked(t *testing.T) {
	problems := checkSchema(t, "    r = api.get(\"/\")\n    expect(r.stat, \"status\").to_equal(200)\n")
	wantProblem(t, problems, "unknown_attribute", flowFile, 6, 14)
}

func TestDerivedSurfaceIsChecked(t *testing.T) {
	problems := checkSchema(t, "    authed = api.with_headers({\"a\": \"b\"})\n    authed.gett(\"/\")\n")
	wantProblem(t, problems, "unknown_primitive", flowFile, 6, 12)
}

func TestReassignedNamesAreNotChecked(t *testing.T) {
	problems := checkSchema(t, "    r = shell.run(\"ls\")\n    r = struct(x = 1)\n    expect(r.x, \"x\").to_equal(1)\n    f = lambda shell: shell.anything\n")
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestParamsReassignedOnceAreNotChecked(t *testing.T) {
	cases := map[string]string{
		"ctx":            "\"\"\"Reassigns ctx.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"s\")\n    ctx = api\n",
		"surface":        "\"\"\"Reassigns a surface.\"\"\"\n\ndef verify(ctx, shell, api):\n    ctx.step(\"s\")\n    shell.run(\"ls\")\n    shell = api\n",
		"local function": "\"\"\"Reassigns a local function's parameter.\"\"\"\n\ndef listing(shell, api):\n    shell.run(\"ls\")\n    shell = api\n\ndef verify(ctx, api):\n    ctx.step(\"s\")\n    listing(struct(run = lambda c: c), api)\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			if problems := checkSurfaceFlow(t, src); len(problems) != 0 {
				t.Fatalf("problems = %v, want none", problems)
			}
		})
	}
}

func TestSecretTakesAStringLiteral(t *testing.T) {
	problems := checkSchema(t, "    name = \"token\"\n    ctx.secret(name)\n    ctx.secret(\"token\")\n")
	wantProblem(t, problems, "secret_not_literal", flowFile, 6, 16)
}

// checkEnv checks every flow of the project at root under env.
func checkEnv(t *testing.T, root, env string) assay.Problems {
	t.Helper()
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	problems, err := p.Check(context.Background(), assay.CheckOptions{Env: env})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return problems
}

func TestCheckUnknownEnvironmentIsAProblem(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig, "flows/f.star": "\"\"\"Passes.\"\"\"\n\ndef verify(ctx):\n    ctx.step(\"s\")\n"})
	problems := checkEnv(t, root, "missing")
	p := wantProblem(t, problems, "unknown_environment", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Hint, "local") {
		t.Errorf("hint = %q, want it to list the environments", p.Hint)
	}
}

func TestUnboundSurfaceIsAWarningUnderEnvOnly(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig,
		"flows/f.star": "\"\"\"Calls the API.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"s\")\n    api.get(\"/\")\n"})
	if problems := checkEnv(t, root, ""); len(problems) != 0 {
		t.Fatalf("without env: problems = %v, want none", problems)
	}
	problems := checkEnv(t, root, "local")
	if len(problems) != 1 || at(problems[0]) != "unbound_surface@.assay/flows/f.star:3:17" || problems[0].Severity != assay.SeverityWarning {
		t.Fatalf("problems = %v, want one unbound_surface warning at 3:17", problems)
	}
	if problems.Blocking() {
		t.Error("Blocking() = true, want false: the run skips the flow")
	}
}

func TestPrimitiveConfigCheckRunsUnderEnvOnly(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig,
		"flows/f.star": "\"\"\"Writes.\"\"\"\n\ndef verify(ctx, db):\n    ctx.step(\"s\")\n    db.execute(\"DELETE FROM t\", expect_rows = 1)\n"})
	if problems := checkEnv(t, root, ""); len(problems) != 0 {
		t.Fatalf("without env: problems = %v, want none", problems)
	}
	p := wantProblem(t, checkEnv(t, root, "local"), "primitive_unavailable", flowFile, 5, 8)
	if !strings.Contains(p.Message, "local") || !strings.Contains(p.Message, "read") {
		t.Errorf("message = %q, want it to name the environment and why", p.Message)
	}
}

func TestAliasedPrimitiveIsCheckedUnderEnv(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig,
		"flows/f.star": "\"\"\"Writes.\"\"\"\n\ndef verify(ctx, db):\n    ctx.step(\"s\")\n    f = db.execute\n    f(\"DELETE FROM t\", expect_rows = 1)\n"})
	if problems := checkEnv(t, root, ""); len(problems) != 0 {
		t.Fatalf("without env: problems = %v, want none", problems)
	}
	wantProblem(t, checkEnv(t, root, "local"), "primitive_unavailable", flowFile, 5, 12)
}

func TestChainedAndInlineUsesAreChecked(t *testing.T) {
	wantProblem(t, checkSchema(t, "    api.with_headers({}).gett(\"/\")\n"), "unknown_primitive", flowFile, 5, 26)
	p := wantProblem(t, checkSchema(t, "    expect(api.get(\"/\").stat, \"s\").to_equal(200)\n"), "unknown_attribute", flowFile, 5, 25)
	if !strings.Contains(p.Hint, "status") {
		t.Errorf("hint = %q, want it to suggest status", p.Hint)
	}
}

func TestParamPassedTwiceIsAProblem(t *testing.T) {
	p := wantProblem(t, checkSchema(t, "    shell.run(\"ls\", cmd = \"x\")\n"), "duplicate_param", flowFile, 5, 21)
	if !strings.Contains(p.Message, "cmd") {
		t.Errorf("message = %q, want it to name cmd", p.Message)
	}
}

func TestNonPositiveTimeoutIsAProblem(t *testing.T) {
	for name, arg := range map[string]string{"zero": "0", "negative": "-1", "negative duration": `"-5s"`, "zero float": "0.0"} {
		t.Run(name, func(t *testing.T) {
			wantProblem(t, checkSchema(t, "    shell.run(\"ls\", timeout = "+arg+")\n"), "param_value", flowFile, 5, 31)
		})
	}
	if problems := checkSchema(t, "    shell.run(\"ls\", timeout = 0.5)\n"); len(problems) != 0 {
		t.Fatalf("problems = %v, want none for a positive timeout", problems)
	}
}

func TestSurfacePassedToALocalFunctionIsChecked(t *testing.T) {
	src := `"""Uses a local function."""

def fetch(ctx, client, path):
    return client.gett(path)

def wipe(d):
    d.execute("DELETE FROM t")

def verify(ctx, api, db):
    ctx.step("s")
    fetch(ctx, api, "/")
    fetch(ctx, client = api, path = "/x")
    wipe(db)
`
	root := project(t, map[string]string{"config.yaml": shellConfig, "flows/f.star": src})
	wantProblem(t, check(t, root), "unknown_primitive", flowFile, 4, 19)
	wantProblem(t, checkEnv(t, root, "local"), "primitive_unavailable", flowFile, 7, 7)
}

func TestLocalFunctionsWhoseArgumentsAreNotKnownAreNotChecked(t *testing.T) {
	src := `"""Uses local functions the check cannot follow."""

def mixed(x):
    return x.anything

def rebinds(x):
    x = struct(anything = 1)
    return x.anything

def nested(x):
    return x.anything

def shadowed(x):
    return x.anything

def defaulted(x = None):
    return x.anything

def aliased(x):
    return x.anything

def listed(x):
    return x.anything

def called_at_top(x):
    return x.anything

ALIAS = aliased
FNS = [listed]
TOP = called_at_top(struct(anything = 1))

def verify(ctx, api, shell):
    ctx.step("s")
    mixed(api)
    mixed(struct(anything = 1))
    mixed(shell)
    rebinds(api)
    f = lambda: nested(api)
    f()
    shadowed = lambda x: x
    shadowed(api)
    defaulted()
    defaulted(api)
    aliased(api)
    ALIAS(struct(anything = 1))
    listed(api)
    FNS[0](struct(anything = 1))
    called_at_top(api)
`
	if problems := checkSurfaceFlow(t, src); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestLocalFunctionDeferredWithASurfaceIsChecked(t *testing.T) {
	src := `"""Cleans up."""

def delete_customer(api, id):
    api.delet("/customers/" + id)

def verify(ctx, api):
    ctx.step("create")
    c = api.post("/customers", json = {}).json()
    ctx.defer(delete_customer, api, c["id"])
`
	wantProblem(t, checkSurfaceFlow(t, src), "unknown_primitive", flowFile, 4, 9)
}

func TestDeferredLocalFunctionsWhoseArgumentsAreNotKnownAreNotChecked(t *testing.T) {
	src := `"""Defers local functions the check cannot follow."""

def mixed(x):
    x.anything()

def in_lambda(x):
    x.anything()

def spread(x):
    x.anything()

def verify(ctx, api):
    ctx.step("s")
    ctx.defer(mixed, api)
    mixed(struct(anything = lambda: None))
    f = lambda: ctx.defer(in_lambda, api)
    f()
    ctx.defer(spread, *[api])
`
	if problems := checkSurfaceFlow(t, src); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestDeferThroughAReboundCtxIsNotFollowed(t *testing.T) {
	src := `"""Rebinds ctx."""

def cleanup(x):
    x.anything()

def verify(ctx, api):
    ctx.step("s")
    ctx = struct(defer = lambda f, x: None)
    ctx.defer(cleanup, api)
`
	if problems := checkSurfaceFlow(t, src); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestDeferredPrimitiveArgumentsAreChecked(t *testing.T) {
	wantProblem(t, checkSchema(t, "    ctx.defer(api.delete)\n"), "missing_param", flowFile, 5, 19)
	wantProblem(t, checkSchema(t, "    ctx.defer(api.delete, \"/x\", bogus = 1)\n"), "unknown_param", flowFile, 5, 33)
	wantProblem(t, checkSchema(t, "    d = api.delete\n    ctx.defer(d)\n"), "missing_param", flowFile, 6, 15)
	if problems := checkSchema(t, "    ctx.defer(api.delete, \"/x\", timeout = \"5s\")\n    ctx.defer(api.delete, *[\"/x\"])\n"); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestRedactThatIsNoListOfStringsIsAProblem(t *testing.T) {
	for name, c := range map[string]struct {
		arg string
		col int
	}{"bare string": {`"session"`, 30}, "non-string key": {`["session", 1]`, 42}} {
		t.Run(name, func(t *testing.T) {
			p := wantProblem(t, checkSchema(t, "    shell.run(\"ls\", redact = "+c.arg+")\n"), "param_type", flowFile, 5, c.col)
			if !strings.Contains(p.Message+p.Hint, `redact=["session"]`) {
				t.Errorf("problem = %+v, want it to show redact=[\"session\"]", p)
			}
		})
	}
	if problems := checkSchema(t, "    shell.run(\"ls\", redact = [\"session\"])\n"); len(problems) != 0 {
		t.Fatalf("problems = %v, want none for a list of key names", problems)
	}
}
