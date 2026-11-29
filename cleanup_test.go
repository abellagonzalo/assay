package assay_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

func TestCleanupsRunInReverseRegistrationOrderWhateverTheVerdict(t *testing.T) {
	endings := map[string]struct {
		ending  string
		verdict assay.Verdict
	}{
		"pass":  {`expect(1, "one").to_equal(1)`, assay.VerdictPass},
		"fail":  {`expect(1, "one").to_equal(2)`, assay.VerdictFail},
		"error": {`fail("cannot go on")`, assay.VerdictError},
	}
	for name, tc := range endings {
		t.Run(name, func(t *testing.T) {
			v, events := runFlow(t, `"""Cleanups undo what the flow created."""

def undo(ctx, what):
    ctx.log("undo " + what)

def setup(ctx):
    ctx.defer(undo, ctx, "first")

def verify(ctx):
    ctx.step("Create")
    ctx.defer(undo, ctx, "second")
    ctx.defer(undo, ctx, what = "third")
    `+tc.ending+`
`)
			if v.Verdict != tc.verdict {
				t.Errorf("verdict = %q (%s), want %q", v.Verdict, v.Reason, tc.verdict)
			}
			var undone []string
			for _, e := range events {
				if e.Type == evidence.Log {
					undone = append(undone, e.Payload.(*evidence.LogData).Message)
				}
			}
			want := []string{"undo third", "undo second", "undo first"}
			if !reflect.DeepEqual(undone, want) {
				t.Errorf("cleanups ran as %q, want %q", undone, want)
			}
		})
	}
}

func TestDeferRegisteredRecordsTheCallableArgsAndRegistrationSite(t *testing.T) {
	_, events := runFlow(t, `"""Registrations are recorded."""

def delete_customer(id, hard = False):
    pass

def verify(ctx):
    ctx.step("Create")
    ctx.defer(delete_customer, "c-1", hard = True)
    ctx.defer(ctx.log, "bye")
`)
	var got []evidence.DeferRegisteredData
	for _, e := range events {
		if e.Type == evidence.DeferRegistered {
			if e.Phase != "verify" || e.Step != "Create" {
				t.Errorf("defer_registered context = %q/%q, want verify/Create", e.Phase, e.Step)
			}
			got = append(got, *e.Payload.(*evidence.DeferRegisteredData))
		}
	}
	want := []evidence.DeferRegisteredData{
		{Name: "delete_customer", Args: []any{"c-1"}, Kwargs: map[string]any{"hard": true}, File: ".assay/flows/flow.star", Line: 8, Col: 14},
		{Name: "ctx.log", Args: []any{"bye"}, File: ".assay/flows/flow.star", Line: 9, Col: 14},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("defer_registered = %+v\nwant %+v", got, want)
	}
}

func TestFailingCleanupIsRecordedAndChangesNothingElse(t *testing.T) {
	for _, verdict := range []assay.Verdict{assay.VerdictPass, assay.VerdictFail} {
		t.Run(string(verdict), func(t *testing.T) {
			ending := `expect(1, "one").to_equal(1)`
			if verdict == assay.VerdictFail {
				ending = `expect(1, "one").to_equal(2)`
			}
			v, events := runFlow(t, `"""A broken cleanup does not stop the others."""

def broken():
    fail("HTTP 500")

def verify(ctx):
    ctx.step("Create")
    ctx.defer(ctx.log, "undo first")
    ctx.defer(broken)
    ctx.defer(ctx.log, "undo third")
    `+ending+`
`)
			if v.Verdict != verdict {
				t.Errorf("verdict = %q (%s), want %q", v.Verdict, v.Reason, verdict)
			}
			registered := map[int64]bool{}
			var outcomes []evidence.CleanupOutcome
			for _, e := range events {
				switch e.Type {
				case evidence.DeferRegistered:
					registered[e.Seq] = true
				case evidence.CleanupFinished:
					d := e.Payload.(*evidence.CleanupFinishedData)
					if !registered[d.Defer] {
						t.Errorf("cleanup_finished links to e%d, which is no defer_registered", d.Defer)
					}
					if e.Phase != "" || e.DurationMS == nil {
						t.Errorf("cleanup_finished phase = %q, duration = %v", e.Phase, e.DurationMS)
					}
					if d.Outcome == evidence.CleanupFailed && !strings.Contains(d.Error, "HTTP 500") {
						t.Errorf("cleanup_failed error = %q, want it to say why", d.Error)
					}
					outcomes = append(outcomes, d.Outcome)
				}
			}
			want := []evidence.CleanupOutcome{evidence.CleanupOK, evidence.CleanupFailed, evidence.CleanupOK}
			if !reflect.DeepEqual(outcomes, want) {
				t.Errorf("outcomes = %q, want %q", outcomes, want)
			}
		})
	}
}

