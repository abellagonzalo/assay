package assay_test

import (
	"context"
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
	"github.com/abellagonzalo/assay/surface"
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

func TestRedactKeysKeepAValueOutOfTheCallThatObtainedIt(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/obtain.star": `"""Obtains a session token and uses it."""

def verify(ctx, shell):
    ctx.step("Login")
    tok = shell.run("printf '{\"session\":\"%s-%s\"}' sess obtained99", redact = ["session"]).json()["session"]
    expect(tok, "the flow gets the real token").to_equal("sess-obtained99")
    ctx.step("Use")
    ctx.log("token is " + tok)
    shell.run("printf '%s' " + tok)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "sess-obtained99")
	if got := runFinished(t, res.RunDir).Redactions; got["shell.run"] == 0 {
		t.Errorf("redactions = %v, want some under shell.run", got)
	}
}

func TestRedactKeysKeepATokenOutOfAnHTTPLoginAnSQLQueryAndEveryLaterUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			fmt.Fprint(w, `{"jwt": "jwt-obtained-4242", "user": "qa"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"seen": r.Header.Get("X-Session")})
	}))
	t.Cleanup(srv.Close)
	dsn := postgresDB(t, "")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  api: { type: http }
  db: { type: sql }
environments:
  local:
    shell: {}
    api: { base_url: "` + srv.URL + `" }
    db: { dsn: "` + dsn + `" }
`,
		"flows/obtain.star": `"""Obtains tokens from HTTP and SQL and uses them."""

def verify(ctx, shell, api, db):
    ctx.step("Login")
    jwt = api.post("/login", json = {"user": "qa"}, redact = ["JWT"]).json()["jwt"]
    expect(jwt, "the flow gets the real jwt").to_equal("jwt-obtained-4242")
    row = db.query("SELECT 'sql-' || 'obtained-5151' AS api_secret, 'visible-col' AS other", redact = ["api_secret"]).rows[0]
    expect(row["api_secret"], "the flow gets the real value").to_equal("sql-obtained-5151")
    ctx.step("Use")
    api.get("/whoami", headers = {"X-Session": jwt})
    shell.run(["printf", "%s %s", jwt, row["api_secret"]])
    ctx.log("used", {"jwt": jwt, "secret": row["api_secret"]})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "jwt-obtained-4242", "sql-obtained-5151")
	if found := leaks(t, res.RunDir, "visible-col"); len(found) == 0 {
		t.Error("a column not named in redact= was redacted")
	}
	got := runFinished(t, res.RunDir).Redactions
	for _, label := range []string{"api.post", "db.query"} {
		if got[label] == 0 {
			t.Errorf("redactions = %v, want some under %s", got, label)
		}
	}
}

func TestRedactKeysMatchEscapedJSONAndFormTextAndMaskArraysAndObjectsInFull(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/match.star": `"""Obtains values in escaped JSON, form text, arrays and objects."""

def verify(ctx, shell):
    ctx.step("Obtain")
    shell.run(r"""printf '%s' '{"body": "{\"Sid\": \"esc-' 'sid-1\", \"keep\": \"kept-1\"}"}
a=b&sid=form-' 'sid-2&c=kept-2
{"sid": ["arr-' 'sid-3", {"x": "obj-' 'sid-4"}, 55667' '78, "abc"]}'""", redact = ["SID"])
    ctx.step("Use")
    ctx.log("seen", ["esc-" + "sid-1", "form-" + "sid-2", "arr-" + "sid-3", "obj-" + "sid-4", "abc"])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "esc-sid-1", "form-sid-2", "arr-sid-3", "obj-sid-4", "5566778")
	_, finished := calls(t, res.RunDir)
	out := fmt.Sprint(finished[0].Result.(map[string]any)["stdout"])
	for _, kept := range []string{`\"keep\": \"kept-1\"`, "&c=kept-2"} {
		if !strings.Contains(out, kept) {
			t.Errorf("stdout %q lost %s", out, kept)
		}
	}
	// "abc" is under the key, so masked, but too short to register.
	if strings.Contains(out, `"abc"`) {
		t.Errorf("stdout %q holds \"abc\", which is under the key", out)
	}
	if found := leaks(t, res.RunDir, `"abc"`); len(found) == 0 {
		t.Error("a value under the minimum length was registered; the later log of it is redacted")
	}
}

