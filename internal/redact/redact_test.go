package redact

import (
	"encoding/json"
	"testing"
)

func TestKeysMasksADifferingPathThroughASensitiveKeyToTheEndOfItsOwnLine(t *testing.T) {
	r := New(nil, []string{"pin"})
	for _, tc := range []struct {
		name, in, want string
		// parses says the output is JSON; inner says its "m" string is too.
		parses, inner bool
	}{
		{
			name: "plain text",
			in:   "$.a: 1\n$.pin: x9z",
			want: "$.a: 1\n$.pin: [REDACTED]",
		},
		{
			name: "plain text, quoted value",
			in:   "$.a: expected \"q\", got \"r\"\n$.pin: unexpected \"x9z\"\n$.b: 2",
			want: "$.a: expected \"q\", got \"r\"\n$.pin: [REDACTED]\n$.b: 2",
		},
		{
			name: "plain text, an odd quote on an earlier line",
			in:   "note: 5\" screen\n$.pin: unexpected \"x9z\"",
			want: "note: 5\" screen\n$.pin: [REDACTED]",
		},
		{
			name: "plain text, an open quote on an earlier line, CRLF",
			in:   "$.a: expected \"q\r\n$.pin: expected \"x9z\", got \"a1b\"",
			want: "$.a: expected \"q\r\n$.pin: [REDACTED]",
		},
		{
			name:   "escaped once, after an escaped newline",
			in:     `{"m": "$.a: 1\n$.pin: x9z", "k": 2}`,
			want:   `{"m": "$.a: 1\n$.pin: [REDACTED]", "k": 2}`,
			parses: true,
		},
		{
			name:   "escaped once, right after the opening quote",
			in:     `{"m": "$.pin: x9z", "k": 2}`,
			want:   `{"m": "$.pin: [REDACTED]", "k": 2}`,
			parses: true,
		},
		{
			name: "after real whitespace inside a string, with a line after",
			in:   `{"m": "$.a: 1\n $.pin: x9z", "k": 2}` + "\nnext line",
			want: `{"m": "$.a: 1\n $.pin: [REDACTED]", "k": 2}` + "\nnext line",
		},
		{
			name:   "escaped twice",
			in:     `{"m": "{\"m\": \"$.a: 1\\n$.pin: x9z\"}"}`,
			want:   `{"m": "{\"m\": \"$.a: 1\\n$.pin: [REDACTED]\"}"}`,
			parses: true, inner: true,
		},
		{
			name:   "escaped CRLF line ending, line after kept",
			in:     `{"m": "$.a: 1\r\n$.pin: x9z\r\n$.b: 2"}`,
			want:   `{"m": "$.a: 1\r\n$.pin: [REDACTED]\r\n$.b: 2"}`,
			parses: true,
		},
		{
			name:   "after an escaped tab",
			in:     `{"m": "$.a: 1\t$.pin: x9z"}`,
			want:   `{"m": "$.a: 1\t$.pin: [REDACTED]"}`,
			parses: true,
		},
		{
			name:   "escaped once, a quoted value",
			in:     `{"m": "$.pin: unexpected \"x9z\"", "k": 2}`,
			want:   `{"m": "$.pin: [REDACTED]", "k": 2}`,
			parses: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := r.Keys(tc.in)
			if got != tc.want {
				t.Fatalf("Keys(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
			if !tc.parses {
				return
			}
			var v map[string]any
			if err := json.Unmarshal([]byte(got), &v); err != nil {
				t.Fatalf("output %q does not parse as JSON: %v", got, err)
			}
			if tc.inner {
				var w map[string]any
				if err := json.Unmarshal([]byte(v["m"].(string)), &w); err != nil {
					t.Fatalf("inner text %q does not parse as JSON: %v", v["m"], err)
				}
			}
		})
	}
}

func TestKeysLeavesADifferingPathThroughNoSensitiveKeyAlone(t *testing.T) {
	r := New(nil, []string{"pin"})
	for _, in := range []string{
		"$.a: 1\n$.b: x9z",
		`{"m": "$.a: 1\n$.b: x9z", "k": 2}`,
		`{"m": "$.a: x9z", "k": 2}`,
		`{"m": "$.a: 1\n $.b: x9z", "k": 2}` + "\nnext line",
		`{"m": "{\"m\": \"$.a: 1\\n$.b: x9z\"}"}`,
		`{"m": "$.a: 1\r\n$.b: x9z"}`,
		`{"m": "$.a: 1\t$.b: x9z"}`,
	} {
		if got := r.Keys(in); got != in {
			t.Errorf("Keys(%q) = %q, want it unchanged", in, got)
		}
	}
}