func TestFailedCleanupBecomesAFindingListingTheLeftoversInItsArgs(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/flow.star": `"""A failed cleanup leaves data behind."""

def delete_all(path, refs):
    fail("HTTP 500")

def verify(ctx):
    ctx.step("Create")
    ids = [ctx.uid("cust") for i in range(12)]
    order = ctx.uid("order")
    ctx.defer(ctx.log, ids[1])
    ctx.defer(delete_all, "/customers/" + ids[0], refs = {"order": [order]})
    expect(1, "one").to_equal(1)
`,
	})
	res := run(t, root)
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	events := readEvents(t, res.RunDir)
	var minted []string
	var registered []int64
	var failed int64
	for _, e := range events {
		switch e.Type {
		case evidence.UID:
			minted = append(minted, e.Payload.(*evidence.UIDData).UID)
		case evidence.DeferRegistered:
			registered = append(registered, e.Seq)
		case evidence.CleanupFinished:
			if e.Payload.(*evidence.CleanupFinishedData).Outcome == evidence.CleanupFailed {
				failed = e.Seq
			}
		}
	}
	// minted[0] is cust-…-1; cust-…-11 and cust-…-12 begin with it but are
	// not in the args.
	wantLeftovers := []string{minted[0], minted[12]}

	var findings []*evidence.FindingData
	for _, e := range events {
		if e.Type == evidence.Finding {
			if e.Flow != "flow" {
				t.Errorf("finding flow = %q, want flow", e.Flow)
			}
			findings = append(findings, e.Payload.(*evidence.FindingData))
		}
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one", findings)
	}
	f := findings[0]
	if f.Defer != registered[1] || f.Cleanup != failed || f.Outcome != evidence.CleanupFailed {
		t.Errorf("finding cites e%d/e%d (%s), want e%d/e%d (cleanup_failed)", f.Defer, f.Cleanup, f.Outcome, registered[1], failed)
	}
	if !reflect.DeepEqual(f.Leftovers, wantLeftovers) {
		t.Errorf("leftovers = %q, want %q", f.Leftovers, wantLeftovers)
	}
	if !strings.Contains(f.Message, "delete_all") || !strings.Contains(f.Message, "HTTP 500") {
		t.Errorf("message = %q, want it to name the cleanup and why it failed", f.Message)
	}

	want := []assay.Finding{{Flow: "flow", Message: f.Message, Defer: f.Defer, Cleanup: f.Cleanup, Leftovers: wantLeftovers}}
	if !reflect.DeepEqual(res.Findings, want) {
		t.Errorf("RunResult.Findings = %+v\nwant %+v", res.Findings, want)
	}
}

func TestCleanupsThatSucceedLeaveNoFindings(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/flow.star": `"""Everything is undone."""

def verify(ctx):
    ctx.step("Create")
    ctx.defer(ctx.log, ctx.uid("cust"))
`,
	})
	res := run(t, root)
	if len(res.Findings) != 0 {
		t.Errorf("findings = %+v, want none", res.Findings)
	}
}

func TestMisusingDeferIsAnAuthorError(t *testing.T) {
	for name, call := range map[string]string{
		"no function":  `ctx.defer()`,
		"not callable": `ctx.defer("delete")`,
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := runFlow(t, `"""Misuses ctx.defer."""

def verify(ctx):
    ctx.step("Create")
    `+call+`
`)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Errorf("verdict = %q/%q (%s), want error/author", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestCleanupCannotRegisterCleanups(t *testing.T) {
	v, events := runFlow(t, `"""A cleanup tries to defer more work."""

def undo(ctx):
    ctx.defer(ctx.log, "later")

def verify(ctx):
    ctx.step("Create")
    ctx.defer(undo, ctx)
`)
	if v.Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	for _, e := range events {
		if e.Type == evidence.CleanupFinished {
			d := e.Payload.(*evidence.CleanupFinishedData)
			if d.Outcome != evidence.CleanupFailed || !strings.Contains(d.Error, "cannot register cleanups") {
				t.Errorf("cleanup_finished = %+v, want cleanup_failed saying a cleanup cannot register cleanups", d)
			}
		}
	}
}
