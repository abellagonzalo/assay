package assay_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// seen is one request an echo server received.
type seen struct {
	Method      string
	Path        string
	Query       string
	Headers     http.Header
	ContentType string
	Body        string
}

// echoServer answers every request with 200 and a JSON echo of it, and
// keeps what it received.
func echoServer(t *testing.T) (*httptest.Server, *[]seen) {
	t.Helper()
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, seen{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Headers: r.Header.Clone(), ContentType: r.Header.Get("Content-Type"), Body: string(body),
		})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Echo", "yes")
		_ = json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "path": r.URL.Path})
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// httpConfig declares one HTTP surface, api, bound to baseURL in the local
// environment, with extra binding fields.
func httpConfig(baseURL, extra string) string {
	return `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http, headers: { Accept: application/json } }
environments:
  local:
    api: { base_url: "` + baseURL + `"` + extra + ` }
`
}

func flowVerdict(t *testing.T, res *assay.RunResult) assay.FlowVerdict {
	t.Helper()
	if len(res.Flows) != 1 {
		t.Fatalf("got %d flows, want 1", len(res.Flows))
	}
	return res.Flows[0]
}

func TestHttpGetPassesAndRecordsTheExchange(t *testing.T) {
	srv, got := echoServer(t)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL+"/v1", ""),
		"flows/get.star": `"""The API answers a GET."""

def verify(ctx, api):
    ctx.step("Get")
    res = api.get("/orders/7", params = {"expand": "lines"}, headers = {"X-Trace": "t1"})
    expect(res.status, "status").to_equal(200)
    expect(res.json(), "body").to_equal({"method": "GET", "path": "/v1/orders/7"})
    expect(res.headers["x-echo"], "header").to_equal("yes")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if len(*got) != 1 {
		t.Fatalf("server got %d requests, want 1", len(*got))
	}
	r := (*got)[0]
	if r.Method != "GET" || r.Path != "/v1/orders/7" || r.Query != "expand=lines" {
		t.Errorf("server got %s %s?%s", r.Method, r.Path, r.Query)
	}
	if r.Headers.Get("X-Trace") != "t1" || r.Headers.Get("Accept") != "application/json" {
		t.Errorf("server got headers %v, want X-Trace and the binding's Accept", r.Headers)
	}

	started, finished := calls(t, res.RunDir)
	if len(started) != 1 || started[0].Surface != "api" || started[0].Primitive != "get" {
		t.Fatalf("call_started = %+v, want one api.get", started)
	}
	req, _ := finished[0].Detail["request"].(map[string]any)
	if req["method"] != "GET" || req["url"] != srv.URL+"/v1/orders/7?expand=lines" {
		t.Errorf("recorded request = %#v", req)
	}
	if h, _ := req["headers"].(map[string]any); h["X-Trace"] != "t1" || h["Accept"] != "application/json" {
		t.Errorf("recorded request headers = %#v", req["headers"])
	}
	result, _ := finished[0].Result.(map[string]any)
	if result["status"] != float64(200) || !strings.Contains(result["text"].(string), `"path":"/v1/orders/7"`) {
		t.Errorf("recorded result = %#v", finished[0].Result)
	}
}

func TestEachVerbAndBodySourceSendsTheRightRequest(t *testing.T) {
	cases := []struct {
		name, call                       string
		method, query, contentType, body string
	}{
		{"post json", `api.post("/x", json = {"a": [1, True, None]})`, "POST", "", "application/json", `{"a":[1,true,null]}`},
		{"put body", `api.put("/x", body = "raw text")`, "PUT", "", "", "raw text"},
		{"patch form", `api.patch("/x", form = {"b": "2", "a": ["1", 3]})`, "PATCH", "", "application/x-www-form-urlencoded", "a=1&a=3&b=2"},
		{"delete params", `api.delete("/x", params = {"force": True, "id": [1, 2]})`, "DELETE", "force=true&id=1&id=2", "", ""},
		{"request", `api.request("options", "/x", params = {"q": "a b"})`, "OPTIONS", "q=a+b", "", ""},
		{"explicit content type wins", `api.post("/x", body = b"<a/>", headers = {"content-type": "text/xml"})`, "POST", "", "text/xml", "<a/>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := echoServer(t)
			root := project(t, map[string]string{
				"config.yaml":     httpConfig(srv.URL, ""),
				"flows/call.star": "\"\"\"Sends one request.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"Call\")\n    " + tc.call + "\n",
			})

			res := runWith(t, root, assay.RunOptions{})

			if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
				t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
			}
			r := (*got)[0]
			if r.Method != tc.method || r.Path != "/x" || r.Query != tc.query || r.ContentType != tc.contentType || r.Body != tc.body {
				t.Errorf("server got %s %s?%s [%s] %q; want %s /x?%s [%s] %q",
					r.Method, r.Path, r.Query, r.ContentType, r.Body, tc.method, tc.query, tc.contentType, tc.body)
			}
			_, finished := calls(t, res.RunDir)
			req, _ := finished[0].Detail["request"].(map[string]any)
			if req["method"] != tc.method {
				t.Errorf("recorded method = %v, want %s", req["method"], tc.method)
			}
			if tc.body != "" && req["body"] == nil {
				t.Errorf("recorded request has no body: %#v", req)
			}
		})
	}
}

func TestFilesSendsMultipartWithFormFieldsAndRecordsEachPart(t *testing.T) {
	var fields map[string][]string
	var file struct{ name, contentType, content string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fields = r.MultipartForm.Value
		fh := r.MultipartForm.File["invoice"][0]
		f, _ := fh.Open()
		data, _ := io.ReadAll(f)
		file.name, file.contentType, file.content = fh.Filename, fh.Header.Get("Content-Type"), string(data)
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/upload.star": `"""Uploads an invoice."""

