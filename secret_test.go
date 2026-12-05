package assay_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// secretShellConfig declares a Terminal surface, shell, whose binding sets
// the process variable VALUE to value, a config string that may hold
// ${…} references.
func secretShellConfig(value string) string {
	return `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: { env: { VALUE: "` + value + `" } }
`
}

// echoValueFlow expects the process variable VALUE to be want.
func echoValueFlow(want string) string {
	return `"""Sees VALUE."""

def verify(ctx, shell):
    ctx.step("Echo")
    expect(shell.run("printf %s \"$VALUE\"").stdout, "VALUE").to_equal("` + want + `")
`
}

func passes(t *testing.T, res *assay.RunResult) {
	t.Helper()
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictPass {
			t.Errorf("%s: %s (%s), want pass; problems: %v", f.ID, f.Verdict, f.Reason, res.Problems)
		}
	}
}

func TestEnvReferenceResolvesIntoABindingField(t *testing.T) {
	t.Setenv("ASSAY_TEST_TOKEN", "tok-from-env")
	root := project(t, map[string]string{
		"config.yaml":     secretShellConfig("Bearer ${env:ASSAY_TEST_TOKEN}"),
		"flows/echo.star": echoValueFlow("Bearer tok-from-env"),
	})

	passes(t, runWith(t, root, assay.RunOptions{}))
}

func TestCmdAndFileReferencesResolveIntoABindingField(t *testing.T) {
	for name, tc := range map[string]struct{ ref, want string }{
		"cmd":         {`${cmd:printf 'tok-from-cmd\\n'}`, "tok-from-cmd"},
		"file":        {`${file:creds/token}`, "tok-from-file"},
		"escaped":     {`$${env:NOT_RESOLVED}`, "${env:NOT_RESOLVED}"},
		"braces":      {`${cmd:printf '{%s}' x}`, "{x}"},
		"plain":       {`no reference`, "no reference"},
		"two sources": {`${file:creds/token}/${cmd:echo b}`, "tok-from-file/b"},
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml":     secretShellConfig(tc.ref),
				"flows/echo.star": echoValueFlow(tc.want),
			})
			writeFile(t, root, "creds/token", "tok-from-file\n")

			passes(t, runWith(t, root, assay.RunOptions{}))
		})
	}
}

// writeFile writes content to the file rel under root.
func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// countingCmd is a ${cmd:} reference that appends a line to the file
// name, in the repo root, each time it runs, and prints value.
func countingCmd(name, value string) string {
	return "${cmd:echo ran >> " + name + "; echo " + value + "}"
}

func lines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

