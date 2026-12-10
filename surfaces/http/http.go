// Package http is the built-in HTTP surface type: requests to an API through
// get, post, put, patch, delete and request, relative to the binding's base
// URL. It is implemented only through the public surface package.
package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net"
	nethttp "net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/abellagonzalo/assay/surface"
)

// BodyCap is the largest request or response body a call accepts.
const BodyCap = 10 << 20

// MaxRedirects is how many same-origin redirects a call follows, when the
// binding follows them.
const MaxRedirects = 10

// citeCap is how much of a body an error message cites.
const citeCap = 2000

// Config is an HTTP binding.
type Config struct {
	BaseURL         string            `assay:"base_url,required,endpoint" desc:"the URL every request path is relative to"`
	Headers         map[string]string `assay:"headers" desc:"headers sent with every request"`
	FollowRedirects bool              `assay:"follow_redirects" default:"true" desc:"whether to follow up to 10 redirects to the same origin (scheme, host and port); a redirect to another origin is never followed (default: true)"`
	TLS             TLS               `assay:"tls" desc:"how the server's certificate is verified"`
}

// TLS is how an HTTP binding verifies the server's certificate.
type TLS struct {
	CAFile   string `assay:"ca_file" desc:"a PEM file of CA certificates to trust instead of the system's, relative to the repo root"`
	Insecure bool   `assay:"insecure" desc:"skip certificate verification; recorded on every call so reports show it"`
}

// HTTPResponse is what a request returns. Flows see it as HttpResponse.
var HTTPResponse = &surface.Object{
	Name: "HttpResponse",
	Fields: []surface.Field{
		{Name: "status", Kind: surface.Int, Desc: "the status code"},
		{Name: "headers", Kind: surface.Map, Desc: "the response headers, with lowercased names and repeated headers joined with \", \"", Verbose: true},
		{Name: "text", Kind: surface.String, Desc: "the body as text"},
		{Name: "body", Kind: surface.Bytes, Desc: "the body as bytes", Verbose: true},
	},
	Methods: []surface.Method{
		{Name: "json", Desc: "the body parsed as JSON", Func: parseJSON},
	},
}

// requestParams are the parameters every request primitive takes after its
// path.
var requestParams = []surface.Param{
	{Name: "params", Kind: surface.Map, Desc: "query parameters; a list value repeats the parameter"},
	{Name: "headers", Kind: surface.Map, Desc: "headers added on top of the surface's"},
	{Name: "json", Kind: surface.Any, Desc: "a body sent as JSON"},
	{Name: "body", Kind: surface.String | surface.Bytes, Desc: "a raw body"},
	{Name: "form", Kind: surface.Map, Desc: "a URL-encoded form body, or the form fields sent with files="},
	{Name: "files", Kind: surface.Map, Desc: `a multipart upload: field name → resource("@resources/<path>"), or {"content": str|bytes|resource, "filename"?, "content_type"?}; filename defaults to a resource's basename, else to the field name, and content_type to the type filename's extension implies, else application/octet-stream`},
}

// verb is the primitive for one HTTP method, named after it.
func verb(method string) surface.Primitive {
	return surface.Primitive{
		Name: strings.ToLower(method),
		Params: append([]surface.Param{
			{Name: "path", Kind: surface.String, Required: true, Desc: "the path, relative to the binding's base_url"},
		}, requestParams...),
		Returns: HTTPResponse,
		Func:    func(c *surface.Call) (any, error) { return do(c, method) },
		Summary: summary(method),
		Render:  render,
	}
}

// Type is the HTTP surface type.
var Type = surface.Type{
	Name:    "http",
	Version: "0.1.0",
	Config:  Config{},
	Open:    open,
	Primitives: []surface.Primitive{
		verb(nethttp.MethodGet),
		verb(nethttp.MethodPost),
		verb(nethttp.MethodPut),
		verb(nethttp.MethodPatch),
		verb(nethttp.MethodDelete),
		{
			Name: "request",
			Params: append([]surface.Param{
				{Name: "method", Kind: surface.String, Required: true, Desc: "the HTTP method, e.g. HEAD or OPTIONS"},
				{Name: "path", Kind: surface.String, Required: true, Desc: "the path, relative to the binding's base_url"},
			}, requestParams...),
			Returns: HTTPResponse,
			Func: func(c *surface.Call) (any, error) {
				return do(c, strings.ToUpper(c.Arg("method").(string)))
			},
			Summary: summary(""),
			Render:  render,
		},
		{
			Name: "with_headers",
			Params: []surface.Param{
				{Name: "headers", Kind: surface.Map, Required: true, Desc: "headers every request of the derived surface sends, on top of this surface's"},
			},
			Derives: true,
			Func:    withHeaders,
		},
	},
}