func TestRedactKeysApplyFromTheirCallToTheEndOfItsFlow(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/scope.star": `"""Gives a key to one call, between two others."""

def verify(ctx, shell):
    ctx.step("Before")
    shell.run("printf '{\"session\": \"before-%s\"}' one")
    ctx.step("Obtain")
    shell.run("printf '{\"session\": \"sc%s\"}' 2", redact = ["session"])
    ctx.step("After")
    shell.run("printf '{\"session\": \"af%s\"}' 3")
    ctx.log("logged", {"session": "lg" + "4"})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	// Too short to register, so only masking by key keeps them out.
	noLeaks(t, res, "sc2", "af3", "lg4")
	if found := leaks(t, res.RunDir, "before-one"); len(found) == 0 {
		t.Error("before-one was redacted, but its call came before the key was given")
	}
}

func TestRedactKeysMaskTheResultOfAFailedCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"jwt": "jwt-failed-8181"}`)
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  api: { type: http }
environments:
  local:
    shell: {}
    api: { base_url: "` + srv.URL + `" }
`,
		"flows/fail.star": `"""Obtains tokens from calls that fail."""

def verify(ctx, shell, api):
    ctx.step("Unchecked")
    res = shell.run("printf '{\"session\": \"fail-%s\"}' sess-7171; exit 3", check = False, redact = ["session"])
    expect(res.json()["session"], "the flow gets the real value").to_equal("fail-sess-7171")
    api.post("/login", check = False, redact = ["jwt"])
    ctx.step("Checked")
    api.post("/login", redact = ["jwt"])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%s), want fail from the checked call", v.Verdict, v.Reason)
	}
	noLeaks(t, res, "fail-sess-7171", "jwt-failed-8181")
}

func TestRedactWantsAListOfKeyNames(t *testing.T) {
	for name, arg := range map[string]string{"bare string": `str("session")`, "non-string key": `[str("session"), len("ab")]`} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": secretShellConfig("unused"),
				"flows/shape.star": `"""Gives redact= the wrong shape."""

def verify(ctx, shell):
    ctx.step("Call")
    shell.run("true", redact = ` + arg + `)
`,
			})

			res := runWith(t, root, assay.RunOptions{})

			v := flowVerdict(t, res)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, `redact=["session"]`) {
				t.Errorf("verdict = %q kind %q (%s), want an author error showing redact=[\"session\"]", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestCallStartedRecordsTheRedactKeys(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused"),
		"flows/args.star": `"""Gives a call redact keys."""

def verify(ctx, shell):
    ctx.step("Call")
    shell.run("true", redact = ["session", "jwt"])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	started, _ := calls(t, res.RunDir)
	if got := fmt.Sprint(started[0].Args["redact"]); got != "[session jwt]" {
		t.Errorf("call_started args redact = %s, want [session jwt]", got)
	}
}

func TestACustomSurfaceTypeTakesRedactKeysAndSeesThemAsSensitive(t *testing.T) {
	registerSurfaceType(t, &surface.Type{
		Name:   "vault",
		Config: struct{}{},
		Open:   func(context.Context, surface.Binding) (surface.Instance, error) { return nopInstance{}, nil },
		Primitives: []surface.Primitive{{
			Name: "lease",
			Func: func(c *surface.Call) (any, error) {
				return map[string]any{"lease": map[string]any{"sid": "custom-sid-2626"}, "sensitive": c.Sensitive("SID")}, nil
			},
		}},
	})
	root := project(t, map[string]string{
		"config.yaml": "version: 1\nsurfaces:\n  vault: { type: vault }\nenvironments:\n  local:\n    vault: {}\n",
		"flows/lease.star": `"""Leases from a custom surface type."""

def verify(ctx, vault):
    ctx.step("Lease")
    expect(vault.lease()["sensitive"], "sid is not sensitive without redact=").to_equal(False)
    r = vault.lease(redact = ["sid"])
    expect(r["sensitive"], "sid is sensitive with redact=").to_equal(True)
    expect(r["lease"]["sid"], "the flow gets the real value").to_equal("custom-sid-2626")
`,
	})

	res := runWith(t, root, assay.RunOptions{Env: "local"})

	passes(t, res)
	_, finished := calls(t, res.RunDir)
	if got := fmt.Sprint(finished[1].Result); strings.Contains(got, "custom-sid-2626") {
		t.Errorf("the call given redact= records %s", got)
	}
}

func TestRedactKeysKeepAValueTheCallSendsOutOfItsEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		// Echoes what it was sent under keys that are not sensitive.
		_ = json.NewEncoder(w).Encode(map[string]any{"seen": r.Header.Get("X-Session"), "got": body["session"]})
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
environments:
  local:
    api: { base_url: "` + srv.URL + `" }
`,
		"flows/send.star": `"""Sends values under the call's own redact keys."""

def verify(ctx, api):
    ctx.step("Send")
    api.post("/", headers = {"X-Session": "hdr-sent-" + "3131"}, json = {"session": "json-sent-" + "4141", "user": "visible-user"}, redact = ["x-session", "SESSION"])
    ctx.step("Use")
    ctx.log("sent", ["hdr-sent-" + "3131", "json-sent-" + "4141"])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	noLeaks(t, res, "hdr-sent-3131", "json-sent-4141")
	if found := leaks(t, res.RunDir, "visible-user"); len(found) == 0 {
		t.Error("a value not under a redact= key was redacted")
	}
	started, _ := calls(t, res.RunDir)
	if got := fmt.Sprint(started[0].Args["redact"]); got != "[x-session SESSION]" {
		t.Errorf("call_started args redact = %s, want [x-session SESSION]", got)
	}
	if got := runFinished(t, res.RunDir).Redactions; got["api.post"] == 0 {
		t.Errorf("redactions = %v, want some under api.post", got)
	}
}