def verify(ctx, api):
    ctx.step("Upload")
    api.post("/upload", form = {"kind": "invoice"}, files = {"invoice": {"content": "%PDF-1.4", "filename": "inv.pdf"}})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if fields["kind"][0] != "invoice" || file.name != "inv.pdf" || file.contentType != "application/pdf" || file.content != "%PDF-1.4" {
		t.Errorf("server got fields %v and file %+v", fields, file)
	}
	_, finished := calls(t, res.RunDir)
	req, _ := finished[0].Detail["request"].(map[string]any)
	body, _ := req["body"].(map[string]any)
	parts, _ := body["files"].([]any)
	if len(parts) != 1 {
		t.Fatalf("recorded body = %#v, want one file part", req["body"])
	}
	part := parts[0].(map[string]any)
	// sha256("%PDF-1.4")
	const sum = "e16fa5d9b51928755db85b917f0297babaf22c7a47e97d9212adab56e61ba04e"
	if part["field"] != "invoice" || part["filename"] != "inv.pdf" || part["content_type"] != "application/pdf" ||
		part["size"] != float64(8) || part["content"] != "%PDF-1.4" || part["sha256"] != sum {
		t.Errorf("recorded part = %#v", part)
	}
}

func TestInvalidRequestsAreAuthorErrorsAndSendNothing(t *testing.T) {
	cases := []struct{ name, call, reason string }{
		{"two body sources", `api.post("/x", json = {"a": 1}, body = "b")`, "one body source"},
		{"form with json", `api.post("/x", json = {}, form = {"a": "1"})`, "one body source"},
		{"absolute URL", `api.get("http://elsewhere.example.com/x")`, "absolute URL"},
		{"scheme-relative URL", `api.get("//elsewhere.example.com/x")`, "absolute URL"},
		{"bad method", `api.request("GE T", "/x")`, "not an HTTP method"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := echoServer(t)
			root := project(t, map[string]string{
				"config.yaml":     httpConfig(srv.URL, ""),
				"flows/call.star": "\"\"\"Sends a bad request.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"Call\")\n    " + tc.call + "\n",
			})

			v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, tc.reason) {
				t.Errorf("verdict %q kind %q (%s), want error/author mentioning %q", v.Verdict, v.Kind, v.Reason, tc.reason)
			}
			if len(*got) != 0 {
				t.Errorf("server got %d requests, want none", len(*got))
			}
		})
	}
}