type instance struct {
	base     *url.URL
	headers  map[string]string
	insecure bool
	client   *nethttp.Client
}

// refusedKey keys the context value through which CheckRedirect reports the
// cross-origin Location it refused to follow.
type refusedKey struct{}

// origin gives a URL's scheme, hostname and port, lowercased and with the
// scheme's default port filled in.
func origin(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(hostPort(u))
}

// hostPort gives a URL's host and port, with the scheme's default port
// filled in.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func open(_ context.Context, b surface.Binding) (surface.Instance, error) {
	cfg := b.Config.(Config)
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("base_url %q is not an http or https URL", cfg.BaseURL)
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: cfg.TLS.Insecure} //nolint:gosec // opt-in, recorded on every call
	if cfg.TLS.CAFile != "" {
		path := cfg.TLS.CAFile
		if !filepath.IsAbs(path) {
			path = filepath.Join(b.Root, path)
		}
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("tls.ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("tls.ca_file: %s holds no PEM certificate", cfg.TLS.CAFile)
		}
		tlsCfg.RootCAs = pool
	}
	transport := nethttp.DefaultTransport.(*nethttp.Transport).Clone()
	transport.TLSClientConfig = tlsCfg
	client := &nethttp.Client{
		Transport: transport,
		CheckRedirect: func(next *nethttp.Request, via []*nethttp.Request) error {
			if !cfg.FollowRedirects {
				return nethttp.ErrUseLastResponse
			}
			if origin(next.URL) != origin(via[len(via)-1].URL) {
				// The binding's headers must never reach an origin the
				// environment didn't bind: stop at the 3xx, and leave it to
				// the caller to fail the call.
				if refused, ok := next.Context().Value(refusedKey{}).(*string); ok {
					*refused = next.URL.String()
				}
				return nethttp.ErrUseLastResponse
			}
			if len(via) > MaxRedirects {
				return fmt.Errorf("stopped after %d redirects", MaxRedirects)
			}
			return nil
		},
	}
	return &instance{base: base, headers: mergeHeaders(cfg.Headers, nil), insecure: cfg.TLS.Insecure, client: client}, nil
}

// Ping only opens a TCP connection to the base URL's host: reachability
// never calls an application endpoint.
func (i *instance) Ping(ctx context.Context) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", hostPort(i.base))
	if err != nil {
		return err
	}
	return conn.Close()
}

func (i *instance) Close() error {
	i.client.CloseIdleConnections()
	return nil
}

// withHeaders derives a surface that sends extra headers. The derived
// surface shares the client; this surface is left unchanged.
func withHeaders(c *surface.Call) (any, error) {
	inst := c.Instance().(*instance)
	extra, err := headerValues("with_headers", "headers", c.Arg("headers").(map[string]any))
	if err != nil {
		return nil, err
	}
	for name, value := range extra {
		if c.Sensitive(name) {
			redactAuthHeader(c, value)
		}
	}
	derived := *inst
	derived.headers = mergeHeaders(inst.headers, extra)
	c.Record("headers", derived.headers)
	return &derived, nil
}

// redactAuthHeader registers a sensitive header's value for redaction and,
// when it is an auth scheme and a token, as in "Bearer <token>", the
// token too; for Basic, also the decoded user:pass and its pass.
func redactAuthHeader(c *surface.Call, value string) {
	c.Redact(value)
	scheme, token, ok := strings.Cut(strings.TrimSpace(value), " ")
	if !ok {
		return
	}
	token = strings.TrimSpace(token)
	c.Redact(token)
	if !strings.EqualFold(scheme, "basic") {
		return
	}
	if decoded, err := base64.StdEncoding.DecodeString(token); err == nil {
		c.Redact(string(decoded))
		if _, pass, ok := strings.Cut(string(decoded), ":"); ok {
			c.Redact(pass)
		}
	}
}

