package assay_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/http"
	"github.com/abellagonzalo/assay/surfaces/sql"
	"github.com/abellagonzalo/assay/surfaces/terminal"
)

func reference(t *testing.T, section string) string {
	t.Helper()
	out, err := assay.Reference(section)
	if err != nil {
		t.Fatalf("Reference(%q): %v", section, err)
	}
	return string(out)
}

func TestTheReferenceHasOneSectionPerPartOfTheContract(t *testing.T) {
	got := assay.ReferenceSections()

	want := []string{"contract", "dsl", "terminal", "http", "sql", "problems", "examples"}
	if !slices.Equal(got, want) {
		t.Errorf("sections = %v, want %v", got, want)
	}
}

func TestTheWholeReferenceHoldsEverySection(t *testing.T) {
	all := reference(t, "")

	for _, s := range assay.ReferenceSections() {
		if !strings.Contains(all, reference(t, s)) {
			t.Errorf("the whole reference lacks section %q", s)
		}
	}
}

func TestOneSectionHoldsOnlyItself(t *testing.T) {
	got := reference(t, "http")

	if !strings.Contains(got, "with_headers") {
		t.Errorf("the http section lacks with_headers:\n%s", got)
	}
	for _, other := range []string{"query(", "## Problem codes", "ctx.step"} {
		if strings.Contains(got, other) {
			t.Errorf("the http section holds %q", other)
		}
	}
}

func TestAnUnknownSectionIsAUsageError(t *testing.T) {
	_, err := assay.Reference("nope")

	if !errors.Is(err, assay.ErrUsage) {
		t.Fatalf("err = %v, want a usage error", err)
	}
	if !strings.Contains(err.Error(), "http") {
		t.Errorf("the error does not list the sections: %v", err)
	}
}

func TestEveryPrimitiveOfEveryBuiltinTypeIsDocumentedWithParamsAndReturns(t *testing.T) {
	for _, typ := range []*surface.Type{&terminal.Type, &http.Type, &sql.Type} {
		got := reference(t, typ.Name)
		for _, p := range typ.Primitives {
			if !strings.Contains(got, "`"+p.Name+"(") {
				t.Errorf("%s: primitive %s is not documented", typ.Name, p.Name)
			}
			for _, param := range p.Params {
				if !strings.Contains(got, "`"+param.Name+"`") {
					t.Errorf("%s.%s: param %s is not documented", typ.Name, p.Name, param.Name)
				}
			}
			if p.Returns != nil {
				if !strings.Contains(got, p.Returns.Name) {
					t.Errorf("%s.%s: return shape %s is not documented", typ.Name, p.Name, p.Returns.Name)
				}
				for _, f := range p.Returns.Fields {
					if !strings.Contains(got, "`"+f.Name+"`") {
						t.Errorf("%s.%s: field %s is not documented", typ.Name, p.Name, f.Name)
					}
				}
				for _, m := range p.Returns.Methods {
					if !strings.Contains(got, "`"+m.Name+"(") {
						t.Errorf("%s.%s: method %s is not documented", typ.Name, p.Name, m.Name)
					}
				}
			}
		}
	}
}

func TestEveryBindingFieldOfEveryBuiltinTypeIsDocumented(t *testing.T) {
	want := map[string][]string{
		"terminal": {"cwd", "env", "inherit_env"},
		"http":     {"base_url", "headers", "follow_redirects", "tls", "tls.ca_file", "tls.insecure"},
		"sql":      {"dsn", "read_only"},
	}
	for typ, keys := range want {
		got := reference(t, typ)
		for _, k := range keys {
			if !strings.Contains(got, "`"+k+"`") {
				t.Errorf("%s: binding field %s is not documented", typ, k)
			}
		}
	}
}

func TestEveryCommonCallParamIsDocumented(t *testing.T) {
	got := reference(t, "dsl")

	for _, want := range []string{"`check`", "`timeout`", "`redact`"} {
		if !strings.Contains(got, want) {
			t.Errorf("the dsl section does not document %s", want)
		}
	}
}

func TestEveryProblemCodeTheEngineCanEmitIsDocumented(t *testing.T) {
	got := reference(t, "problems")

	for _, info := range problem.Registry {
		if !strings.Contains(got, "`"+string(info.Code)+"`") {
			t.Errorf("problem code %s is not documented", info.Code)
		}
	}
}

func TestTheDSLSectionNamesEveryMemberAndGlobal(t *testing.T) {
	got := reference(t, "dsl")

	for _, want := range []string{
		"ctx.step", "ctx.log", "ctx.defer", "ctx.run_id", "ctx.uid", "ctx.random", "ctx.now", "ctx.secret", "ctx.redact",
		"expect(", "poll(", "flow(", "resource(", "struct(", "fail(", "time",
		"to_equal", "to_contain", "to_match", "to_be_at_least", "to_be_at_most", "not_",
		"poll_attempt", "expect.final",
		"setup(ctx", "verify(ctx", "data",
		"pass", "fail", "error", "skipped", "author", "environment",
		"completed", "aborted", "preflight_failed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the dsl section lacks %q", want)
		}
	}
}