func TestRedactKeysRegisterAValueTheCallSends(t *testing.T) {
	registerSurfaceType(t, &surface.Type{
		Name:   "vault",
		Config: struct{}{},
		Open:   func(context.Context, surface.Binding) (surface.Instance, error) { return nopInstance{}, nil },
		Primitives: []surface.Primitive{{
			Name:   "store",
			Params: []surface.Param{{Name: "data", Kind: surface.Map}},
			Func: func(c *surface.Call) (any, error) {
				// Echoes what it was sent under a key that is not sensitive.
				return map[string]any{"stored": c.Arg("data").(map[string]any)["sid"]}, nil
			},
		}},
	})
	root := project(t, map[string]string{
		"config.yaml": "version: 1\nsurfaces:\n  vault: { type: vault }\nenvironments:\n  local:\n    vault: {}\n",
		"flows/store.star": `"""Sends a value under the call's own redact key."""

def verify(ctx, vault):
    ctx.step("Store")
    vault.store({"sid": "custom-sent-" + "5252", "pin": "x9z"}, redact = ["sid", "pin"])
    ctx.step("Use")
    ctx.log("sent", ["custom-sent-" + "5252", "x9z"])
`,
	})

	res := runWith(t, root, assay.RunOptions{Env: "local"})

	passes(t, res)
	noLeaks(t, res, "custom-sent-5252")
	started, _ := calls(t, res.RunDir)
	if got := fmt.Sprint(started[0].Args["data"]); strings.Contains(got, "x9z") {
		t.Errorf("call_started args data = %s, holds x9z, which is under a redact= key", got)
	}
	// "x9z" is masked under its key, but too short to register.
	if found := leaks(t, res.RunDir, "x9z"); len(found) == 0 {
		t.Error("a value under the minimum length was registered; the later log of it is redacted")
	}
	if got := runFinished(t, res.RunDir).Redactions; got["vault.store"] == 0 {
		t.Errorf("redactions = %v, want some under vault.store", got)
	}
}

func TestRedactKeysMaskAShortValueInTheReasonOfAFailedCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"pin": "x9z", "user": "visible-user"}`)
	}))
	t.Cleanup(srv.Close)
	config := `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
environments:
  local:
    api: { base_url: "` + srv.URL + `" }
`
	for name, call := range map[string]string{
		"checked call": `api.get("/", redact = ["pin"])`,
		"poll attempt": `poll(lambda: api.get("/", redact = ["pin"]), until = lambda r: True, timeout = "50ms", interval = "10ms")`,
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": config,
				"flows/fail.star": `"""Fails a call whose result holds a short value under its redact keys."""

def verify(ctx, api):
    ctx.step("Call")
    ` + call + `
