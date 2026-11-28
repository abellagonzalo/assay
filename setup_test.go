package assay_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// runFlow runs a project holding only the given flow and returns its
// verdict and the run's events.
func runFlow(t *testing.T, src string) (assay.FlowVerdict, []evidence.Event) {
	t.Helper()
	root := project(t, map[string]string{
		"config.yaml":     minimalConfig,
		"flows/flow.star": src,
	})
	res := run(t, root)
	if len(res.Flows) != 1 {
		t.Fatalf("flows = %+v", res.Flows)
	}
	return res.Flows[0], readEvents(t, res.RunDir)
}

func TestSetupReturnValueArrivesInVerifyAsData(t *testing.T) {
	cases := map[string]string{
		"scalar": `"""Setup hands verify a scalar."""

def setup(ctx):
    return "c-42"

def verify(ctx, data):
    ctx.step("Data arrived")
    expect(data, "data").to_equal("c-42")
`,
		"struct": `"""Setup hands verify several items."""

def setup(ctx):
    return struct(id = "c-42", country = "FR")

def verify(ctx, data):
    ctx.step("Data arrived")
    expect(data.id, "id").to_equal("c-42")
    expect(data.country, "country").to_equal("FR")
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			v, _ := runFlow(t, src)
			if v.Verdict != assay.VerdictPass {
				t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
			}
		})
	}
}

func TestSetupAndVerifyEachRecordTheirPhase(t *testing.T) {
	_, events := runFlow(t, `"""Both phases are recorded."""

def setup(ctx):
    ctx.log("preparing")
    return 1

def verify(ctx, data):
    ctx.step("Check")
    expect(data, "data").to_equal(1)
`)

	type phaseEvent struct {
		typ   evidence.Type
		phase string
	}
	var got []phaseEvent
	for _, e := range events {
		switch e.Type {
		case evidence.PhaseStarted, evidence.PhaseFinished, evidence.Log:
			got = append(got, phaseEvent{e.Type, e.Phase})
		}
	}
	want := []phaseEvent{
		{evidence.PhaseStarted, "setup"},
		{evidence.Log, "setup"},
		{evidence.PhaseFinished, "setup"},
		{evidence.PhaseStarted, "verify"},
		{evidence.PhaseFinished, "verify"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("phase events = %v, want %v", got, want)
	}
}

func TestFailureInSetupIsAnErrorAndInVerifyAFail(t *testing.T) {
	cases := map[string]string{
		"expectation":      `expect(1, "count").to_equal(2)`,
		"protocol failure": `shell.run(["sh", "-c", "exit 3"])`,
	}
	for name, failure := range cases {
		t.Run(name+" in setup", func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": terminalConfig,
				"flows/flow.star": `"""A failure while preparing data."""

def setup(ctx, shell):
    ` + failure + `

def verify(ctx):
    ctx.step("Never judged")
    expect(1, "one").to_equal(1)
`,
			})
			res := run(t, root)
			v := res.Flows[0]
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment {
				t.Errorf("verdict %q kind %q (%s), want error/environment", v.Verdict, v.Kind, v.Reason)
			}
			for _, e := range readEvents(t, res.RunDir) {
				if e.Phase == "verify" {
					t.Errorf("verify ran after setup failed: %s (seq %d)", e.Type, e.Seq)
				}
				if ff, ok := e.Payload.(*evidence.FlowFinishedData); ok && (ff.Verdict != v.Verdict || ff.Kind != v.Kind) {
					t.Errorf("flow_finished = %+v, want %q/%q", ff, v.Verdict, v.Kind)
				}
			}
		})
		t.Run(name+" in verify", func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml": terminalConfig,
				"flows/flow.star": `"""A failure while judging the system."""

def setup(ctx):
    return None

def verify(ctx, shell):
    ctx.step("Judged")
    ` + failure + `
`,
			})
			v := run(t, root).Flows[0]
			if v.Verdict != assay.VerdictFail || v.Kind != "" {
				t.Errorf("verdict %q kind %q (%s), want fail", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestStepInSetupIsAnAuthorError(t *testing.T) {
	v, _ := runFlow(t, `"""Setup has no steps."""

def setup(ctx):
    ctx.step("Create customer")
    return 1

def verify(ctx, data):
    ctx.step("Check")
    expect(data, "data").to_equal(1)
`)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "flows/flow.star:4") {
		t.Errorf("verdict %q kind %q (%s), want error/author citing flows/flow.star:4", v.Verdict, v.Kind, v.Reason)
	}
}

func TestFailIsAnEnvironmentError(t *testing.T) {
	cases := map[string]string{
		"setup": `"""fail() in setup means the flow cannot be judged."""

def setup(ctx):
    fail("no customer slots left")

def verify(ctx):
    ctx.step("Check")
`,
		"verify": `"""fail() in verify means the flow cannot be judged."""

def verify(ctx):
    ctx.step("Check")
    fail("no customer slots left")
`,
	}
	for phase, src := range cases {
		t.Run(phase, func(t *testing.T) {
			v, _ := runFlow(t, src)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "no customer slots left") {
				t.Errorf("verdict %q kind %q (%s), want error/environment with the message", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestStarlarkRuntimeErrorIsAnAuthorErrorWithItsLocation(t *testing.T) {
	cases := map[string]string{
		"setup": `"""A bad index while preparing data."""

def setup(ctx):
    items = []
    return items[3]

def verify(ctx, data):
    ctx.step("Check")
`,
		"verify": `"""A bad index while judging."""

def verify(ctx):
    items = []
    expect(items[3], "item").to_equal(1)
`,
	}
	for phase, src := range cases {
		t.Run(phase, func(t *testing.T) {
			v, _ := runFlow(t, src)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "flows/flow.star:5") {
				t.Errorf("verdict %q kind %q (%s), want error/author citing flows/flow.star:5", v.Verdict, v.Kind, v.Reason)
			}
		})
	}
}

func TestFlowWithoutSetupRunsVerifyOnly(t *testing.T) {
	v, events := runFlow(t, `"""No data to prepare."""

def verify(ctx):
    ctx.step("Check")
    expect(1, "one").to_equal(1)
`)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	for _, e := range events {
		if e.Phase == "setup" {
			t.Errorf("a setup phase was recorded: %s (seq %d)", e.Type, e.Seq)
		}
	}
}

func TestDataIsReservedForVerify(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/flow.star": `"""Setup cannot take data."""

def setup(ctx, data):
    return 1

def verify(ctx, data):
    ctx.step("Check")
`,
	})
	p, err := assay.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Run(context.Background(), assay.RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "flow.star:3") || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("Run error = %v, want one citing flow.star:3 and saying data is reserved", err)
	}
}

func TestStructDataIsRecordedByField(t *testing.T) {
	_, events := runFlow(t, `"""A struct logged as evidence."""

def setup(ctx):
    return struct(id = "c-42", tags = ["new"])

def verify(ctx, data):
    ctx.step("Check")
    ctx.log("customer", data = data)
`)
	for _, e := range events {
		if l, ok := e.Payload.(*evidence.LogData); ok {
			want := map[string]any{"id": "c-42", "tags": []any{"new"}}
			if !reflect.DeepEqual(l.Data, want) {
				t.Errorf("log data = %#v, want %#v", l.Data, want)
			}
			return
		}
	}
	t.Error("no log event")
}
