package main_test

import (
	"strings"
	"testing"
)

func TestRunPrintsNoRegisteredValueOrSecret(t *testing.T) {
	root := writeProject(t, map[string]string{
		".assay/config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
secrets:
  admin_token: "${env:ASSAY_PRINT_SECRET}"
environments:
  local:
    shell: {}
`,
		".assay/flows/registered.star": `"""Fails quoting a registered value."""

def verify(ctx, shell):
    ctx.step("x")
    tok = ctx.redact("dyn-token-4711")
    expect(tok, "tok").to_equal("other")
`,
		".assay/flows/secret.star": `"""Fails quoting a secret."""

def verify(ctx, shell):
    ctx.step("x")
    expect(ctx.secret("admin_token"), "tok").to_equal("other")
`,
		".assay/flows/call.star": `"""A failed call's reason quotes a secret."""

def verify(ctx, shell):
    ctx.step("x")
    shell.run([ctx.secret("admin_token")])
`,
		".assay/flows/stderr.star": `"""A checked command echoes a secret to stderr and fails."""

def verify(ctx, shell):
    ctx.step("x")
    shell.run(["sh", "-c", "echo \"$0\" >&2; exit 3", ctx.secret("admin_token")])
`,
		".assay/flows/leaky.star": `"""Its cleanup fails quoting a registered value."""

def verify(ctx, shell):
    ctx.step("x")
    ctx.defer(fail, ctx.redact("dyn-cleanup-8812"))
`,
	})
	env := []string{"ASSAY_PRINT_SECRET=named-secret-5678"}
	for _, args := range [][]string{{"run"}, {"run", "--json"}} {
		r := assayEnv(t, root, env, args...)
		if r.code != 2 {
			t.Errorf("%v: exit %d, want 2 (an error outranks a fail)\nstdout:\n%s\nstderr:\n%s", args, r.code, r.stdout, r.stderr)
		}
		for _, s := range []string{"dyn-token-4711", "named-secret-5678", "dyn-cleanup-8812"} {
			if strings.Contains(r.stdout, s) {
				t.Errorf("%v: stdout holds %q:\n%s", args, s, r.stdout)
			}
			if strings.Contains(r.stderr, s) {
				t.Errorf("%v: stderr holds %q:\n%s", args, s, r.stderr)
			}
		}
		if out := r.stdout + r.stderr; !strings.Contains(out, "[REDACTED:ctx.redact]") || !strings.Contains(out, "[REDACTED:admin_token]") {
			t.Errorf("%v: output does not show the masks:\n%s", args, out)
		}
	}
}
