package assay_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// leaks gives, for each of secrets found anywhere in the run directory
// (events, artifacts and any report), the files that hold it.
func leaks(t *testing.T, runDir string, secrets ...string) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	err := filepath.WalkDir(runDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			if strings.Contains(string(data), s) {
				rel, _ := filepath.Rel(runDir, path)
				found[s] = append(found[s], rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func noLeaks(t *testing.T, res *assay.RunResult, secrets ...string) {
	t.Helper()
	for s, files := range leaks(t, res.RunDir, secrets...) {
		t.Errorf("%q leaks into %s", s, strings.Join(files, ", "))
	}
}

func TestCtxRedactReturnsItsValueAndKeepsItOutOfEvidence(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/redact.star": `"""Redacts a value obtained at run time."""

def verify(ctx, shell):
    ctx.step("Obtain")
    token = "dyn-" + "token-" + str(4711)
    expect(ctx.redact(token), "redact returns its value").to_equal("dyn-token-4711")
    ctx.log("token is " + token, {"token_copy": token})
    expect(shell.run("printf '%s' " + token).stdout, "echoed").to_equal(token)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "dyn-token-4711")
}

// leakConfig binds shell with one variable per reference source, and
// declares the named secret admin_token.
const leakConfig = `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
secrets:
  admin_token: "${env:ASSAY_LEAK_NAMED}"
environments:
  local:
    shell:
      env:
        FROM_ENV: "${env:ASSAY_LEAK_ENV}"
        FROM_CMD: "${cmd:printf cmd-secret-%s 9921}"
        FROM_FILE: "${file:creds/leak}"
`

func runFinished(t *testing.T, runDir string) *evidence.RunFinishedData {
	t.Helper()
	events := readEvents(t, runDir)
	last := events[len(events)-1]
	if last.Type != evidence.RunFinished {
		t.Fatalf("last event is %s, want run_finished", last.Type)
	}
	return last.Payload.(*evidence.RunFinishedData)
}

func TestReferencesAndNamedSecretsStayOutOfEvidence(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	t.Setenv("ASSAY_LEAK_NAMED", "named-secret-5678")
	root := project(t, map[string]string{
		"config.yaml": leakConfig,
		"flows/leak.star": `"""Echoes every secret."""

def verify(ctx, shell):
    ctx.step("Echo")
    shell.run("printf '%s %s %s' \"$FROM_ENV\" \"$FROM_CMD\" \"$FROM_FILE\"")
    shell.run("printf '%s' " + ctx.secret("admin_token"))
`,
	})
	writeFile(t, root, "creds/leak", "file-secret-4321\n")

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "env-secret-1234", "cmd-secret-9921", "file-secret-4321", "named-secret-5678")
}

func TestRunFinishedCountsRedactionsPerSecret(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	t.Setenv("ASSAY_LEAK_NAMED", "named-secret-5678")
	root := project(t, map[string]string{
		"config.yaml": leakConfig,
		"flows/count.star": `"""Logs secrets a known number of times."""

def verify(ctx, shell):
    ctx.step("Log")
    token = ctx.secret("admin_token")
    ctx.log("once: " + token)
    ctx.log("twice", [token, token])
    ctx.log("runtime: " + ctx.redact("runtime-" + "value-77"))
`,
	})
	writeFile(t, root, "creds/leak", "file-secret-4321\n")

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	got := runFinished(t, res.RunDir).Redactions
	want := map[string]int{"admin_token": 3, "ctx.redact": 1}
	for label, n := range want {
		if got[label] != n {
			t.Errorf("redactions[%q] = %d, want %d (all: %v)", label, got[label], n, got)
		}
	}
	// The binding's references are registered but the flow never echoes them.
	if n, ok := got["${env:ASSAY_LEAK_ENV}"]; !ok || n != 0 {
		t.Errorf("redactions[${env:ASSAY_LEAK_ENV}] = %d, %v; want 0, listed (all: %v)", n, ok, got)
	}
}

func TestAShortSecretIsWarnedAboutAndNotRedacted(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	t.Setenv("ASSAY_LEAK_NAMED", "pin42")
	root := project(t, map[string]string{
		"config.yaml": leakConfig,
		"flows/short.star": `"""Logs a short secret."""

def verify(ctx, shell):
    ctx.step("Log")
    ctx.log("pin is " + ctx.secret("admin_token"))
`,
	})
	writeFile(t, root, "creds/leak", "file-secret-4321\n")

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	var warned bool
	for _, p := range res.Problems {
		if p.Code == "secret_too_short" {
			warned = true
			if p.Severity != assay.SeverityWarning {
				t.Errorf("secret_too_short is %s, want warning", p.Severity)
			}
		}
	}
	if !warned {
		t.Errorf("no secret_too_short problem; problems: %v", res.Problems)
	}
	if found := leaks(t, res.RunDir, "pin is pin42"); len(found) == 0 {
		t.Error(`"pin is pin42" is not in the evidence; a short secret must be left as it is`)
	}
}

// headerEchoServer answers every request with the request's headers as
// JSON, so that a header value comes back in the response body.
func headerEchoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"seen": r.Header})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestASensitiveHeaderIsRedactedByKeyWithoutBeingRegistered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ", headers: { X-Custom-Auth: binding-key-55443 }") +
			"redact: { headers: [X-Custom-Auth] }\n",
		"flows/key.star": `"""Sends sensitive headers."""

def verify(ctx, api):
    ctx.step("Send")
    api.get("/", headers={"X-Api-Key": "unregistered-key-998877"})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "unregistered-key-998877", "binding-key-55443")
}

func TestASensitiveKeyKeepsTheReferenceItHoldsInTheRecordedConfig(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, `, headers: { Authorization: "${env:ASSAY_LEAK_ENV}" }`),
		"flows/key.star": `"""Sends the header."""

def verify(ctx, api):
    ctx.step("Send")
    api.get("/")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "env-secret-1234")
	cfg := runStarted(t, res.RunDir).Config
	got := cfg["environments"].(map[string]any)["local"].(map[string]any)["api"].(map[string]any)["headers"].(map[string]any)["Authorization"]
	if got != "${env:ASSAY_LEAK_ENV}" {
		t.Errorf("recorded Authorization = %v, want the reference", got)
	}
}

func TestWithHeadersRegistersSensitiveHeaderValues(t *testing.T) {
	srv := headerEchoServer(t)
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  shell: { type: terminal }
environments:
  local:
    api: { base_url: "` + srv.URL + `" }
    shell: {}
`,
		"flows/wh.star": `"""Uses a token through with_headers, then echoes it elsewhere."""

def verify(ctx, api, shell):
    ctx.step("Call")
    authed = api.with_headers({"Authorization": "Bearer wh-token-31337", "X-Trace": "visible-trace-id"})
    authed.get("/")
    shell.run("printf %s wh-token-31337")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "wh-token-31337")
	if found := leaks(t, res.RunDir, "visible-trace-id"); len(found) == 0 {
		t.Error("a header that is not sensitive was redacted")
	}
	if got := runFinished(t, res.RunDir).Redactions; got["api.with_headers"] == 0 {
		t.Errorf("redactions = %v, want some under api.with_headers", got)
	}
}

// reflectServer answers every request with its raw query, raw body and
// headers, as text, so that every form a value was sent in comes back.
func reflectServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "query=%s\nbody=%s\nauth=%s\n", r.URL.RawQuery, body, r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// encodings gives v and the forms the leak test expects never to see:
// base64 (standard and URL-safe), URL-encoded, JSON-escaped and as the
// password of a Basic-auth credential.
func encodings(v string) []string {
	j, _ := json.Marshal(v)
	return []string{
		v,
		base64.StdEncoding.EncodeToString([]byte(v)),
		base64.URLEncoding.EncodeToString([]byte(v)),
		url.QueryEscape(v),
		string(j[1 : len(j)-1]),
		base64.StdEncoding.EncodeToString([]byte("qa-user:" + v)),
	}
}

func TestNoPlantedSecretLeaksThroughAnySurface(t *testing.T) {
	planted := map[string]string{
		"env":          `env/s3cret+"q1`,
		"cmd":          "cmd/s3cret+9921",
		"file":         `file"s3cret/4321`,
		"ctx.secret":   `named"s3cret/5678`,
		"ctx.redact":   "redact/s3cret+77",
		"with_headers": "wh/t0ken+31337",
	}
	t.Setenv("ASSAY_LEAK_ENV", planted["env"])
	t.Setenv("ASSAY_LEAK_NAMED", planted["ctx.secret"])
	srv := reflectServer(t)
	dsn := postgresDB(t, "")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  api: { type: http }
  db: { type: sql }
secrets:
  admin_token: "${env:ASSAY_LEAK_NAMED}"
environments:
  local:
    shell:
      env:
        FROM_ENV: "${env:ASSAY_LEAK_ENV}"
        FROM_CMD: "${cmd:printf 'cmd/s3cret+%s' 9921}"
        FROM_FILE: "${file:creds/leak}"
    api: { base_url: "` + srv.URL + `" }
    db: { dsn: "` + dsn + `" }
`,
		"flows/leak.star": `"""Echoes every planted secret, and its encodings, through every surface."""

def verify(ctx, shell, api, db):
    ctx.step("Plant")
    named = ctx.secret("admin_token")
    dyn = ctx.redact("redact/" + "s3cret+" + "77")
    authed = api.with_headers({"Authorization": "Bearer " + "wh/t0ken+31337"})
    extra = {"NAMED": named, "DYN": dyn, "WH": "wh/t0ken+" + "31337"}

    ctx.step("Terminal")
    for var in ["FROM_ENV", "FROM_CMD", "FROM_FILE", "NAMED", "DYN", "WH"]:
        v = '"$' + var + '"'
        shell.run("printf '%s' " + v, env = extra)
        shell.run("printf '%s' " + v + " | base64", env = extra)
        shell.run("printf '%s' " + v + " | base64 | tr '+/' '-_'", env = extra)
        shell.run("printf 'qa-user:%s' " + v + " | base64", env = extra)
        shell.run("printf '%s' " + v + " >&2; exit 3", env = extra, check = False)
        shell.run("for i in $(seq 4000); do printf '%s\\n' " + v + "; done", env = extra)
        out = shell.run("printf '%s' " + v, env = extra).stdout
        ctx.log("value", {"value": out, "nested": [out, {"again": out}]})

        ctx.step("HTTP " + var)
        authed.get("/echo", params = {"q": out})
        authed.post("/echo", json = {"v": out})
        authed.post("/echo", form = {"f": out})
        api.with_headers({"Authorization": "Basic " + shell.run("printf 'qa-user:%s' " + v + " | base64 | tr -d '\\n'", env = extra).stdout}).get("/basic")

        ctx.step("SQL " + var)
        db.query("SELECT $1::text AS v, encode(convert_to($1::text, 'UTF8'), 'base64') AS b", [out])
        db.query("SELECT 1/0 AS boom, $1::text AS v", [out], check = False)
        expect(out, "value").to_contain(out)
`,
	})
	writeFile(t, root, "creds/leak", planted["file"]+"\n")

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	for source, v := range planted {
		for _, form := range encodings(v) {
			for _, file := range leaks(t, res.RunDir, form)[form] {
				t.Errorf("%s secret %q leaks as %q into %s", source, v, form, file)
			}
		}
	}
}

func TestPreflightProblemsAreRedacted(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell:
      env:
        A: "${env:ASSAY_LEAK_ENV}"
        B: "${cmd:printf 'token=%s-%s and %s' stderr-only 8877 \"$ASSAY_LEAK_ENV\" >&2; exit 1}"
`,
		"flows/echo.star": echoValueFlow("unused"),
	})

	res := runWith(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomePreflightFailed {
		t.Fatalf("outcome %s, want preflight_failed", res.Outcome)
	}
	noLeaks(t, res, "env-secret-1234", "stderr-only-8877")
	for _, p := range res.Problems {
		for _, s := range []string{"env-secret-1234", "stderr-only-8877"} {
			if strings.Contains(p.String(), s) {
				t.Errorf("problem %s holds %q", p, s)
			}
		}
	}
}

func TestASensitiveHeaderLineInTextIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/line.star": `"""Prints header lines as curl -v and server logs do."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run("printf 'Authorization: Bearer hdr-%s\\n> Cookie: sid=hdr-%s\\r\\n  x-api-key:hdr-%s\\n2026-01-01T00:00:00Z INFO Proxy-Authorization: Basic hdr-%s\\ntoken: refreshed\\n' line-tok-1 line-tok-2 line-tok-3 line-tok-4")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "hdr-line-tok-1", "hdr-line-tok-2", "hdr-line-tok-3", "hdr-line-tok-4")
	_, finished := calls(t, res.RunDir)
	// A line under a sensitive key that is no header name is kept.
	if out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"]); !strings.Contains(out, "token: refreshed") {
		t.Errorf("stdout %q lost the token line", out)
	}
}

func TestANumberOrBoolUnderASensitiveKeyIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused") + "redact: { keys: [pin, mfa_enabled] }\n",
		"flows/scalar.star": `"""Logs and prints numbers and bools under sensitive keys."""

def verify(ctx, shell):
    ctx.step("Log")
    ctx.log("n", {"password": 98765000 + 432, "mfa_enabled": True, "nested": {"pin": 1.5 + 123455}})
    shell.run("printf '{\"pin\": 9%s0%s7, \"token\" :-%s.5e3, \"mfa_enabled\":%s%s}' 4455 4455 6677 tr ue")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	// The bool shows in a logged map and, JSON-escaped, in stdout.
	noLeaks(t, res, "98765432", "123456.5", "9445504457", "6677.5e3", `mfa_enabled":true`, `mfa_enabled\":true`)
}

func TestADictUnderASensitiveKeyIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/dict.star": `"""Logs a dict under a sensitive key."""

def verify(ctx, shell):
    ctx.step("Log")
    ctx.log("n", {"password": {"value": "nested-" + "dict-111", "deeper": {"v": ["nested-" + "dict-222", 77123000 + 456]}}})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "nested-dict-111", "nested-dict-222", "77123456")
}

func TestAnArrayOrObjectUnderASensitiveKeyInJSONTextIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/json.star": `"""Prints JSON with arrays and objects under sensitive keys."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run("printf '{\"token\": [\"%s-%s\", 4455%s], \"secret\" : {\"v\": \"%s-%s\", \"w\": [{\"x\": \"}]%s-%s\"}]}, \"after\": \"kept-%s\"}' arr tok-333 6677 obj tok-444 obj tok-555 sibling")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "arr-tok-333", "44556677", "obj-tok-444", "obj-tok-555")
	_, finished := calls(t, res.RunDir)
	if out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"]); !strings.Contains(out, `"after": "kept-sibling"`) {
		t.Errorf("stdout %q lost the value under a key that is not sensitive", out)
	}
}