func TestACmdReferenceRunsOncePerRunAndOnlyWhenASelectedFlowNeedsIt(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  other: { type: terminal }
environments:
  local:
    shell: { env: { VALUE: "` + countingCmd("used.log", "v") + `", AGAIN: "` + countingCmd("used.log", "v") + `" } }
    other: { env: { VALUE: "` + countingCmd("unused.log", "w") + `" } }
`,
		"flows/a.star":     echoValueFlow("v"),
		"flows/b.star":     echoValueFlow("v"),
		"flows/other.star": "\"\"\"Uses other.\"\"\"\ndef verify(ctx, other):\n    pass\n",
	})

	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{Flows: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}

	passes(t, res)
	if n := lines(t, filepath.Join(root, "used.log")); n != 1 {
		t.Errorf("the command used twice ran %d times, want once", n)
	}
	if n := lines(t, filepath.Join(root, "unused.log")); n != 0 {
		t.Errorf("the command only an unselected flow needs ran %d times, want never", n)
	}
}

func TestAReferenceThatDoesNotResolveFailsPreflight(t *testing.T) {
	assay.SetCmdTimeout(t, 200*time.Millisecond)
	for name, tc := range map[string]struct{ ref, message string }{
		"cmd fails":            {`${cmd:echo nope >&2; exit 3}`, "exit status 3; stderr: nope"},
		"cmd prints none":      {`${cmd:true}`, "printed nothing"},
		"cmd prints a newline": {`${cmd:echo}`, "printed nothing"},
		"cmd times out":        {`${cmd:sleep 5}`, "timed out after 200ms"},
		"env unset":            {`${env:ASSAY_TEST_UNSET}`, "ASSAY_TEST_UNSET is not set"},
		"env empty":            {`${env:ASSAY_TEST_EMPTY}`, "ASSAY_TEST_EMPTY is empty"},
		"file missing":         {`${file:creds/missing}`, "no such file"},
		"file empty":           {`${file:creds/empty}`, "the file is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ASSAY_TEST_EMPTY", "")
			root := project(t, map[string]string{
				"config.yaml":     secretShellConfig(tc.ref),
				"flows/echo.star": echoValueFlow("x"),
			})
			writeFile(t, root, "creds/empty", "\n")

			start := time.Now()
			problems := preflightFailure(t, root, assay.RunOptions{})

			if len(problems) != 1 || problems[0].Code != "secret_unresolved" || !strings.Contains(problems[0].Message, tc.message) {
				t.Errorf("problems = %v, want one secret_unresolved saying %q", problems, tc.message)
			}
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("pre-flight took %s; a timed-out command must not hold it up", elapsed)
			}
		})
	}
}

// namedSecretsConfig declares secrets api_token, set everywhere, and
// staging_only, set only in staging, and a Terminal surface bound in
// local and staging.
const namedSecretsConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
secrets:
  api_token: "${env:ASSAY_TEST_TOKEN}"
  staging_only: { description: "Only staging has one." }
environments:
  local:
    shell: {}
  staging:
    shell: {}
    secrets:
      api_token: { value: "${file:creds/staging}" }
      staging_only: "${cmd:echo from-staging}"
`

// secretFlow expects ctx.secret(name) to be want.
func secretFlow(name, want string) string {
	return `"""Reads a secret."""

def verify(ctx):
    ctx.step("Read")
    expect(ctx.secret("` + name + `"), "secret").to_equal("` + want + `")
`
}

func TestCtxSecretGivesTheSecretOfTheSelectedEnvironment(t *testing.T) {
	t.Setenv("ASSAY_TEST_TOKEN", "local-token")
	for env, want := range map[string]string{"local": "local-token", "staging": "staging-token"} {
		t.Run(env, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml":      namedSecretsConfig,
				"flows/token.star": secretFlow("api_token", want),
			})
			writeFile(t, root, "creds/staging", "staging-token\n")

			passes(t, runWith(t, root, assay.RunOptions{Env: env}))
		})
	}
}

func TestAFlowWhoseSecretIsUnsetInTheEnvironmentIsSkipped(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":     namedSecretsConfig,
		"flows/only.star": secretFlow("staging_only", "from-staging"),
	})

	res := runWith(t, root, assay.RunOptions{Env: "local"})

	if got := flowVerdict(t, res); got.Verdict != assay.VerdictSkipped || got.Reason != `secret "staging_only" is not set in environment "local"` {
		t.Errorf("verdict %s (%s), want skipped naming the secret and environment", got.Verdict, got.Reason)
	}
	passes(t, runWith(t, root, assay.RunOptions{Env: "staging"}))
}

func TestCtxSecretOfAnUndeclaredSecretIsAStaticProblem(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":     namedSecretsConfig,
		"flows/typo.star": secretFlow("api_tokn", "x"),
	})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}

	problems, err := p.Check(context.Background(), assay.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}

	wantProblem(t, problems, "unknown_secret", ".assay/flows/typo.star", 5, 23)
}

func TestSecretResolvedRecordsWhereEachReferenceCameFromButNoValue(t *testing.T) {
	t.Setenv("ASSAY_TEST_TOKEN", "local-token-value")
	root := project(t, map[string]string{
		"config.yaml":      namedSecretsConfig,
		"flows/token.star": secretFlow("api_token", "local-token-value"),
		"flows/both.star":  secretFlow("api_token", "local-token-value"),
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	var resolved []evidence.SecretResolvedData
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type == evidence.SecretResolved {
			resolved = append(resolved, *e.Payload.(*evidence.SecretResolvedData))
		}
	}
	want := []evidence.SecretResolvedData{{Source: "env", Arg: "ASSAY_TEST_TOKEN", Resolved: true}}
	if !slices.Equal(resolved, want) {
		t.Errorf("secret_resolved = %+v, want %+v", resolved, want)
	}
	data, err := os.ReadFile(filepath.Join(res.RunDir, evidence.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, `"secret_resolved"`) && strings.Contains(line, "local-token-value") {
			t.Errorf("a secret_resolved event holds the value: %s", line)
		}
	}
}

func TestAMalformedReferenceIsAConfigProblem(t *testing.T) {
	for name, tc := range map[string]struct{ config, message string }{
		"unknown source in a binding": {secretShellConfig("${vault:x}"), `environments.local.shell.env.VALUE: ${vault:x}: unknown source "vault"`},
		"unclosed in a binding":       {secretShellConfig("${env:X"), "environments.local.shell.env.VALUE: \"${env:X\" does not close"},
		"no source in a declaration": {`version: 1
surfaces:
  shell: { type: terminal, env: { VALUE: "${X}" } }
`, "surfaces.shell.env.VALUE: ${X} names no source"},
		"empty argument in a secret": {"version: 1\nsecrets: { t: \"${env:}\" }\n", "secrets.t: ${env:}: the env source needs an argument"},
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{"config.yaml": tc.config})

			problems := check(t, root)

			p := wantProblem(t, problems, "secret_reference", ".assay/config.yaml", 0, 0)
			if !strings.Contains(p.Message, tc.message) {
				t.Errorf("message %q, want it to say %q", p.Message, tc.message)
			}
		})
	}
}

