package report

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// writeArtifact stores data in run's artifacts/ and gives the JSON an
// event refers to it by.
func writeArtifact(t *testing.T, dir, name string, data []byte, kind string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artifacts", name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf(`{"$artifact":"artifacts/%s","size":%d,"sha256":%q,"content_type":"x",%s}`, name, len(data), hex.EncodeToString(sum[:]), kind)
}

// callRun gives a run of one call, with a call_started and a
// call_finished holding result.
func callRun(t *testing.T, dir, args, result string) (*evidence.Run, evidence.Event) {
	t.Helper()
	lines := []string{
		started,
		`{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"g/a"}`,
		`{"seq":3,"ts":"2026-12-04T16:41:37Z","type":"call_started","flow":"g/a","surface":"s","surface_type":"t","primitive":"p","args":` + args + `}`,
		`{"seq":4,"ts":"2026-12-04T16:41:37Z","type":"call_finished","flow":"g/a","duration_ms":1,"call":3,"result":` + result + `,"detail":{"d":1}}`,
	}
	events, err := evidence.ReadEvents(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return &evidence.Run{Dir: dir, Events: events}, events[2]
}

func TestACallBodyComesFromItsSurfaceTypesRenderHookWithArtifactsReadBack(t *testing.T) {
	dir := t.TempDir()
	text := writeArtifact(t, dir, "a.txt", []byte("long stdout"), `"text":true`)
	bin := writeArtifact(t, dir, "b.bin", []byte{0xff, 0x00}, `"text":false`)
	list := writeArtifact(t, dir, "c.json", []byte(`[1,"two"]`), `"json":true`)
	run, call := callRun(t, dir, `{"cmd":"x","timeout":"5s"}`, `{"stdout":`+text+`,"raw":`+bin+`,"rows":`+list+`}`)

	var got surface.Recorded
	body := newMarkdown(run, nil, nil, func(typ, primitive string, rec surface.Recorded) (surface.Rendering, bool) {
		if typ != "t" || primitive != "p" {
			t.Errorf("hook asked for %s.%s", typ, primitive)
		}
		got = rec
		return surface.Rendering{Blocks: []surface.Block{{Lang: "console", Text: "$ x\n"}}, Meta: []string{"exit 0"}}, true
	}).callBody(call)

	want := surface.Recorded{
		Args:   map[string]any{"cmd": "x", "timeout": "5s"},
		Result: map[string]any{"stdout": "long stdout", "raw": []byte{0xff, 0x00}, "rows": []any{float64(1), "two"}},
		Detail: map[string]any{"d": float64(1)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hook got  %#v\nwant %#v", got, want)
	}
	if want := (callBody{
		Rendering: surface.Rendering{Blocks: []surface.Block{{Lang: "console", Text: "$ x\n"}}, Meta: []string{"exit 0"}},
		Artifacts: []string{"artifacts/a.txt", "artifacts/b.bin", "artifacts/c.json"},
	}); !reflect.DeepEqual(body, want) {
		t.Errorf("body %#v\nwant %#v", body, want)
	}
}

func TestACallOfASurfaceTypeWithoutARenderHookFallsBackToJSON(t *testing.T) {
	run, call := callRun(t, t.TempDir(), `{"q":"x","timeout":"5s","check":true}`, `{"n":3}`)
	for name, render := range map[string]Render{
		"no hooks":     nil,
		"no hook":      func(string, string, surface.Recorded) (surface.Rendering, bool) { return surface.Rendering{}, false },
		"empty render": func(string, string, surface.Recorded) (surface.Rendering, bool) { return surface.Rendering{}, true },
	} {
		body := newMarkdown(run, nil, nil, render).callBody(call)
		want := callBody{Rendering: surface.Rendering{Blocks: []surface.Block{
			{Lang: "json", Text: "{\n  \"q\": \"x\"\n}"},
			{Lang: "json", Text: "{\n  \"n\": 3\n}"},
		}}}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("%s: body %#v\nwant %#v", name, body, want)
		}
	}
}
