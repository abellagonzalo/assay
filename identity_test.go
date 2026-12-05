package assay_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

var runIDPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-z]{4}$`)

// leftoverPattern is the documented pattern that recognises a minted uid.
var leftoverPattern = regexp.MustCompile(`-\d{8}-\d{6}-[0-9a-z]{4}-[0-9a-f]{6}-\d+$`)

// logged returns the data of every log event, in order.
func logged(events []evidence.Event) []any {
	var out []any
	for _, e := range events {
		if e.Type == evidence.Log {
			out = append(out, e.Payload.(*evidence.LogData).Data)
		}
	}
	return out
}

func TestRunIDIsUTCStartTimeWithRandomSuffixAndSortsByStart(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig})

	before := time.Now().UTC().Truncate(time.Second)
	first := run(t, root)
	time.Sleep(1100 * time.Millisecond)
	second := run(t, root)
	after := time.Now().UTC()

	for _, res := range []*assay.RunResult{first, second} {
		if !runIDPattern.MatchString(res.RunID) {
			t.Fatalf("run id %q does not match YYYYMMDD-HHMMSS-xxxx", res.RunID)
		}
		started, err := time.Parse("20060102-150405", res.RunID[:15])
		if err != nil {
			t.Fatal(err)
		}
		if started.Before(before) || started.After(after) {
			t.Errorf("run id %q is not the UTC start time (between %s and %s)", res.RunID, before, after)
		}
		if filepath.Base(res.RunDir) != res.RunID {
			t.Errorf("run dir %q is not named after run id %q", res.RunDir, res.RunID)
		}
	}
	if first.RunID >= second.RunID {
		t.Errorf("run ids do not sort by start time: %q then %q", first.RunID, second.RunID)
	}
}

func TestUIDHasDocumentedShapeAndEmitsUIDEvents(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/orders/refund.star": `"""Names come from the run identity."""

def setup(ctx):
    return [ctx.uid("cust"), ctx.uid("order"), ctx.uid("cust")]

def verify(ctx, data):
    ctx.step("Names")
    ctx.log("names", data)
    ctx.log("run id", ctx.run_id)
`,
	})

	res := run(t, root)
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	events := readEvents(t, res.RunDir)
	logs := logged(events)
	if logs[1] != res.RunID {
		t.Errorf("ctx.run_id = %v, want %q", logs[1], res.RunID)
	}

	// sha256("orders/refund") starts with 49c5e4.
	const flowcode = "49c5e4"
	want := []any{
		"cust-" + res.RunID + "-" + flowcode + "-1",
		"order-" + res.RunID + "-" + flowcode + "-2",
		"cust-" + res.RunID + "-" + flowcode + "-3",
	}
	if !reflect.DeepEqual(logs[0], want) {
		t.Fatalf("uids = %v, want %v", logs[0], want)
	}
	var minted []any
	for _, e := range events {
		if e.Type == evidence.UID {
			u := e.Payload.(*evidence.UIDData)
			minted = append(minted, u.UID)
			if e.Phase != "setup" || !strings.HasPrefix(u.UID, u.Prefix+"-") {
				t.Errorf("uid event = %+v / %+v", e, u)
			}
		}
	}
	if !reflect.DeepEqual(minted, want) {
		t.Errorf("uid events = %v, want %v", minted, want)
	}
	for _, u := range want {
		if !leftoverPattern.MatchString(u.(string)) {
			t.Errorf("uid %q does not match the leftover pattern", u)
		}
	}
}

func TestUIDCounterIsPerFlow(t *testing.T) {
	src := `"""Counts its own uids."""

def verify(ctx):
    ctx.step("Name")
    ctx.log("uid", ctx.uid("x"))
`
	root := project(t, map[string]string{
		"config.yaml":  minimalConfig,
		"flows/a.star": src,
		"flows/b.star": src,
	})
	events := readEvents(t, run(t, root).RunDir)
	for _, u := range logged(events) {
		if !strings.HasSuffix(u.(string), "-1") {
			t.Errorf("uid %q: each flow's counter should start at 1", u)
		}
	}
}

// A literal invalid prefix is a static problem (see check_test.go); one
// computed at run time is an author error.
func TestInvalidUIDPrefixIsAnAuthorError(t *testing.T) {
	for _, prefix := range []string{"", "Cust", "1cust", "cust-x", "abcdefghijklm"} {
		t.Run(prefix, func(t *testing.T) {
			v, events := runFlow(t, `"""Bad prefix."""

