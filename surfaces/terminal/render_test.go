package terminal_test

import (
	"reflect"
	"testing"

	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/terminal"
)

func render(t *testing.T, rec surface.Recorded) surface.Rendering {
	t.Helper()
	return terminal.Type.Primitives[0].Render(rec)
}

func result(exit float64, stdout, stderr string) surface.Value {
	return terminal.CommandResult.New(map[string]any{"exit_code": exit, "stdout": stdout, "stderr": stderr})
}

func TestRenderShowsAStringCommandVerbatimWithItsOutput(t *testing.T) {
	cmd := "kubectl get deployment orders \\\n  -n shop"
	got := render(t, surface.Recorded{
		Args:   map[string]any{"cmd": cmd},
		Result: result(0, "3\n", ""),
		Detail: map[string]any{"cwd": "/repo"},
		Root:   "/repo",
	})
	want := surface.Rendering{
		Blocks: []surface.Block{{Lang: "console", Text: "$ kubectl get deployment orders \\\n  -n shop\n3\n"}},
		Meta:   []string{"exit 0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestRenderShellQuotesAnArgvListOntoOneLine(t *testing.T) {
	got := render(t, surface.Recorded{
		Args:   map[string]any{"cmd": []any{"ls", "a b", "it's", "", "--x=1"}},
		Result: result(0, "", ""),
	})
	if want := `$ ls 'a b' 'it'\''s' '' --x=1` + "\n"; got.Blocks[0].Text != want {
		t.Errorf("got %q, want %q", got.Blocks[0].Text, want)
	}
}

func TestRenderDividesStdoutFromStderrOnlyWhenBothHaveOutput(t *testing.T) {
	cases := []struct {
		name           string
		stdout, stderr string
		want           string
	}{
		{"both", "out", "err\n", "$ x\nout\n# stderr\nerr\n"},
		{"stderr only", "", "err\n", "$ x\nerr\n"},
		{"neither", "", "", "$ x\n"},
	}
	for _, c := range cases {
		got := render(t, surface.Recorded{Args: map[string]any{"cmd": "x"}, Result: result(1, c.stdout, c.stderr)})
		if got.Blocks[0].Text != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got.Blocks[0].Text, c.want)
		}
		if !reflect.DeepEqual(got.Meta, []string{"exit 1"}) {
			t.Errorf("%s: meta %q, want exit 1", c.name, got.Meta)
		}
	}
}

func TestRenderGivesCwdOnlyWhenItIsNotTheRepoRoot(t *testing.T) {
	got := render(t, surface.Recorded{
		Args:   map[string]any{"cmd": "x"},
		Result: result(0, "", ""),
		Detail: map[string]any{"cwd": "/repo/services/api"},
		Root:   "/repo",
	})
	if want := []string{"exit 0", "cwd services/api"}; !reflect.DeepEqual(got.Meta, want) {
		t.Errorf("meta %q, want %q", got.Meta, want)
	}
}

func TestRenderOfACallWithNoResultShowsTheCommandAlone(t *testing.T) {
	got := render(t, surface.Recorded{Args: map[string]any{"cmd": "sleep 9"}, Error: "timed out"})
	want := surface.Rendering{Blocks: []surface.Block{{Lang: "console", Text: "$ sleep 9\n"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestSummaryIsTheCommandAsAShellWouldRunIt(t *testing.T) {
	summary := terminal.Type.Primitives[0].Summary
	for _, tc := range []struct {
		cmd  any
		want string
	}{
		{"echo hi && false", "$ echo hi && false"},
		{[]any{"echo", "hello world", "x"}, "$ echo 'hello world' x"},
	} {
		if got := summary(map[string]any{"cmd": tc.cmd}, nil); got != tc.want {
			t.Errorf("summary of %v = %q, want %q", tc.cmd, got, tc.want)
		}
	}
}
