package http_test

import (
	"reflect"
	"testing"

	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/http"
)

func primitive(t *testing.T, name string) surface.Primitive {
	t.Helper()
	for _, p := range http.Type.Primitives {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no primitive %s", name)
	return surface.Primitive{}
}

func response(status float64, headers map[string]any, text string) surface.Value {
	return http.HTTPResponse.New(map[string]any{"status": status, "headers": headers, "text": text, "body": text})
}

func TestRenderShowsAJSONExchangeAsHTTPMessages(t *testing.T) {
	got := primitive(t, "post").Render(surface.Recorded{
		Args: map[string]any{"path": "/orders/1042/confirm"},
		Detail: map[string]any{"request": map[string]any{
			"method": "POST",
			"url":    "http://orders.default.svc.cluster.local/api/v1/orders/1042/confirm?dry=1",
			"headers": map[string]any{
				"Content-Type":  "application/json",
				"Authorization": "[REDACTED]",
			},
			"body": map[string]any{"reason": "customer-request", "locale": "en-GB"},
		}},
		Result: response(204, map[string]any{"server": "envoy", "content-type": "text/plain"}, ""),
	})
	want := surface.Rendering{
		Blocks: []surface.Block{
			{Lang: "http", Text: "POST /api/v1/orders/1042/confirm?dry=1 HTTP/1.1\n" +
				"Host: orders.default.svc.cluster.local\n" +
				"Authorization: [REDACTED]\n" +
				"Content-Type: application/json\n" +
				"\n" +
				"{\n  \"locale\": \"en-GB\",\n  \"reason\": \"customer-request\"\n}\n"},
			{Lang: "http", Text: "HTTP/1.1 204 No Content\nContent-Type: text/plain\n"},
		},
		Meta: []string{"204 No Content"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestRenderPrettyPrintsAJSONResponseBodyAndShowsLocation(t *testing.T) {
	got := primitive(t, "request").Render(surface.Recorded{
		Args:   map[string]any{"method": "get", "path": "/x"},
		Detail: map[string]any{"request": map[string]any{"method": "GET", "url": "https://api.example.com/x", "headers": map[string]any{}}},
		Result: response(302, map[string]any{"content-type": "application/json; charset=utf-8", "location": "/y", "date": "today"}, `{"a":[1,2]}`),
	})
	want := "HTTP/1.1 302 Found\nContent-Type: application/json; charset=utf-8\nLocation: /y\n\n{\n  \"a\": [\n    1,\n    2\n  ]\n}\n"
	if got.Blocks[0].Text != "GET /x HTTP/1.1\nHost: api.example.com\n" {
		t.Errorf("request %q", got.Blocks[0].Text)
	}
	if got.Blocks[1].Text != want {
		t.Errorf("response %q\nwant     %q", got.Blocks[1].Text, want)
	}
}

func TestRenderShowsANonJSONBodyAsText(t *testing.T) {
	got := primitive(t, "put").Render(surface.Recorded{
		Detail: map[string]any{"request": map[string]any{
			"method": "PUT", "url": "http://h/form", "headers": map[string]any{"Content-Type": "application/x-www-form-urlencoded"},
			"body": "a=1&b=two",
		}},
		Result: response(500, map[string]any{"content-type": "text/plain"}, "boom {not json"),
	})
	if want := "PUT /form HTTP/1.1\nHost: h\nContent-Type: application/x-www-form-urlencoded\n\na=1&b=two\n"; got.Blocks[0].Text != want {
		t.Errorf("request %q\nwant    %q", got.Blocks[0].Text, want)
	}
	if want := "HTTP/1.1 500 Internal Server Error\nContent-Type: text/plain\n\nboom {not json\n"; got.Blocks[1].Text != want {
		t.Errorf("response %q\nwant     %q", got.Blocks[1].Text, want)
	}
}

func TestRenderPrettyPrintsAJSONStringBodyAndDescribesBinaryBodies(t *testing.T) {
	got := primitive(t, "post").Render(surface.Recorded{
		Detail: map[string]any{"request": map[string]any{
			"method": "POST", "url": "http://h/", "headers": map[string]any{"Content-Type": "application/json"},
			"body": `{"k":"v"}`,
		}},
		Result: http.HTTPResponse.New(map[string]any{"status": float64(200), "headers": map[string]any{}, "text": "\xff\xfe", "body": []byte{0xff, 0xfe}}),
	})
	if want := "POST / HTTP/1.1\nHost: h\nContent-Type: application/json\n\n{\n  \"k\": \"v\"\n}\n"; got.Blocks[0].Text != want {
		t.Errorf("request %q", got.Blocks[0].Text)
	}
	if want := "HTTP/1.1 200 OK\n\n(2 bytes of binary data)\n"; got.Blocks[1].Text != want {
		t.Errorf("response %q", got.Blocks[1].Text)
	}
}

func TestRenderOfARequestThatGotNoResponseShowsTheRequestAlone(t *testing.T) {
	got := primitive(t, "get").Render(surface.Recorded{
		Detail: map[string]any{"request": map[string]any{"method": "GET", "url": "http://h/a", "headers": map[string]any{}}},
		Error:  "connection refused",
	})
	want := surface.Rendering{Blocks: []surface.Block{{Lang: "http", Text: "GET /a HTTP/1.1\nHost: h\n"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
}

func TestRenderOfACallThatSentNothingFallsBack(t *testing.T) {
	got := primitive(t, "get").Render(surface.Recorded{Args: map[string]any{"path": "https://elsewhere/"}, Error: "absolute URL"})
	if len(got.Blocks) != 0 {
		t.Errorf("got %#v, want no blocks", got)
	}
}
