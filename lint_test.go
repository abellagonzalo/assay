package assay_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// lintFlow checks a flow whose verify body is body, after one step, and
// gives the problems.
func lintFlow(t *testing.T, body string) assay.Problems {
	t.Helper()
	return checkSurfaceFlow(t, "\"\"\"Lints.\"\"\"\n\ndef verify(ctx, shell, api, db):\n    ctx.step(\"s\")\n"+body)
}

// wantWarning fails unless problems hold exactly one problem, a warning
// with code at flowFile:line:col, and gives it.
func wantWarning(t *testing.T, problems assay.Problems, code string, line, col int) assay.Problem {
	t.Helper()
	want := fmt.Sprintf("%s@%s:%d:%d", code, flowFile, line, col)
	if len(problems) != 1 || at(problems[0]) != want {
		t.Fatalf("problems = %v, want only %s", problems, want)
	}
	p := problems[0]
	if p.Severity != assay.SeverityWarning || p.Message == "" || p.Hint == "" {
		t.Fatalf("problem = %+v, want a warning with a message and a hint", p)
	}
	if problems.Blocking() {
		t.Error("Blocking() = true, want false: lints are warnings")
	}
	return p
}

func TestURLAndHostLiteralsAreWarned(t *testing.T) {
	cases := []struct {
		name, lit string
	}{
		{"url", `"https://staging.example.com/orders"`},
		{"url inside text", `"see http://example.org/x for more"`},
		{"dsn", `"postgres://u:p@db:5432/x"`},
		{"hostname", `"api.example.com"`},
		{"hostname with port", `"orders.internal:8080"`},
		{"localhost", `"localhost:8080"`},
		{"ip", `"10.0.3.7"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := wantWarning(t, lintFlow(t, "    x = "+c.lit+"\n"), "url_literal", 5, 9)
			if !strings.Contains(p.Hint, "binding") {
				t.Errorf("hint = %q, want it to point at bindings", p.Hint)
			}
		})
	}
}

func TestURLLintIsQuietOnNearMisses(t *testing.T) {
	for _, lit := range []string{
		`"/orders/1"`, `"orders.created"`, `"report.json"`, `"v1.2.3"`, `"@helpers/x.star"`,
		`"not a host. Really."`, `"a://"`, `"1.5"`, `"user@example"`, `"status.code"`,
	} {
		t.Run(lit, func(t *testing.T) {
			if problems := lintFlow(t, "    x = "+lit+"\n"); len(problems) != 0 {
				t.Fatalf("problems = %v, want none", problems)
			}
		})
	}
}

func TestURLLintSkipsDocstrings(t *testing.T) {
	problems := checkFlow(t, `"""Checks https://example.com/docs behaviour."""

def verify(ctx):
    """Calls api.example.com."""
    ctx.step("s")
`)
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

func TestLintsAlsoCoverHelpers(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig,
		"helpers/h.star": "\"\"\"Helpers.\"\"\"\n\ndef host():\n    \"\"\"Gives a host.\"\"\"\n    return \"https://example.com\"\n",
		"flows/f.star":   "\"\"\"Uses a helper.\"\"\"\nload(\"@helpers/h.star\", \"host\")\n\ndef verify(ctx):\n    ctx.step(\"s\")\n    host()\n"})
	problems := check(t, root)
	if len(problems) != 1 || at(problems[0]) != "url_literal@.assay/helpers/h.star:5:12" {
		t.Fatalf("problems = %v, want one url_literal in the helper at 5:12", problems)
	}
}

func TestExecuteWithoutExpectRowsIsWarned(t *testing.T) {
	p := wantWarning(t, lintFlow(t, "    db.execute(\"DELETE FROM t\")\n"), "execute_without_expect_rows", 5, 8)
	if !strings.Contains(p.Hint, "expect_rows") {
		t.Errorf("hint = %q, want it to name expect_rows", p.Hint)
	}
}

func TestExecuteLintIsQuietOnNearMisses(t *testing.T) {
	for name, body := range map[string]string{
		"with expect_rows": "    db.execute(\"DELETE FROM t\", expect_rows = 1)\n",
		"positional":       "    db.execute(\"DELETE FROM t\", [], 1)\n",
		"spread kwargs":    "    db.execute(\"DELETE FROM t\", **{\"expect_rows\": 1})\n",
		"query":            "    db.query(\"SELECT 1\")\n",
		"another execute":  "    x = {\"execute\": 1}\n",
		"shell run":        "    shell.run([\"true\"])\n",
	} {
		t.Run(name, func(t *testing.T) {
			if problems := lintFlow(t, body); len(problems) != 0 {
				t.Fatalf("problems = %v, want none", problems)
			}
		})
	}
}

func TestExecuteInAHelperIsLinted(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig,
		"helpers/h.star": "\"\"\"Helpers.\"\"\"\n\ndef wipe(db):\n    \"\"\"Wipes.\"\"\"\n    db.execute(\"DELETE FROM t\")\n",
		"flows/f.star":   "\"\"\"Uses a helper.\"\"\"\nload(\"@helpers/h.star\", \"wipe\")\n\ndef verify(ctx, db):\n    ctx.step(\"s\")\n    wipe(db)\n"})
	problems := check(t, root)
	if len(problems) != 1 || at(problems[0]) != "execute_without_expect_rows@.assay/helpers/h.star:5:8" {
		t.Fatalf("problems = %v, want one execute_without_expect_rows in the helper at 5:8", problems)
	}
}

func TestSecretLikeLiteralsAreWarned(t *testing.T) {
	for name, lit := range map[string]string{
		"bearer":       `"Bearer abcdef123456"`,
		"github":       `"ghp_abcdefghijklmnopqrstuvwxyz0123456789"`,
		"aws":          `"AKIAABCDEFGHIJKLMNOP"`,
		"slack":        `"xoxb-123456789012-abcdefghij"`,
		"jwt":          `"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.abcdefghijk"`,
		"high entropy": `"q9Zx4kLm2Vb7Rt0Wp3Ns8Yd1HgJc6Fa5"`,
	} {
		t.Run(name, func(t *testing.T) {
			p := wantWarning(t, lintFlow(t, "    x = "+lit+"\n"), "secret_literal", 5, 9)
			if !strings.Contains(p.Hint, "ctx.secret") {
				t.Errorf("hint = %q, want it to point at ctx.secret", p.Hint)
			}
			if strings.Contains(p.Message+p.Hint, "abcdef") || strings.Contains(p.Message+p.Hint, "q9Zx") {
				t.Errorf("problem %+v quotes the literal", p)
			}
		})
	}
}

func TestSecretLintIsQuietOnNearMisses(t *testing.T) {
	for name, lit := range map[string]string{
		"bearer placeholder": `"Bearer %s"`,
		"bearer braces":      `"Bearer {}"`,
		"bearer alone":       `"Bearer"`,
		"long word":          `"internationalizationconfiguration"`,
		"uuid":               `"123e4567-e89b-12d3-a456-426614174000"`,
		"snake case":         `"refund_requested_by_customer_id"`,
		"sentence":           `"the order was refunded and a mail was sent"`,
		"repeated":           `"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`,
		"short":              `"q9Zx4kLm"`,
	} {
		t.Run(name, func(t *testing.T) {
			if problems := lintFlow(t, "    x = "+lit+"\n"); len(problems) != 0 {
				t.Fatalf("problems = %v, want none", problems)
			}
		})
	}
}

func TestFailThatLooksLikeAnExpectationIsWarned(t *testing.T) {
	for name, src := range map[string]string{
		"not equal": "    x = 1\n    if x != 2:\n        fail(\"x is not 2\")\n",
		"equal":     "    x = 1\n    if x == 2:\n        fail(\"x is 2\")\n",
		"less":      "    x = 1\n    if x < 2:\n        fail(\"too small\")\n",
		"in":        "    x = 1\n    if x not in [2]:\n        fail(\"x is not 2\")\n",
		"else":      "    x = 1\n    if x == 2:\n        pass\n    else:\n        fail(\"x is not 2\")\n",
		"nested":    "    x = 1\n    if x != 2:\n        for i in range(2):\n            fail(\"x is not 2\")\n",
	} {
		t.Run(name, func(t *testing.T) {
			var line int
			for i, l := range strings.Split("\"\"\"Lints.\"\"\"\n\ndef verify(ctx, shell, api, db):\n    ctx.step(\"s\")\n"+src, "\n") {
				if strings.Contains(l, "fail(") {
					line = i + 1
				}
			}
			col := strings.Index(strings.Split(src, "\n")[line-5], "fail(") + 1
			p := wantWarning(t, lintFlow(t, src), "fail_as_expectation", line, col)
			if !strings.Contains(p.Hint, "expect(") {
				t.Errorf("hint = %q, want it to suggest expect", p.Hint)
			}
		})
	}
}

func TestFailLintIsQuietOnNearMisses(t *testing.T) {
	for name, src := range map[string]string{
		"plain":           "    fail(\"cannot go on\")\n",
		"bare condition":  "    x = True\n    if x:\n        fail(\"bad\")\n",
		"call condition":  "    if len([]) == 0 or True:\n        pass\n    x = [1]\n    if x:\n        fail(\"bad\")\n",
		"in a nested def": "    x = 1\n    if x != 2:\n        def g():\n            fail(\"inner\")\n",
		"no fail":         "    x = 1\n    if x != 2:\n        x = 2\n",
	} {
		t.Run(name, func(t *testing.T) {
			problems := lintFlow(t, src)
			for _, p := range problems {
				if p.Code == "fail_as_expectation" {
					t.Fatalf("problems = %v, want no fail_as_expectation", problems)
				}
			}
		})
	}
}

func TestLintsAreWarningsSoCheckStillPasses(t *testing.T) {
	problems := lintFlow(t, "    x = \"https://example.com\"\n    db.execute(\"DELETE FROM t\")\n")
	if len(problems) != 2 || problems.Blocking() {
		t.Fatalf("problems = %v, want two warnings that do not block", problems)
	}
}