// do sends one request and classifies the response.
func do(c *surface.Call, method string) (any, error) {
	inst := c.Instance().(*instance)
	primitive := strings.ToLower(method)
	if c.Arg("method") != nil {
		primitive = "request"
		if method == "" || strings.ContainsFunc(method, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", r) }) {
			return nil, surface.AuthorError("http.method", fmt.Sprintf("request: %q is not an HTTP method", method), "pass a method such as \"HEAD\" or \"OPTIONS\"")
		}
	}

	reqURL, err := resolve(primitive, inst.base, c.Arg("path").(string), c.Arg("params"))
	if err != nil {
		return nil, err
	}
	headers := inst.headers
	if h, ok := c.Arg("headers").(map[string]any); ok {
		extra, err := headerValues(primitive, "headers", h)
		if err != nil {
			return nil, err
		}
		headers = mergeHeaders(headers, extra)
	}
	headers = maps.Clone(headers)
	body, contentType, recorded, err := encodeBody(c, primitive)
	if err != nil {
		return nil, err
	}
	if len(body) > BodyCap {
		return nil, surface.CapExceeded(
			fmt.Sprintf("%s: the request body is over the %d MiB cap", primitive, BodyCap>>20),
			"send less per request, e.g. split the upload")
	}
	if _, set := headers["Content-Type"]; contentType != "" && !set {
		headers["Content-Type"] = contentType
	}

	var refused string
	ctx := context.WithValue(c.Context(), refusedKey{}, &refused)
	req, err := nethttp.NewRequestWithContext(ctx, method, reqURL, bytes.NewReader(body))
	if err != nil {
		return nil, surface.AuthorError("http.request", fmt.Sprintf("%s: %v", primitive, err), "")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	request := map[string]any{"method": method, "url": reqURL, "headers": headers}
	if recorded != nil {
		request["body"] = recorded
	}
	c.Record("request", request)
	if inst.insecure {
		c.Record("tls_insecure", true)
	}

	resp, err := inst.client.Do(req)
	if err != nil {
		return nil, surface.Transport(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, BodyCap+1))
	if err != nil {
		return nil, surface.Transport(err)
	}
	if len(data) > BodyCap {
		return nil, surface.CapExceeded(
			fmt.Sprintf("%s: the response body is over the %d MiB cap", primitive, BodyCap>>20),
			"narrow the response, e.g. with paging or filter query parameters")
	}
	if resp.Request != nil && resp.Request.URL.String() != reqURL {
		c.Record("final_url", resp.Request.URL.String())
	}

	respHeaders := map[string]any{}
	for k, vs := range resp.Header {
		respHeaders[strings.ToLower(k)] = strings.Join(vs, ", ")
	}
	res := HTTPResponse.New(map[string]any{
		"status":  int64(resp.StatusCode),
		"headers": respHeaders,
		"text":    string(data),
		"body":    data,
	})
	if refused != "" {
		c.Record("redirect_refused", refused)
		return nil, surface.Protocol(res, fmt.Sprintf(
			"%s %s answered %s: a cross-origin redirect to %s is not followed, so the binding's headers stay with its origin; bind that origin to its own surface in the environment",
			method, c.Arg("path"), resp.Status, refused))
	}
	if resp.StatusCode >= 400 {
		return nil, surface.Protocol(res, fmt.Sprintf("%s %s answered %s: %s", method, c.Arg("path"), resp.Status, cite(string(data))))
	}
	return res, nil
}

// resolve gives the URL of path relative to base, with params added to its
// query. Absolute URLs are author errors: a flow reaches only the host its
// binding names.
func resolve(primitive string, base *url.URL, path string, params any) (string, error) {
	ref, err := url.Parse(path)
	if err != nil {
		return "", surface.AuthorError("http.path", fmt.Sprintf("%s: path %q is not a valid URL path: %v", primitive, path, err), "")
	}
	if ref.Scheme != "" || ref.Host != "" || strings.HasPrefix(path, "//") {
		return "", surface.AuthorError("http.absolute_url",
			fmt.Sprintf("%s: %q is an absolute URL; paths are relative to the binding's base_url (%s)", primitive, path, base),
			"pass only the path, e.g. \"/orders/1\"")
	}
	u := *base
	u.Path = strings.TrimSuffix(base.Path, "/") + "/" + strings.TrimPrefix(ref.Path, "/")
	u.RawPath = ""
	q := u.Query()
	for k, vs := range ref.Query() {
		q[k] = append(q[k], vs...)
	}
	if p, ok := params.(map[string]any); ok {
		if err := addValues(q, primitive, "params", p); err != nil {
			return "", err
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String(), nil
}

// encodeBody builds the request body from the one body source given, and
// gives what to record of it.
func encodeBody(c *surface.Call, primitive string) (body []byte, contentType string, recorded any, err error) {
	var given []string
	for _, name := range []string{"json", "body", "form", "files"} {
		if c.Arg(name) != nil {
			given = append(given, name)
		}
	}
	if len(given) > 1 && !(len(given) == 2 && given[0] == "form" && given[1] == "files") {
		return nil, "", nil, surface.AuthorError("http.body",
			fmt.Sprintf("%s: got %s; a request takes one body source", primitive, strings.Join(given, "= and ")+"="),
			"pass one of json=, body=, form= or files= (files= may be combined with form=)")
	}

	switch {
	case c.Arg("files") != nil:
		return encodeMultipart(primitive, c.Arg("files").(map[string]any), c.Arg("form"))
	case c.Arg("form") != nil:
		form, err := formValues(primitive, c.Arg("form").(map[string]any))
		if err != nil {
			return nil, "", nil, err
		}
		enc := form.Encode()
		return []byte(enc), "application/x-www-form-urlencoded", enc, nil
	case c.Arg("json") != nil:
		v := c.Arg("json")
		data, err := json.Marshal(v)
		if err != nil {
			return nil, "", nil, surface.AuthorError("http.json", fmt.Sprintf("%s: json= cannot be encoded: %v", primitive, err), "pass dicts, lists, strings, numbers, booleans and None")
		}
		return data, "application/json", v, nil
	case c.Arg("body") != nil:
		switch b := c.Arg("body").(type) {
		case string:
			return []byte(b), "", b, nil
		case []byte:
			return b, "", b, nil
		}
	}
	return nil, "", nil, nil
}

// formValues encodes a form= dict.
func formValues(primitive string, form map[string]any) (url.Values, error) {
	out := url.Values{}
	return out, addValues(out, primitive, "form", form)
}

// addValues adds each entry of a params= or form= dict to out. A list value
// repeats the key.
func addValues(out url.Values, primitive, param string, m map[string]any) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		vals := []any{m[k]}
		if list, ok := m[k].([]any); ok {
			vals = list
		}
		for _, v := range vals {
			s, err := scalar(v)
			if err != nil {
				return surface.AuthorError("http."+param, fmt.Sprintf("%s: %s[%q]: %v", primitive, param, k, err), "pass strings, numbers or booleans, or a list of them")
			}
			out.Add(k, s)
		}
	}
	return nil
}

func encodeMultipart(primitive string, files map[string]any, form any) ([]byte, string, any, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	var recordedForm url.Values
	if f, ok := form.(map[string]any); ok {
		values, err := formValues(primitive, f)
		if err != nil {
			return nil, "", nil, err
		}
		recordedForm = values
		for _, k := range slices.Sorted(maps.Keys(values)) {
			for _, v := range values[k] {
				_ = w.WriteField(k, v)
			}
		}
	}
	var parts []any
	for _, field := range slices.Sorted(maps.Keys(files)) {
		spec, ok := files[field].(map[string]any)
		if r, isResource := files[field].(surface.Resource); isResource {
			spec, ok = map[string]any{"content": r}, true
		}
		if !ok {
			return nil, "", nil, filesError(primitive, field, "is not a dict or a resource")
		}
		for k := range spec {
			if k != "content" && k != "filename" && k != "content_type" {
				return nil, "", nil, filesError(primitive, field, fmt.Sprintf("has unknown key %q", k))
			}
		}
		var content []byte
		// An inline entry has no path to take a file name from, so it
		// defaults to the field name; a resource's is its basename.
		filename := field
		var resource *surface.Resource
		switch c := spec["content"].(type) {
		case string:
			content = []byte(c)
		case []byte:
			content = c
		case surface.Resource:
			content, filename, resource = c.Content, c.Name(), &c
		default:
			return nil, "", nil, filesError(primitive, field, "needs content, a string, bytes or a resource")
		}
		if spec["filename"] != nil {
			s, ok := spec["filename"].(string)
			if !ok {
				return nil, "", nil, filesError(primitive, field, "filename is not a string")
			}
			filename = s
		}
		contentType := mime.TypeByExtension(filepath.Ext(filename))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		if spec["content_type"] != nil {
			s, ok := spec["content_type"].(string)
			if !ok {
				return nil, "", nil, filesError(primitive, field, "content_type is not a string")
			}
			contentType = s
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": filename}))
		h.Set("Content-Type", contentType)
		pw, _ := w.CreatePart(h)
		_, _ = pw.Write(content)
		sum := sha256.Sum256(content)
		part := map[string]any{
			"field": field, "filename": filename, "content_type": contentType,
			"size": int64(len(content)), "sha256": hex.EncodeToString(sum[:]),
		}
		switch {
		case resource != nil:
			// A resource is versioned in the repo, so its path and hash
			// identify what was sent.
			part["resource"] = resource.Path
		case utf8.Valid(content):
			part["content"] = string(content)
		default:
			part["content"] = content
		}
		parts = append(parts, part)
	}
	_ = w.Close()
	recorded := map[string]any{"files": parts}
	if recordedForm != nil {
		recorded["form"] = recordedForm.Encode()
	}
	return buf.Bytes(), w.FormDataContentType(), recorded, nil
}

func filesError(primitive, field, what string) error {
	return surface.AuthorError("http.files", fmt.Sprintf("%s: files[%q] %s", primitive, field, what),
		`pass resource("@resources/<path>"), or {"content": str|bytes|resource, "filename": …, "content_type": …}`)
}

// scalar gives a query or form value as text.
func scalar(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	case int64, float64:
		return fmt.Sprint(v), nil
	case bool:
		if v {
			return "true", nil
		}
		return "false", nil
	}
	return "", fmt.Errorf("%v is not a string, number or boolean", v)
}

// headerValues checks that every header value is a string.
func headerValues(primitive, param string, m map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(m))
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			return nil, surface.AuthorError("http.headers", fmt.Sprintf("%s: %s[%q] is not a string", primitive, param, k), "pass every header value as a string")
		}
		out[k] = s
	}
	return out, nil
}

