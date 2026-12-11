package cli

import "testing"

func TestEscapeControlsEscapesControlsButKeepsNewlineTabAndText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"plain text", "plain text"},
		{"héllo ✓", "héllo ✓"},
		{"a\nb\tc", "a\nb\tc"},
		{"\x00\x01\x07\x1b[31m\r", `\x00\x01\x07\x1b[31m\x0d`},
		{"\x1f", `\x1f`},
		{"del\x7f", `del\x7f`},
		{"c1\u009b2J", `c1\u009b2J`},
		{"\u0080\u009f ", `\u0080\u009f` + " "},
	} {
		if got := escapeControls(c.in); got != c.want {
			t.Errorf("escapeControls(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