func TestTheDSLSectionStatesTimeoutsAbortAndTheCleanupGrace(t *testing.T) {
	got := reference(t, "dsl")

	for _, want := range []string{
		"--flow-timeout", "defaults.timeouts.flow", "10m",
		"timeout (scope: <scope>): did not finish within <d>", "interrupted",
		"run aborted: <reason>", "SIGINT", "exit code is 4", "60s", "not_finished", "not_run",
		"busy Starlark loop",
		"remaining time",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the dsl section lacks %q", want)
		}
	}
}

func TestTheDSLSectionStatesTheLimits(t *testing.T) {
	got := reference(t, "dsl")

	for _, want := range []string{"4 MiB", "10 MiB", "10,000 rows", "32 MiB", "64 KiB", "50,000,000"} {
		if !strings.Contains(got, want) {
			t.Errorf("the dsl section lacks the limit %q", want)
		}
	}
}

func TestTheHTTPSectionStatesTheRedirectRules(t *testing.T) {
	got := reference(t, "http")

	for _, want := range []string{"same-origin", "redirect_refused", "cross-origin", "10"} {
		if !strings.Contains(got, want) {
			t.Errorf("the http section lacks %q", want)
		}
	}
}

func TestTheContractForbidsWeakeningAnExpectationAndAdmitsRedactionIsBestEffort(t *testing.T) {
	got := reference(t, "contract")

	for _, want := range []string{
		"never weaken, delete or `.not_`-flip an expectation",
		"cite `e<seq>` plus the run id",
		"best-effort",
		"unregistered secrets",
		"under 6 characters",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the contract lacks %q", want)
		}
	}
}

func TestTheProblemsSectionStatesHowCheckPicksItsEnvironment(t *testing.T) {
	got := reference(t, "problems")

	for _, want := range []string{"ASSAY_ENV", "defaults.environment", "environment_not_checked", "--env <name>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the problems section lacks %q", want)
		}
	}
}

var exampleBlock = regexp.MustCompile("(?s)```python\n(.*?)```")

func TestEveryCanonicalExamplePassesCheck(t *testing.T) {
	blocks := exampleBlock.FindAllStringSubmatch(reference(t, "examples"), -1)
	if len(blocks) < 3 {
		t.Fatalf("found %d examples, want at least 3", len(blocks))
	}
	files := map[string]string{
		"config.yaml": `version: 1
surfaces:
  api: { type: http }
  db: { type: sql }
  shell: { type: terminal }
secrets:
  api_token: {}
environments:
  local:
    api: { base_url: "http://localhost:8080" }
    db: { dsn: "postgres://u:p@localhost/db" }
    shell: {}
`,
	}
	for i, b := range blocks {
		files[fmt.Sprintf("flows/example%d.star", i)] = b[1]
	}
	p, err := assay.Open(project(t, files))
	if err != nil {
		t.Fatal(err)
	}

	problems, err := p.Check(context.Background(), assay.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}

	for _, pr := range problems {
		t.Errorf("%v", pr)
	}
}

func TestNoPlaceholderSurvivesInTheReference(t *testing.T) {
	if got := reference(t, ""); strings.Contains(got, "{{") {
		t.Errorf("the reference holds an unfilled placeholder near %q", got[strings.Index(got, "{{"):][:30])
	}
}

func TestSurfaceTypesWithAnEndpointFieldDocumentViaAndTheTunnelEscapeHatch(t *testing.T) {
	for _, section := range []string{"http", "sql"} {
		got := reference(t, section)
		for _, want := range []string{"k8s-port-forward", "{endpoint}", "kubectl port-forward"} {
			if !strings.Contains(got, want) {
				t.Errorf("the %s section does not mention %q", section, want)
			}
		}
	}
	if got := reference(t, "terminal"); strings.Contains(got, "k8s-port-forward") {
		t.Errorf("the terminal section documents via, which a terminal binding cannot take")
	}
}

func TestSurfaceTypesWithAnEndpointFieldDocumentTheTeleportTunnel(t *testing.T) {
	for _, section := range []string{"http", "sql"} {
		got := reference(t, section)
		for _, want := range []string{"Reaching it through Teleport", "teleport-db", "db_user", "teleport_tsh", "teleport_session", "teleport_database", "teleport_tunnel", "tsh login", "tsh proxy db --tunnel", "expires mid-run"} {
			if !strings.Contains(got, want) {
				t.Errorf("the %s section does not mention %q", section, want)
			}
		}
	}
}
