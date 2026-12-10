package http

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	nethttp "net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/abellagonzalo/assay/surface"
)

// shownResponseHeaders are the response headers a rendering shows.
var shownResponseHeaders = []string{"Content-Type", "Location"}

// render shows a call as HTTP messages: the request as sent, with every
// recorded header, then the response's status line, Content-Type and
// Location. JSON bodies are pretty-printed. A call that sent no request
// renders with no blocks.
func render(r surface.Recorded) surface.Rendering {
	req, ok := r.Detail["request"].(map[string]any)
	if !ok {
		return surface.Rendering{}
	}
	raw, _ := req["url"].(string)
	if raw == "" {
		raw, _ = r.Detail["final_url"].(string)
	}
	u, err := url.Parse(raw)
	if err != nil {
		u = &url.URL{Path: raw}
	}
	var b strings.Builder
	method, _ := req["method"].(string)
	fmt.Fprintf(&b, "%s %s HTTP/1.1\nHost: %s\n", method, u.RequestURI(), u.Host)
	headers, _ := req["headers"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		fmt.Fprintf(&b, "%s: %v\n", name, headers[name])
	}
	var contentType string
	for name, v := range headers {
		if strings.EqualFold(name, "Content-Type") {
			contentType = fmt.Sprint(v)
		}
	}
	writeBody(&b, requestBody(req["body"], contentType))
	out := surface.Rendering{Blocks: []surface.Block{{Lang: "http", Text: b.String()}}}

	res, ok := r.Result.(surface.Value)
	if !ok {
		return out
	}
	status, _ := surface.IntOf(res.Fields["status"])
	statusLine := fmt.Sprintf("%d %s", status, nethttp.StatusText(int(status)))
	b.Reset()
	fmt.Fprintf(&b, "HTTP/1.1 %s\n", strings.TrimSpace(statusLine))
	respHeaders, _ := res.Fields["headers"].(map[string]any)
	contentType = ""
	for _, name := range shownResponseHeaders {
		if v, ok := respHeaders[strings.ToLower(name)]; ok {
			fmt.Fprintf(&b, "%s: %v\n", name, v)
			if name == "Content-Type" {
				contentType = fmt.Sprint(v)
			}
		}
	}
	text, _ := res.Fields["text"].(string)
	writeBody(&b, textBody(text, contentType))
	out.Blocks = append(out.Blocks, surface.Block{Lang: "http", Text: b.String()})
	out.Meta = []string{strings.TrimSpace(statusLine)}
	return out
}

// writeBody writes a message's body after the blank line that ends its
// headers, if it has one.
func writeBody(b *strings.Builder, body string) {
	if body == "" {
		return
	}
	b.WriteString("\n" + body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteByte('\n')
	}
}

// requestBody gives a recorded request body as text: a json= value or a
// multipart upload's description as pretty JSON, and text as textBody
// gives it.
func requestBody(body any, contentType string) string {
	switch body := body.(type) {
	case nil:
		return ""
	case string:
		return textBody(body, contentType)
	case []byte:
		return textBody(string(body), contentType)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(body); err != nil {
		return fmt.Sprint(body)
	}
	return b.String()
}

// textBody gives a body's text, pretty-printed when it is JSON, or how
// many bytes it holds when it is not text.
func textBody(text, contentType string) string {
	if !utf8.ValidString(text) {
		return fmt.Sprintf("(%d bytes of binary data)", len(text))
	}
	t := strings.TrimSpace(text)
	if strings.Contains(contentType, "json") || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		var b bytes.Buffer
		if json.Indent(&b, []byte(t), "", "  ") == nil {
			return b.String()
		}
	}
	return text
}