// mergeHeaders gives base with extra on top. Names are canonicalised, so
// "authorization" replaces "Authorization" rather than joining it.
func mergeHeaders(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for _, m := range []map[string]string{base, extra} {
		for k, v := range m {
			out[textproto.CanonicalMIMEHeaderKey(k)] = v
		}
	}
	return out
}

// summary gives the report line of a call, e.g. "GET /orders/1 → 200". An
// empty method takes it from the request primitive's method argument.
func summary(method string) func(map[string]any, any) string {
	return func(args map[string]any, result any) string {
		m := method
		if m == "" {
			m, _ = args["method"].(string)
			m = strings.ToUpper(m)
		}
		s := fmt.Sprintf("%s %v", m, args["path"])
		if v, ok := result.(surface.Value); ok {
			s += fmt.Sprintf(" → %v", v.Fields["status"])
		}
		return s
	}
}

// cite quotes a body for an error message, shortened past citeCap.
func cite(text string) string {
	if len(text) > citeCap {
		return fmt.Sprintf("%q… (%d bytes)", text[:citeCap], len(text))
	}
	return fmt.Sprintf("%q", text)
}

func parseJSON(self surface.Value, _ map[string]any) (any, error) {
	text, _ := self.Fields["text"].(string)
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, surface.Protocol(nil, fmt.Sprintf("body is not JSON (%v): %s", err, cite(text)))
	}
	if dec.More() {
		return nil, surface.Protocol(nil, fmt.Sprintf("body holds more than one JSON value: %s", cite(text)))
	}
	return fromJSON(v), nil
}

// fromJSON turns decoded JSON into surface values: integral numbers become
// int64 and the rest float64.
func fromJSON(v any) any {
	switch v := v.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case []any:
		for i := range v {
			v[i] = fromJSON(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = fromJSON(v[k])
		}
	}
	return v
}