// statusServer answers /missing with 404 and an HTML body, and /page with
// 200 and the same HTML.
func statusServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Add("X-Multi", "a")
		w.Header().Add("X-Multi", "b")
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
		}
		_, _ = io.WriteString(w, "<html>no such order</html>")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestStatusOver400FailsUnderCheckAndIsReturnedWithoutIt(t *testing.T) {
	srv := statusServer(t)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/checked.star": `"""A 404 fails the flow."""

def verify(ctx, api):
    ctx.step("Missing")
    api.get("/missing")
`,
		"flows/unchecked.star": `"""A 404 can be judged with check=False."""

def verify(ctx, api):
    ctx.step("Missing")
    res = api.get("/missing", check = False)
    expect(res.status, "status").to_equal(404)
    expect(res.text, "text").to_equal("<html>no such order</html>")
    expect(res.headers["content-type"], "content type").to_equal("text/html")
    expect(res.headers["x-multi"], "repeated header").to_equal("a, b")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	checked, unchecked := res.Flows[0], res.Flows[1]
	if checked.Verdict != assay.VerdictFail || !strings.Contains(checked.Reason, "404") {
		t.Errorf("checked: verdict %q (%s), want fail naming 404", checked.Verdict, checked.Reason)
	}
	if unchecked.Verdict != assay.VerdictPass {
		t.Errorf("unchecked: verdict %q (%s), want pass", unchecked.Verdict, unchecked.Reason)
	}
}

func TestJsonOnHtmlFailsCitingTheBody(t *testing.T) {
	srv := statusServer(t)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/html.star": `"""Expects JSON but gets HTML."""

def verify(ctx, api):
    ctx.step("Parse")
    api.get("/page").json()
`,
	})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "<html>no such order</html>") {
		t.Errorf("verdict %q (%s), want fail citing the body", v.Verdict, v.Reason)
	}
}

func TestBodyOverTheCapIsAnErrorWithAHintAndNotTruncated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 10<<20+1))
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/big.star": `"""Downloads too much."""

def verify(ctx, api):
    ctx.step("Download")
    api.get("/big")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "hint") {
		t.Fatalf("verdict %q kind %q (%s), want error/environment with a hint", v.Verdict, v.Kind, v.Reason)
	}
	_, finished := calls(t, res.RunDir)
	if finished[0].Result != nil {
		t.Errorf("call_finished holds a (truncated) result")
	}
}

func TestWithHeadersDerivesASurfaceAndLeavesTheOriginalUnchanged(t *testing.T) {
	srv, got := echoServer(t)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/auth.star": `"""Calls with and without a token."""

def verify(ctx, api):
    ctx.step("Calls")
    authed = api.with_headers({"Authorization": "Bearer t0k"})
    authed.get("/me")
    api.get("/public")
    authed.with_headers({"X-Extra": "1"}).get("/both")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	auth := func(i int) string { return (*got)[i].Headers.Get("Authorization") }
	if len(*got) != 3 || auth(0) != "Bearer t0k" || auth(1) != "" || auth(2) != "Bearer t0k" || (*got)[2].Headers.Get("X-Extra") != "1" {
		t.Fatalf("server got %+v; want the token on the derived surfaces only", *got)
	}
	if (*got)[0].Headers.Get("Accept") != "application/json" {
		t.Errorf("derived surface dropped the binding's headers: %v", (*got)[0].Headers)
	}
	started, _ := calls(t, res.RunDir)
	for _, cs := range started {
		if cs.Surface != "api" {
			t.Errorf("call recorded under surface %q, want api", cs.Surface)
		}
	}
}

const pingFlow = `"""Calls the API."""

def verify(ctx, api):
    ctx.step("Call")
    api.get("/x", check = False)
`

func TestRefusedConnectionIsAnEnvironmentError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	root := project(t, map[string]string{"config.yaml": httpConfig(url, ""), "flows/call.star": pingFlow})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "refused") {
		t.Errorf("verdict %q kind %q (%s), want error/environment naming the refused connection", v.Verdict, v.Kind, v.Reason)
	}
}

// quietTLSServer is a TLS test server that does not log the handshake
// errors that reachability probes and rejected certificates cause.
func quietTLSServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestUntrustedCertificateIsAnEnvironmentError(t *testing.T) {
	srv := quietTLSServer(t, http.NotFoundHandler())
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/call.star": pingFlow})

	res := runWith(t, root, assay.RunOptions{})

	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "certificate") {
		t.Errorf("verdict %q kind %q (%s), want error/environment naming the certificate", v.Verdict, v.Kind, v.Reason)
	}
	if started, _ := calls(t, res.RunDir); len(started) != 1 {
		t.Errorf("got %d calls, want the failed call recorded", len(started))
	}
}

func TestTLSTrustsTheCAFileOrSkipsVerificationWhenInsecure(t *testing.T) {
	srv := quietTLSServer(t, http.NotFoundHandler())
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	t.Run("ca_file", func(t *testing.T) {
		root := project(t, map[string]string{
			"config.yaml":     httpConfig(srv.URL, ", tls: { ca_file: .assay/ca.pem }"),
			"ca.pem":          string(certPEM),
			"flows/call.star": pingFlow,
		})
		res := runWith(t, root, assay.RunOptions{})
		if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
			t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
		}
		if _, finished := calls(t, res.RunDir); finished[0].Detail["tls_insecure"] != nil {
			t.Errorf("verified call recorded as insecure: %#v", finished[0].Detail)
		}
	})
	t.Run("insecure", func(t *testing.T) {
		root := project(t, map[string]string{
			"config.yaml":     httpConfig(srv.URL, ", tls: { insecure: true }"),
			"flows/call.star": pingFlow,
		})
		res := runWith(t, root, assay.RunOptions{})
		if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
			t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
		}
		if _, finished := calls(t, res.RunDir); finished[0].Detail["tls_insecure"] != true {
			t.Errorf("insecure call not recorded as insecure: %#v", finished[0].Detail)
		}
	})
}

func TestUnknownTLSKeyIsAConfigError(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":     httpConfig("http://localhost:1", ", tls: { verify: false }"),
		"flows/call.star": pingFlow,
	})
	_, err := assay.Open(root)
	if err == nil || !strings.Contains(err.Error(), "verify") || !strings.Contains(err.Error(), "ca_file, insecure") {
		t.Fatalf("Open error = %v, want unknown key verify with the known keys", err)
	}
}

func TestRedirectsAreFollowedUnlessTheBindingSaysNot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "new")
	}))
	t.Cleanup(srv.Close)
	cases := []struct{ name, extra, want string }{
		{"followed by default", "", `expect(api.get("/old").text, "text").to_equal("new")`},
		{"not followed", ", follow_redirects: false", `expect(api.get("/old").status, "status").to_equal(302)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml":     httpConfig(srv.URL, tc.extra),
				"flows/call.star": "\"\"\"Follows a redirect or not.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"Call\")\n    " + tc.want + "\n",
			})
			if v := flowVerdict(t, runWith(t, root, assay.RunOptions{})); v.Verdict != assay.VerdictPass {
				t.Errorf("verdict %q (%s), want pass", v.Verdict, v.Reason)
			}
		})
	}
}

// redirectServer answers every request with a 302 to location(r), and
// counts the requests it got.
func redirectServer(t *testing.T, location func(*http.Request) string) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, location(r), http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// redirectFlows are a flow that follows /start under check, and one that
// judges the unfollowed 302 under check=False.
func redirectFlows(location string) map[string]string {
	return map[string]string{
		"flows/checked.star": `"""Follows a redirect."""

def verify(ctx, api):
    ctx.step("Call")
    api.get("/start")
`,
		"flows/unchecked.star": `"""Gets the refused redirect back."""

def verify(ctx, api):
    ctx.step("Call")
    res = api.get("/start", check = False)
    expect(res.status, "status").to_equal(302)
    expect(res.headers["location"], "location").to_equal("` + location + `")
`,
	}
}

func TestCrossOriginRedirectsAreRefused(t *testing.T) {
	other, otherGot := echoServer(t)
	cases := []struct {
		name   string
		target func(r *http.Request) string
	}{
		{"other host", func(*http.Request) string { return strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + "/landed" }},
		{"same hostname, other port", func(*http.Request) string { return other.URL + "/landed" }},
		{"same host and port, other scheme", func(r *http.Request) string { return "https://" + r.Host + "/landed" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			*otherGot = nil
			srv, hits := redirectServer(t, tc.target)
			wantLocation := tc.target(&http.Request{Host: strings.TrimPrefix(srv.URL, "http://")})
			files := redirectFlows(wantLocation)
			files["config.yaml"] = httpConfig(srv.URL, `, headers: { X-Api-Key: secret-key, Authorization: "Bearer tok" }`)
			root := project(t, files)

			res := runWith(t, root, assay.RunOptions{})

			checked, unchecked := res.Flows[0], res.Flows[1]
			if checked.Verdict != assay.VerdictFail || !strings.Contains(checked.Reason, wantLocation) || !strings.Contains(checked.Reason, "cross-origin") {
				t.Errorf("checked: verdict %q (%s), want fail citing the cross-origin Location %s", checked.Verdict, checked.Reason, wantLocation)
			}
			if *hits != 2 {
				t.Errorf("the redirecting server got %d requests, want 2 (1 per flow)", *hits)
			}
			_, finished := calls(t, res.RunDir)
			if len(finished) != 2 {
				t.Fatalf("got %d finished calls, want 1 per flow", len(finished))
			}
			for i, f := range finished {
				result, _ := f.Result.(map[string]any)
				if f.Detail["redirect_refused"] != wantLocation || result["status"] != float64(302) {
					t.Errorf("call %d recorded redirect_refused %v and result %v, want %s and the 302", i, f.Detail["redirect_refused"], f.Result, wantLocation)
				}
			}
			if unchecked.Verdict != assay.VerdictPass {
				t.Errorf("unchecked: verdict %q (%s), want pass", unchecked.Verdict, unchecked.Reason)
			}
			if len(*otherGot) != 0 {
				t.Errorf("the other origin got %d requests, want none: %+v", len(*otherGot), *otherGot)
			}
		})
	}
}

func TestSameOriginRedirectsAreFollowedWithTheBindingsHeaders(t *testing.T) {
	for _, tc := range []struct{ name, location string }{
		{"relative", "/landed"},
		{"absolute", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var landed http.Header
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					loc := tc.location
					if loc == "" {
						loc = srv.URL + "/landed"
					}
					http.Redirect(w, r, loc, http.StatusFound)
					return
				}
				landed = r.Header.Clone()
			}))
			t.Cleanup(srv.Close)
			root := project(t, map[string]string{
				"config.yaml":     httpConfig(srv.URL, `, headers: { X-Api-Key: secret-key }`),
				"flows/call.star": "\"\"\"Follows a redirect.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"Call\")\n    expect(api.get(\"/start\").status, \"status\").to_equal(200)\n",
			})

			if v := flowVerdict(t, runWith(t, root, assay.RunOptions{})); v.Verdict != assay.VerdictPass {
				t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
			}
			if landed.Get("X-Api-Key") != "secret-key" {
				t.Errorf("the redirect target got X-Api-Key %q, want the binding's", landed.Get("X-Api-Key"))
			}
		})
	}
}

func TestARedirectChainIsRefusedAtTheHopThatLeavesTheOrigin(t *testing.T) {
	other, otherGot := echoServer(t)
	srv, hits := redirectServer(t, func(r *http.Request) string {
		if r.URL.Path == "/start" {
			return "/second"
		}
		return other.URL + "/landed"
	})
	files := redirectFlows(other.URL + "/landed")
	files["config.yaml"] = httpConfig(srv.URL, "")
	root := project(t, files)

	res := runWith(t, root, assay.RunOptions{})

	if v := res.Flows[0]; v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, other.URL+"/landed") {
		t.Errorf("checked: verdict %q (%s), want fail citing %s/landed", v.Verdict, v.Reason, other.URL)
	}
	if v := res.Flows[1]; v.Verdict != assay.VerdictPass {
		t.Errorf("unchecked: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if *hits != 4 || len(*otherGot) != 0 {
		t.Errorf("origin got %d requests and the other %d, want 2 per flow and none", *hits, len(*otherGot))
	}
}

func TestHeaderNamesOverrideWhateverTheirCase(t *testing.T) {
	srv, got := echoServer(t)
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/case.star": `"""Overrides the binding's Accept in another case."""

def verify(ctx, api):
    ctx.step("Calls")
    plain = api.with_headers({"accept": "text/plain"})
    plain.get("/derived")
    plain.get("/call", headers = {"ACCEPT": "text/csv"})
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	for i, want := range []string{"text/plain", "text/csv"} {
		if accept := (*got)[i].Headers.Values("Accept"); len(accept) != 1 || accept[0] != want {
			t.Errorf("request %d sent Accept %v, want only %q", i, accept, want)
		}
	}
	_, finished := calls(t, res.RunDir)
	req, _ := finished[2].Detail["request"].(map[string]any)
	if h, _ := req["headers"].(map[string]any); len(h) != 1 || h["Accept"] != "text/csv" {
		t.Errorf("recorded headers = %#v, want only Accept: text/csv", req["headers"])
	}
}