def verify(ctx):
    ctx.step("Name")
    prefix = "`+prefix+`"
    ctx.uid(prefix)
`)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Fatalf("verdict = %q/%q (%s), want an author error", v.Verdict, v.Kind, v.Reason)
			}
			if !strings.Contains(v.Reason, "[a-z][a-z0-9]{0,11}") {
				t.Errorf("reason %q does not give the prefix rule", v.Reason)
			}
			for _, e := range events {
				if e.Type == evidence.UID {
					t.Errorf("an invalid prefix minted a uid: %+v", e.Payload)
				}
			}
		})
	}
	// The longest valid prefix is 12 characters.
	v, _ := runFlow(t, `"""Long prefix."""

def verify(ctx):
    ctx.step("Name")
    ctx.uid("abcdefghijk1")
`)
	if v.Verdict != assay.VerdictPass {
		t.Errorf("12-char prefix: verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
}

const randomFlow = `"""Uses names and random choices."""

def verify(ctx):
    ctx.step("Choose")
    ctx.log("picks", {
        "uid": ctx.uid("cust"),
        "choice": ctx.random.choice(["FR", "DE", "ES", "IT"]),
        "int": ctx.random.int(1, 1000000),
        "string": ctx.random.string(12),
        "hex": ctx.random.string(8, alphabet = "0123456789abcdef"),
        "shuffle": ctx.random.shuffle([1, 2, 3, 4, 5, 6, 7, 8]),
    })
`

func TestReplayWithSameRunIDReproducesUIDsAndRandomChoices(t *testing.T) {
	files := map[string]string{"config.yaml": minimalConfig, "flows/f.star": randomFlow}
	first := run(t, project(t, files))
	replay := runWith(t, project(t, files), assay.RunOptions{RunID: first.RunID})

	if replay.RunID != first.RunID {
		t.Fatalf("replay run id = %q, want %q", replay.RunID, first.RunID)
	}
	a, b := logged(readEvents(t, first.RunDir)), logged(readEvents(t, replay.RunDir))
	if len(a) != 1 || !reflect.DeepEqual(a, b) {
		t.Errorf("replay differs:\n first: %v\nreplay: %v", a, b)
	}
}

func TestDifferentRunsMakeDifferentRandomChoices(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": randomFlow})
	a := logged(readEvents(t, runWith(t, root, assay.RunOptions{RunID: "20260101-000000-aaaa"}).RunDir))
	b := logged(readEvents(t, runWith(t, root, assay.RunOptions{RunID: "20260101-000000-aaab"}).RunDir))
	pa, pb := a[0].(map[string]any), b[0].(map[string]any)
	if pa["string"] == pb["string"] && pa["int"] == pb["int"] {
		t.Errorf("two run ids gave the same random choices: %v", pa)
	}
}

func TestRandomResultsRespectTheirBounds(t *testing.T) {
	v, _ := runFlow(t, `"""Random values stay in range."""

def verify(ctx):
    ctx.step("Bounds")
    for i in range(200):
        n = ctx.random.int(-2, 2)
        expect(n, "int").to_be_at_least(-2)
        expect(n, "int").to_be_at_most(2)
    expect(ctx.random.int(7, 7), "degenerate").to_equal(7)
    s = ctx.random.string(40, alphabet = "ab")
    expect(len(s), "length").to_equal(40)
    expect(s, "alphabet").to_match("^[ab]+$")
    expect(ctx.random.string(30), "default alphabet").to_match("^[0-9a-z]{30}$")
    expect(sorted(ctx.random.shuffle((3, 1, 2))), "shuffle keeps elements").to_equal([1, 2, 3])
    expect(["x", "y"], "choice").to_contain(ctx.random.choice(("x", "y")))
`)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestMisusingRandomIsAnAuthorError(t *testing.T) {
	for name, call := range map[string]string{
		"empty choice":   `ctx.random.choice([])`,
		"inverted range": `ctx.random.int(5, 1)`,
		"empty alphabet": `ctx.random.string(3, alphabet = "")`,
		"negative n":     `ctx.random.string(-1)`,
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := runFlow(t, `"""Misuse."""

def verify(ctx):
    ctx.step("Misuse")
    `+call+`