`,
			})

			res := runWith(t, root, assay.RunOptions{})

			v := flowVerdict(t, res)
			if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "visible-user") {
				t.Fatalf("verdict = %q (%s), want a failure quoting the answer", v.Verdict, v.Reason)
			}
			noLeaks(t, res, "x9z")
		})
	}
}

func TestRedactKeysMaskAShortValueInEvidenceDerivedFromTheCallsResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			w.Write(body)
		case "/broken":
			// Not JSON, so .json() fails quoting it.
			fmt.Fprint(w, `{"pin": "x9z", "user": "visible-user"`)
		default:
			fmt.Fprint(w, `{"pin": "x9z", "user": "visible-user"}`)
		}
	}))
	t.Cleanup(srv.Close)
	config := httpConfig(srv.URL, "")
	for name, tc := range map[string]struct {
		body    string
		verdict assay.Verdict
	}{
		"poll attempt":  {`poll(lambda: api.get("/", redact = ["pin"]), until = lambda r: False, timeout = "50ms", interval = "10ms", check = False)`, assay.VerdictPass},
		"expectation":   {`expect(api.get("/", redact = ["pin"]).json(), "body").to_equal({})`, assay.VerdictFail},
		"log":           {`ctx.log("got", api.get("/", redact = ["pin"]).json())`, assay.VerdictPass},
		"copy logged":   {`ctx.log("got", dict(api.get("/", redact = ["pin"]).json()))`, assay.VerdictPass},
		"sent back":     {`api.post("/echo", json = api.get("/", redact = ["pin"]).json())`, assay.VerdictPass},
		"cleanup":       {`ctx.defer(ctx.log, "undo", api.get("/", redact = ["pin"]).json())`, assay.VerdictPass},
		"result method": {`api.get("/broken", redact = ["pin"]).json()`, assay.VerdictFail},
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": config,
				"flows/derive.star": `"""Writes evidence derived from a result with a short value under its redact keys."""

def verify(ctx, api):
    ctx.step("Call")
    ` + tc.body + `
`,
			})

			res := runWith(t, root, assay.RunOptions{})

			if v := flowVerdict(t, res); v.Verdict != tc.verdict {
				t.Fatalf("verdict = %q (%s), want %q", v.Verdict, v.Reason, tc.verdict)
			}
			if raw, _ := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl")); !strings.Contains(string(raw), "visible-user") {
				t.Fatalf("events do not hold the result's other values")
			}
			noLeaks(t, res, "x9z")
		})
	}
}

func TestRedactKeysMaskAValueUnderASensitiveKeyInAnExpectationsDifferingPaths(t *testing.T) {
	for name, call := range map[string]string{
		"to_equal":           `expect({"pin": "x9z", "n": 1}, "body").to_equal({"n": 2})`,
		"to_equal missing":   `expect({"n": 1}, "body").to_equal({"pin": "x9z"})`,
		"to_equal nested":    `expect({"a": [{"pin": "x9z"}]}, "body").to_equal({"a": [{"pin": "y8w"}]})`,
		"to_equal quoted":    `expect({"x-pin": "x9z"}, "body").to_equal({"x-pin": "y8w"})`,
		"to_equal tuple key": `expect({(1, 2): {"pin": "x9z"}}, "body").to_equal({(1, 2): {"pin": "y8w"}})`,
		"to_contain":         `expect({"items": [{"pin": "x9z"}]}, "body").to_contain({"items": [{"pin": "y8w"}]})`,
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": secretShellConfig("unused") + "redact: { keys: [pin, x-pin] }\n",
				"flows/diff.star": `"""Fails an expectation that differs under a sensitive key."""

def verify(ctx, shell):
    ctx.step("Compare")
    ` + call + `
`,
			})

			res := runWith(t, root, assay.RunOptions{})

			if v := flowVerdict(t, res); v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "[REDACTED]") {
				t.Fatalf("verdict = %q (%s), want a failure masking the differing value", v.Verdict, v.Reason)
			}
			noLeaks(t, res, "x9z", "y8w")
		})
	}
}

func TestADifferingPathInJSONEscapedTextIsMaskedToTheEndOfItsLine(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": secretShellConfig("unused") + "redact: { keys: [pin] }\n",
		"flows/escaped.star": `"""Logs JSON whose string holds a differing path under a sensitive key."""

def verify(ctx, shell):
    ctx.step("Log")
    ctx.log("escaped", "{\"m\": \"$.a: 1\\n$.pin: x9z\", \"k\": 2}")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	noLeaks(t, res, "x9z")
	for _, e := range readEvents(t, res.RunDir) {
		d, ok := e.Payload.(*evidence.LogData)
		if !ok || d.Message != "escaped" {
			continue
		}
		text, _ := d.Data.(string)
		var v map[string]any
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Fatalf("logged text %q does not parse as JSON: %v", text, err)
		}
		if v["k"] != 2.0 || v["m"] != "$.a: 1\n$.pin: [REDACTED]" {
			t.Errorf("logged text = %q, want the path's value masked and the rest kept", text)
		}
		return
	}
	t.Fatal("no log event with the message escaped")
}

func TestRedactKeysOfACallStayInItsFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"pin": "x9z"}`)
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		// Flows run in the order of their ids, so a_keys runs first.
		"flows/a_keys.star": `"""Makes a call with redact= keys."""