func TestRedirectLoopStopsAfterTenAsAnEnvironmentError(t *testing.T) {
	hops := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/call.star": pingFlow})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "10 redirects") {
		t.Errorf("verdict %q kind %q (%s), want error/environment naming the redirect limit", v.Verdict, v.Kind, v.Reason)
	}
	if hops != 11 {
		t.Errorf("server got %d requests, want the first plus 10 redirects", hops)
	}
}

func TestUnresolvableHostIsAnEnvironmentError(t *testing.T) {
	// .invalid never resolves (RFC 6761).
	root := project(t, map[string]string{"config.yaml": httpConfig("http://assay-test.invalid", ""), "flows/call.star": pingFlow})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "assay-test.invalid") {
		t.Errorf("verdict %q kind %q (%s), want error/environment naming the host", v.Verdict, v.Kind, v.Reason)
	}
}

func TestSlowResponseIsACallTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	root := project(t, map[string]string{
		"config.yaml": httpConfig(srv.URL, ""),
		"flows/slow.star": `"""The API hangs."""

def verify(ctx, api):
    ctx.step("Hangs")
    api.get("/slow", timeout = "200ms")
`,
	})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "timeout (scope: call)") {
		t.Errorf("verdict %q kind %q (%s), want error/environment naming a call-scope timeout", v.Verdict, v.Kind, v.Reason)
	}
}
