package assay_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// artifactOf gives the artifact a value read from an event refers to,
// failing the test when it refers to none.
func artifactOf(t *testing.T, v any) evidence.Artifact {
	t.Helper()
	a, ok := v.(evidence.Artifact)
	if !ok {
		t.Fatalf("value is %T, want an artifact reference", v)
	}
	return a
}

// checkArtifact checks that a refers, relatively, to a file under
// artifacts/ in run that holds want, and that its size, sha256 and content
// type describe it.
func checkArtifact(t *testing.T, run *evidence.Run, a evidence.Artifact, want []byte, contentType string) {
	t.Helper()
	if !strings.HasPrefix(a.Path, "artifacts/") {
		t.Errorf("artifact path = %q, want it relative, under artifacts/", a.Path)
	}
	sum := sha256.Sum256(want)
	if a.Size != int64(len(want)) || a.SHA256 != hex.EncodeToString(sum[:]) || !strings.HasPrefix(a.ContentType, contentType) {
		t.Errorf("artifact = %+v, want size %d, sha256 %x and content type %s", a, len(want), sum, contentType)
	}
	got, err := run.ReadArtifact(a)
	if err != nil {
		t.Fatalf("ReadArtifact: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("artifact holds %d bytes, want the %d bytes of the value, untruncated", len(got), len(want))
	}
}

func TestTextOver64KiBIsStoredAsAnArtifact(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/big.star": `"""The shell prints 100 KiB."""

def verify(ctx, shell):
    ctx.step("Print")
    res = shell.run("head -c 102400 /dev/zero | tr '\\0' x; echo small >&2")
    expect(len(res.stdout), "stdout length").to_equal(102400)
`})
	res := runWith(t, root, assay.RunOptions{})
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	run, err := evidence.ReadRun(res.RunDir)
	if err != nil {
		t.Fatal(err)
	}
	_, finished := calls(t, res.RunDir)
	result := finished[0].Result.(map[string]any)
	checkArtifact(t, run, artifactOf(t, result["stdout"]), []byte(strings.Repeat("x", 102400)), "text/plain")
	if result["stderr"] != "small\n" {
		t.Errorf("stderr = %#v, want text under 64 KiB kept in the event", result["stderr"])
	}
}

func TestBinaryBodyIsStoredAsAnArtifact(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), 0xff, 0x00, 0xfe, 0x01)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(png)
	}))
	defer srv.Close()
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/logo.star": `"""The logo is served."""

def verify(ctx, api):
    ctx.step("Fetch")
    res = api.get("/logo.png")
    expect(len(res.body), "size").to_equal(12)
`})
	res := runWith(t, root, assay.RunOptions{})
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	run, err := evidence.ReadRun(res.RunDir)
	if err != nil {
		t.Fatal(err)
	}
	_, finished := calls(t, res.RunDir)
	result := finished[0].Result.(map[string]any)
	checkArtifact(t, run, artifactOf(t, result["body"]), png, "image/png")
	checkArtifact(t, run, artifactOf(t, result["text"]), png, "image/png")
}

// nopInstance is an opened surface that is always reachable.
type nopInstance struct{}

func (nopInstance) Ping(context.Context) error { return nil }
func (nopInstance) Close() error               { return nil }

func TestAResultOverTheEngineBackstopIsAnErrorWithAHint(t *testing.T) {
	huge := strings.Repeat("y", 33<<20)
	for _, check := range []string{"True", "False"} {
		t.Run("check="+check, func(t *testing.T) {
			registerSurfaceType(t, &surface.Type{
				Name:   "firehose",
				Config: struct{}{},
				Open:   func(context.Context, surface.Binding) (surface.Instance, error) { return nopInstance{}, nil },
				Primitives: []surface.Primitive{{
					Name: "drink",
					Func: func(*surface.Call) (any, error) { return map[string]any{"data": huge}, nil },
				}},
			})
			root := project(t, map[string]string{"config.yaml": "version: 1\nsurfaces:\n  hose: { type: firehose }\nenvironments:\n  local:\n    hose: {}\n",
				"flows/drink.star": `"""Too much at once."""

def verify(ctx, hose):
    ctx.step("Drink")
    hose.drink(check = ` + check + `)
`})
			res := runWith(t, root, assay.RunOptions{Env: "local"})
			v := flowVerdict(t, res)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "32 MiB") || !strings.Contains(v.Reason, "hint:") {
				t.Fatalf("verdict = %q/%q (%s), want error, kind environment, naming the 32 MiB backstop with a hint", v.Verdict, v.Kind, v.Reason)
			}
			_, finished := calls(t, res.RunDir)
			if finished[0].Result != nil || !strings.Contains(finished[0].Error, "32 MiB") {
				t.Errorf("call_finished = %+v, want no result, and the error", finished[0])
			}
		})
	}
}

func TestARunDirectoryMovedElsewhereIsStillFullyReadable(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/big.star": `"""The shell prints 100 KiB."""

def verify(ctx, shell):
    ctx.step("Print")
    shell.run("head -c 102400 /dev/zero | tr '\\0' x")
`})
	out := filepath.Join(t.TempDir(), "ci", "run")
	res := runWith(t, root, assay.RunOptions{Out: out})
	if res.RunDir != out {
		t.Fatalf("run dir = %s, want %s, the one Out names", res.RunDir, out)
	}
	if entries, _ := os.ReadDir(filepath.Join(root, ".assay", "runs")); len(entries) > 0 {
		t.Errorf("runs/ holds %d entries, want none: Out places the run", len(entries))
	}

	moved := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(out, moved); err != nil {
		t.Fatal(err)
	}
	run, err := evidence.ReadRun(moved)
	if err != nil {
		t.Fatalf("ReadRun after the move: %v", err)
	}
	_, finished := calls(t, moved)
	stdout := finished[0].Result.(map[string]any)["stdout"]
	checkArtifact(t, run, artifactOf(t, stdout), []byte(strings.Repeat("x", 102400)), "text/plain")
	if len(run.Events) == 0 || run.Events[len(run.Events)-1].Type != evidence.RunFinished {
		t.Errorf("events end with %v, want run_finished", run.Events[len(run.Events)-1].Type)
	}
}

func TestOutNeverOverwritesEvidence(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/a.star": "\"\"\"A.\"\"\"\n\ndef verify(ctx):\n    pass\n"})
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(context.Background(), assay.RunOptions{Out: out}); !errors.Is(err, assay.ErrUsage) {
		t.Errorf("Run into a directory that holds files: err = %v, want a usage error", err)
	}
	empty := t.TempDir()
	if res, err := p.Run(context.Background(), assay.RunOptions{Out: empty}); err != nil || res.RunDir != empty {
		t.Errorf("Run into an empty directory: err = %v, want the run there", err)
	}
}

func TestAValueThatLooksLikeAnArtifactReferenceReadsBackAsItself(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/lookalike.star": `"""A value with a reference's shape."""

def verify(ctx, shell):
    ctx.step("Print")
    ctx.log("lookalike", data = {"$artifact": "artifacts/x.txt", "size": 1, "$$x": 2})
`})
	res := runWith(t, root, assay.RunOptions{})
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type != evidence.Log {
			continue
		}
		got := e.Payload.(*evidence.LogData).Data
		want := map[string]any{"$artifact": "artifacts/x.txt", "size": float64(1), "$$x": float64(2)}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("log data = %#v, want %#v", got, want)
		}
		return
	}
	t.Fatal("no log event")
}
