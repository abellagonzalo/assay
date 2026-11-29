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

func TestSecretTakesAStringLiteral(t *testing.T) {
	problems := checkSchema(t, "    name = \"token\"\n    ctx.secret(name)\n    ctx.secret(\"token\")\n")
	wantProblem(t, problems, "secret_not_literal", flowFile, 6, 16)
}

// checkEnv checks every flow of the project at root under env.
func checkEnv(t *testing.T, root, env string) assay.Problems {
	t.Helper()
	p, err := assay.Open(root)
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
		"flows/f.star": "\"\"\"Writes.\"\"\"\n\ndef verify(ctx, db):\n    ctx.step(\"s\")\n    db.execute(\"DELETE FROM t\")\n"})
	if problems := checkEnv(t, root, ""); len(problems) != 0 {
		t.Fatalf("without env: problems = %v, want none", problems)
	}
	p := wantProblem(t, checkEnv(t, root, "local"), "primitive_unavailable", flowFile, 5, 8)
	if !strings.Contains(p.Message, "local") || !strings.Contains(p.Message, "read") {
		t.Errorf("message = %q, want it to name the environment and why", p.Message)
	}
}