func TestASensitiveKeyInJSONEscapedInAStringIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		// payload holds JSON escaped once, and deep JSON escaped twice.
		"flows/escaped.star": `"""Prints JSON escaped inside JSON strings."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run(r"""printf '%s' '{"payload": "{\"token\": [\"esc-' 'arr-1\", 4433' '221], \"password\": \"esc-' 'str-2\", \"secret\": {\"v\": \"esc-' 'obj-3\"}, \"api_key\"\n:\t\"esc-' 'nl-5\", \"after\": \"kept-sibling\"}", "deep": "{\"inner\": \"{\\\"token\\\": \\\"esc-' 'deep-4\\\", \\\"after\\\": \\\"kept-deep\\\"}\"}"}'""")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "esc-arr-1", "4433221", "esc-str-2", "esc-obj-3", "esc-deep-4", "esc-nl-5")
	_, finished := calls(t, res.RunDir)
	out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"])
	for _, kept := range []string{`\"after\": \"kept-sibling\"`, `\\\"after\\\": \\\"kept-deep\\\"`, `\"password\": \"[REDACTED]\"`, `\\\"token\\\": \\\"[REDACTED]\\\"`} {
		if !strings.Contains(out, kept) {
			t.Errorf("stdout %q does not hold %s", out, kept)
		}
	}
}

func TestASensitiveFormKeyRightAfterAQuoteIsRedactedByKey(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/quoted.star": `"""Prints form data at the start of quoted strings."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run(r"""printf '{"body": "password=qf-%s&a=b"}\nlog: "token=qf-%s"\nlog: '"'"'token=qf-%s'"'"'\n{"esc": "{\\"body\\": \\"password=qf-%s&a=kept-form\\"}"}\n' one two three four""")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "qf-one", "qf-two", "qf-three", "qf-four")
	_, finished := calls(t, res.RunDir)
	out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"])
	for _, kept := range []string{"&a=b", "&a=kept-form"} {
		if !strings.Contains(out, kept) {
			t.Errorf("stdout %q lost %s", out, kept)
		}
	}
}

func TestASensitiveFormValueWithABackslashIsRedactedInFull(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/backslash.star": `"""Prints a form value that holds a backslash."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run(r"""printf 'a=b&password=bs-%s\\cd-tail&x=y\n' one""")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "bs-one", "cd-tail")
	_, finished := calls(t, res.RunDir)
	out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"])
	for _, kept := range []string{"a=b&", "&x=y"} {
		if !strings.Contains(out, kept) {
			t.Errorf("stdout %q lost %s", out, kept)
		}
	}
}