func TestAnEnvironmentCanSetOnlyDeclaredSecrets(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": `version: 1
secrets: { known: "${env:X}" }
environments:
  local:
    secrets: { unknown: "${env:Y}" }
`})

	wantProblem(t, check(t, root), "secret_undeclared", ".assay/config.yaml", 0, 0)
}

func TestCheckEnvWarnsAboutASecretTheEnvironmentDoesNotSet(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":     namedSecretsConfig,
		"flows/only.star": secretFlow("staging_only", "x"),
	})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}

	for env, want := range map[string]int{"local": 1, "staging": 0} {
		problems, err := p.Check(context.Background(), assay.CheckOptions{Env: env})
		if err != nil {
			t.Fatal(err)
		}
		var got int
		for _, pr := range problems {
			if pr.Code == "unset_secret" && pr.Severity == assay.SeverityWarning {
				got++
			}
		}
		if got != want || problems.Blocking() {
			t.Errorf("--env %s: problems %v, want %d unset_secret warnings and nothing blocking", env, problems, want)
		}
	}
}

func TestAReplayResolvesSecretsAgain(t *testing.T) {
	t.Setenv("ASSAY_TEST_TOKEN", "first")
	root := project(t, map[string]string{
		"config.yaml":      namedSecretsConfig,
		"flows/token.star": secretFlow("api_token", "second"),
	})
	first := runWith(t, root, assay.RunOptions{})
	if err := os.RemoveAll(first.RunDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASSAY_TEST_TOKEN", "second")

	passes(t, runWith(t, root, assay.RunOptions{RunID: first.RunID}))
}

func TestASurfaceCannotBeNamedSecrets(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": "version: 1\nsurfaces:\n  secrets: { type: terminal }\n"})

	wantProblem(t, check(t, root), "secrets_surface", ".assay/config.yaml", 0, 0)
}

func TestAFlowBoundToBeSkippedResolvesNoReference(t *testing.T) {
	failing := func(log string) string { return "${cmd:echo ran >> " + log + "; exit 1}" }
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  api: { type: terminal }
secrets:
  staging_only: { description: "Only staging has one." }
  everywhere: "` + failing("secret.log") + `"
environments:
  local:
    shell: { env: { VALUE: "` + failing("binding.log") + `" } }
  staging:
    shell: {}
    api: {}
    secrets:
      staging_only: "x"
`,
		"flows/unset.star":   "\"\"\"Reads a secret local does not set.\"\"\"\ndef verify(ctx, shell):\n    ctx.secret(\"staging_only\")\n",
		"flows/unbound.star": "\"\"\"Uses a surface local does not bind.\"\"\"\ndef verify(ctx, api):\n    ctx.secret(\"everywhere\")\n",
	})

	res := runWith(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomeCompleted {
		t.Fatalf("outcome = %q, want completed; problems: %v", res.Outcome, res.Problems)
	}
	want := map[string]string{
		"unset":   `secret "staging_only" is not set in environment "local"`,
		"unbound": `surface "api" is not bound in environment "local"`,
	}
	if len(res.Flows) != len(want) {
		t.Fatalf("got %d verdicts, want %d", len(res.Flows), len(want))
	}
	for _, f := range res.Flows {
		if f.Verdict != assay.VerdictSkipped || f.Reason != want[f.ID] {
			t.Errorf("%s: %s (%s), want skipped: %s", f.ID, f.Verdict, f.Reason, want[f.ID])
		}
	}
	for _, log := range []string{"binding.log", "secret.log"} {
		if n := lines(t, filepath.Join(root, log)); n != 0 {
			t.Errorf("a command only a skipped flow needs ran %d times (%s), want never", n, log)
		}
	}
}