`)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Errorf("verdict = %q/%q (%s), want an author error", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestFlowSeedIsRecordedAndDerivedFromRunIDAndFlow(t *testing.T) {
	src := `"""Seeded."""

def verify(ctx):
    ctx.step("Nothing")
`
	files := map[string]string{"config.yaml": minimalConfig, "flows/a.star": src, "flows/b.star": src}
	seeds := func(runID string) map[string]string {
		out := map[string]string{}
		res := runWith(t, project(t, files), assay.RunOptions{RunID: runID})
		for _, e := range readEvents(t, res.RunDir) {
			if e.Type == evidence.FlowStarted {
				out[e.Flow] = e.Payload.(*evidence.FlowStartedData).Seed
			}
		}
		return out
	}
	one, again, other := seeds("20260101-000000-aaaa"), seeds("20260101-000000-aaaa"), seeds("20260101-000000-zzzz")
	if one["a"] == "" || one["a"] == one["b"] {
		t.Errorf("flow seeds = %v, want a distinct seed per flow", one)
	}
	if !reflect.DeepEqual(one, again) {
		t.Errorf("same run id gave seeds %v then %v", one, again)
	}
	if one["a"] == other["a"] {
		t.Errorf("different run ids gave the same seed %q", one["a"])
	}
}

func TestNowReturnsATimeAndEmitsAClockEvent(t *testing.T) {
	before := time.Now()
	v, events := runFlow(t, `"""Reads the clock."""

def verify(ctx):
    ctx.step("Clock")
    t = ctx.now()
    ctx.log("now", {"type": type(t), "unix_nano": t.unix_nano, "year": t.year})
`)
	after := time.Now()
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	got := logged(events)[0].(map[string]any)
	if got["type"] != "time.time" {
		t.Errorf("ctx.now() type = %v, want time.time", got["type"])
	}
	returned := time.Unix(0, int64(got["unix_nano"].(float64)))
	var clocks []*evidence.ClockData
	for _, e := range events {
		if e.Type == evidence.Clock {
			clocks = append(clocks, e.Payload.(*evidence.ClockData))
			if e.Step != "Clock" {
				t.Errorf("clock event not in its step: %+v", e)
			}
		}
	}
	if len(clocks) != 1 {
		t.Fatalf("got %d clock events, want 1", len(clocks))
	}
	// unix_nano went through a float64 in the log; compare at microsecond
	// precision.
	if d := clocks[0].Time.Sub(returned); d > time.Microsecond || d < -time.Microsecond {
		t.Errorf("clock event time %s, ctx.now() returned %s", clocks[0].Time, returned)
	}
	if clocks[0].Time.Before(before) || clocks[0].Time.After(after) {
		t.Errorf("clock time %s is not now", clocks[0].Time)
	}
}

func TestRunIDCollisionRefusesAndWritesNothing(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": randomFlow})
	first := run(t, root)
	before := readEvents(t, first.RunDir)

	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{RunID: first.RunID})
	if !errors.Is(err, assay.ErrRunExists) || res != nil {
		t.Fatalf("Run = %v, %v; want ErrRunExists and no result", res, err)
	}
	if after := readEvents(t, first.RunDir); len(after) != len(before) {
		t.Errorf("the existing run's evidence changed: %d events, then %d", len(before), len(after))
	}
	entries, _ := os.ReadDir(filepath.Join(root, ".assay", "runs"))
	if len(entries) != 1 {
		t.Errorf("runs/ holds %d entries, want 1", len(entries))
	}
}

func TestMalformedRunIDIsRefused(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"latest", "20260101-000000-AAAA", "../x", "20260101-000000-aaaa/x"} {
		if _, err := p.Run(context.Background(), assay.RunOptions{RunID: id}); !errors.Is(err, assay.ErrInvalidRunID) {
			t.Errorf("run id %q: err = %v, want ErrInvalidRunID", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".assay", "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused run created runs/: %v", err)
	}
}

func TestRunIDCollisionIsReportedBeforeEnvironmentProblems(t *testing.T) {
	const id = "20260101-000000-aaaa"
	root := project(t, map[string]string{
		"config.yaml":        twoEnvConfig,
		"runs/" + id + "/.k": "",
	})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(context.Background(), assay.RunOptions{RunID: id, Env: "nowhere"}); !errors.Is(err, assay.ErrRunExists) {
		t.Errorf("err = %v, want ErrRunExists before the unknown environment", err)
	}
}