def verify(ctx, api):
    ctx.step("Call")
    api.get("/", redact = ["pin"])
`,
		"flows/b_plain.star": `"""Logs a value under the same key, which is not sensitive here."""

def verify(ctx, api):
    ctx.step("Log")
    ctx.log("plain", {"pin": "kept-in-b"})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	passes(t, res)
	if raw, _ := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl")); !strings.Contains(string(raw), "kept-in-b") {
		t.Errorf("a call's redact= keys masked evidence of a later flow")
	}
	noLeaks(t, res, "x9z")
}

// flowFinished gives the payload of flow id's flow_finished event.
func flowFinished(t *testing.T, runDir, id string) *evidence.FlowFinishedData {
	t.Helper()
	for _, e := range readEvents(t, runDir) {
		if e.Type == evidence.FlowFinished && e.Flow == id {
			return e.Payload.(*evidence.FlowFinishedData)
		}
	}
	t.Fatalf("no flow_finished for %s", id)
	return nil
}

// verdictOf gives the verdict of flow id in res.
func verdictOf(t *testing.T, res *assay.RunResult, id string) assay.FlowVerdict {
	t.Helper()
	for _, f := range res.Flows {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("no flow %q in %+v", id, res.Flows)
	return assay.FlowVerdict{}
}

func TestAFlowsReasonIsRedactedInTheRunResultAsInItsEvidence(t *testing.T) {
	t.Setenv("ASSAY_LEAK_ENV", "env-secret-1234")
	t.Setenv("ASSAY_LEAK_NAMED", "named-secret-5678")
	root := project(t, map[string]string{
		"config.yaml": leakConfig,
		"flows/registered.star": `"""Fails quoting a registered value."""

def verify(ctx, shell):
    ctx.step("x")
    tok = ctx.redact("dyn-token-4711")
    expect(tok, "tok").to_equal("other")
`,
		"flows/secret.star": `"""Fails quoting a named secret."""

def verify(ctx, shell):
    ctx.step("x")
    expect(ctx.secret("admin_token"), "tok").to_equal("other")
`,
		"flows/call.star": `"""A failed call's reason quotes a secret."""

def verify(ctx, shell):
    ctx.step("x")
    shell.run([ctx.secret("admin_token")])
`,
	})
	// leakConfig needs every reference it binds to resolve.
	writeFile(t, root, "creds/leak", "file-secret-4321\n")

	res := runWith(t, root, assay.RunOptions{})

	for _, f := range res.Flows {
		if f.Verdict == assay.VerdictPass {
			t.Errorf("%s passed, want it to fail", f.ID)
		}
		for _, s := range []string{"dyn-token-4711", "named-secret-5678", "env-secret-1234"} {
			if strings.Contains(f.Reason, s) {
				t.Errorf("%s's reason holds %q: %s", f.ID, s, f.Reason)
			}
		}
		if got := flowFinished(t, res.RunDir, f.ID).Reason; got != f.Reason {
			t.Errorf("%s's reason is %q, but flow_finished holds %q", f.ID, f.Reason, got)
		}
	}
	for id, label := range map[string]string{"registered": "ctx.redact", "secret": "admin_token", "call": "admin_token"} {
		if r := verdictOf(t, res, id).Reason; !strings.Contains(r, "[REDACTED:"+label+"]") {
			t.Errorf("%s's reason does not name %s: %s", id, label, r)
		}
	}
	noLeaks(t, res, "dyn-token-4711", "named-secret-5678", "env-secret-1234")
}

func TestAFindingsMessageIsRedactedInTheRunResult(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: {}
`,
		"flows/leaky.star": `"""Its cleanup fails quoting a registered value."""

def verify(ctx, shell):
    ctx.step("x")
    ctx.defer(fail, ctx.redact("dyn-token-4711"))
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if len(res.Findings) != 1 {
		t.Fatalf("findings = %+v, want one", res.Findings)
	}
	if m := res.Findings[0].Message; strings.Contains(m, "dyn-token-4711") || !strings.Contains(m, "[REDACTED:ctx.redact]") {
		t.Errorf("finding message = %q, want the value masked", m)
	}
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type == evidence.Finding {
			if got := e.Payload.(*evidence.FindingData).Message; got != res.Findings[0].Message {
				t.Errorf("finding message is %q, but its event holds %q", res.Findings[0].Message, got)
			}
		}
	}
	if got := runFinished(t, res.RunDir).Redactions["ctx.redact"]; got < 1 {
		t.Errorf("redactions[ctx.redact] = %d, want it counted", got)
	}
}
