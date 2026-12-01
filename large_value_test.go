package assay_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

func TestALongListIsStoredAsAJSONArtifact(t *testing.T) {
	v, events, runDir := runFlowDir(t, `"""Compare long lists."""

def verify(ctx):
    ctx.step("Compare")
    expect(list(range(100000)), "numbers").to_equal([n + 1 for n in range(100000)])
`)
	if v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %q (%.300s), want fail", v.Verdict, v.Reason)
	}
	if n := longestLine(t, runDir); n > smallLine {
		t.Errorf("longest event line = %d bytes, want at most %d", n, smallLine)
	}
	run, err := evidence.ReadRun(runDir)
	if err != nil {
		t.Fatal(err)
	}
	e := expects(events)[0]
	a := artifactOf(t, e.Actual)
	if !a.JSON || a.ContentType != "application/json" || a.Text {
		t.Errorf("artifact = %+v, want a JSON value, content type application/json", a)
	}
	got, err := run.ReadValue(a)
	if err != nil {
		t.Fatalf("ReadValue: %v", err)
	}
	want := make([]any, 100000)
	for i := range want {
		want[i] = float64(i)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("actual reads back as %.200v, want the list 0..99999 whole", got)
	}
	exp, err := run.ReadValue(artifactOf(t, e.Expected))
	if err != nil {
		t.Fatalf("ReadValue: %v", err)
	}
	if l, ok := exp.([]any); !ok || len(l) != 100000 || l[0] != float64(1) || l[99999] != float64(100000) {
		t.Errorf("expected reads back as %.200v, want the list 1..100000 whole", exp)
	}
}

func TestALargeDictReadsBackWithTheValuesStoredInside(t *testing.T) {
	_, events, runDir := runFlowDir(t, `"""Log a large dict."""

def verify(ctx):
    ctx.step("Log")
    ctx.log("rows", data = {"$id": 7, "note": "y" * 100000, "a": list(range(7000)), "b": list(range(7000))})
`)
	run, err := evidence.ReadRun(runDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		p, ok := e.Payload.(*evidence.LogData)
		if !ok {
			continue
		}
		got, err := run.ReadValue(artifactOf(t, p.Data))
		if err != nil {
			t.Fatalf("ReadValue: %v", err)
		}
		m, _ := got.(map[string]any)
		if m["$id"] != float64(7) {
			t.Errorf("$id = %#v, want 7, its key read back as written", m["$id"])
		}
		checkArtifact(t, run, artifactOf(t, m["note"]), []byte(strings.Repeat("y", 100000)), "text/plain")
		for _, k := range []string{"a", "b"} {
			if l, _ := m[k].([]any); len(l) != 7000 || l[6999] != float64(6999) {
				t.Errorf("%s = %.200v, want all 7000 numbers, held in the dict's own artifact", k, m[k])
			}
		}
		if n := longestLine(t, runDir); n > smallLine {
			t.Errorf("longest event line = %d bytes, want at most %d", n, smallLine)
		}
		return
	}
	t.Fatal("no log event")
}

func TestManyDeferArgumentsAreStoredWhole(t *testing.T) {
	_, events, runDir := runFlowDir(t, `"""Defer with many arguments."""

def undo(*args, **kwargs):
    pass

def verify(ctx):
    ctx.step("Create")
    ctx.defer(undo, *list(range(20000)), **{"k%d" % i: i for i in range(10000)})
`)
	if n := longestLine(t, runDir); n > smallLine {
		t.Errorf("longest event line = %d bytes, want at most %d", n, smallLine)
	}
	run, err := evidence.ReadRun(runDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		d, ok := e.Payload.(*evidence.DeferRegisteredData)
		if !ok {
			continue
		}
		args, err := run.ReadValue(artifactOf(t, d.Args))
		if l, _ := args.([]any); err != nil || len(l) != 20000 || l[19999] != float64(19999) {
			t.Errorf("args read back as %.200v (%v), want all 20000", args, err)
		}
		kwargs, err := run.ReadValue(artifactOf(t, d.Kwargs))
		if m, _ := kwargs.(map[string]any); err != nil || len(m) != 10000 || m["k9999"] != float64(9999) {
			t.Errorf("kwargs read back as %.200v (%v), want all 10000", kwargs, err)
		}
		return
	}
	t.Fatal("no defer_registered event")
}
