package assay_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// customerHelper is a helper whose create_customer defers its own undo.
const customerHelper = `"""Creates and removes customers."""

def create_customer(ctx, name):
    """Creates a customer and defers its removal."""
    ctx.log("create " + name)
    ctx.defer(remove_customer, ctx, name)
    return name

def remove_customer(ctx, name):
    """Removes a customer."""
    ctx.log("remove " + name)
`

// helperProject is a project with one flow, flows/f.star, and the helper
// files given by name under helpers/.
func helperProject(t *testing.T, flowSrc string, helpers map[string]string) string {
	t.Helper()
	files := map[string]string{"config.yaml": minimalConfig, "flows/f.star": flowSrc}
	for name, src := range helpers {
		files["helpers/"+name] = src
	}
	return project(t, files)
}

// logs gives the messages of the log events, in order.
func logs(events []evidence.Event) []string {
	var out []string
	for _, e := range events {
		if e.Type == evidence.Log {
			out = append(out, e.Payload.(*evidence.LogData).Message)
		}
	}
	return out
}

func TestAHelperThatDefersItsUndoRunsItInLIFOOrderWithTheFlowsDefers(t *testing.T) {
	root := helperProject(t, `"""Uses a helper."""

load("@helpers/customer.star", "create_customer")

def undo(ctx, what):
    ctx.log("undo " + what)

def setup(ctx):
    ctx.defer(undo, ctx, "first")
    return create_customer(ctx, "c1")

def verify(ctx, data):
    ctx.step("Use it")
    ctx.defer(undo, ctx, "last")
    expect(data, "customer").to_equal("c1")
`, map[string]string{"customer.star": customerHelper})
	res := run(t, root)
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	want := []string{"create c1", "undo last", "remove c1", "undo first"}
	if got := logs(readEvents(t, res.RunDir)); !reflect.DeepEqual(got, want) {
		t.Errorf("logs = %q, want %q", got, want)
	}
}

func TestALoadTargetThatIsNotAHelperIsACodedProblem(t *testing.T) {
	cases := map[string]struct{ target, code string }{
		"parent directory": {"@helpers/../x.star", "helper_path"},
		"nested parent":    {"@helpers/a/../../x.star", "helper_path"},
		"absolute":         {"/etc/x.star", "helper_path"},
		"absolute helper":  {"@helpers//etc/x.star", "helper_path"},
		"relative":         {"x.star", "helper_path"},
		"not a star file":  {"@helpers/x.txt", "helper_path"},
		"missing":          {"@helpers/nope.star", "helper_missing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, helperProject(t, `"""Loads a bad target."""

load("`+tc.target+`", "x")

def verify(ctx):
    ctx.step("x")
`, map[string]string{"x.txt": "x"}))
			var found []assay.Problem
			for _, p := range problems {
				if p.Code == tc.code {
					found = append(found, p)
				}
			}
			if len(found) != 1 || found[0].File != flowFile || found[0].Line != 3 || found[0].Severity != assay.SeverityError {
				t.Fatalf("problems = %v, want one error %s at %s:3", problems, tc.code, flowFile)
			}
			if !problems.Blocking() {
				t.Error("Blocking() = false, want true")
			}
		})
	}
}

func TestALoadedNameTheHelperDoesNotDefineIsAProblem(t *testing.T) {
	problems := check(t, helperProject(t, `"""Loads a missing name."""

load("@helpers/customer.star", "create_customer", "delete_customer", "_private")

def verify(ctx):
    ctx.step("x")
`, map[string]string{"customer.star": customerHelper + "\ndef _private():\n    pass\n"}))
	var names []string
	for _, p := range problems {
		if p.Code == "helper_name" {
			names = append(names, p.Message)
		}
	}
	if len(names) != 2 || !strings.Contains(names[0], "delete_customer") || !strings.Contains(names[1], "_private") {
		t.Fatalf("problems = %v, want helper_name for delete_customer and _private", problems)
	}
}

func TestCtxStepInAHelperIsAnAuthorError(t *testing.T) {
	root := helperProject(t, `"""Steps in a helper."""

load("@helpers/stepper.star", "go")

def verify(ctx):
    ctx.step("From the flow")
    go(ctx)
`, map[string]string{"stepper.star": `"""Opens a step."""

def go(ctx):
    """Opens a step, which a helper must not."""
    ctx.step("From the helper")
`})
	v := run(t, root).Flows[0]
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "helper") {
		t.Errorf("verdict = %q/%q (%s), want error/author naming the helper", v.Verdict, v.Kind, v.Reason)
	}
}

func TestAPublicHelperNeedsADocstringAndAPrivateOneDoesNot(t *testing.T) {
	problems := check(t, helperProject(t, `"""Loads a helper."""

load("@helpers/h.star", "ok")

def verify(ctx):
    ctx.step("x")
`, map[string]string{"h.star": `"""A helper module."""

def ok(ctx):
    """Documented."""
    _hidden(ctx)

def _hidden(ctx):
    pass

def bare(ctx):
    pass
`}))
	p := wantProblem(t, problems, "helper_docstring", ".assay/helpers/h.star", 10, 5)
	if !strings.Contains(p.Message, "bare") {
		t.Errorf("message = %q, want it to name bare", p.Message)
	}
	if len(problems) != 1 {
		t.Errorf("problems = %v, want only the one", problems)
	}
}

func TestAHelperIsCheckedLikeAFlow(t *testing.T) {
	problems := check(t, helperProject(t, `"""Loads a helper."""

load("@helpers/h.star", "ok")

def verify(ctx):
    ctx.step("x")
`, map[string]string{"h.star": `"""A helper module."""

def ok(ctx):
    """Documented."""
    while True:
        pass
`}))
	wantProblem(t, problems, "dialect_while", ".assay/helpers/h.star", 5, 5)
}

func TestHelperHashesAreRecordedInRunStarted(t *testing.T) {
	root := helperProject(t, `"""Uses a helper."""

load("@helpers/customer.star", "create_customer")

def verify(ctx):
    ctx.step("Use it")
    create_customer(ctx, "c1")
`, map[string]string{"customer.star": customerHelper, "unused.star": `"""Unused."""`})
	res := run(t, root)
	started := readEvents(t, res.RunDir)[0].Payload.(*evidence.RunStartedData)
	files := map[string]string{}
	for _, s := range started.Sources {
		files[s.File] = s.SHA256
	}
	if len(files["helpers/customer.star"]) != 64 {
		t.Errorf("sources = %v, want a sha256 for the loaded helper", started.Sources)
	}
	if _, ok := files["helpers/unused.star"]; ok {
		t.Errorf("sources = %v, want no helper that no flow loads", started.Sources)
	}
	if len(files["flows/f.star"]) != 64 {
		t.Errorf("sources = %v, want the flow too", started.Sources)
	}
}

func TestALoadedHelperModuleIsFrozen(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"helpers/shared.star": `"""Shared state."""

ITEMS = [1]

def items(ctx):
    """Gives the shared list."""
    return ITEMS
`,
		"flows/a.star": `"""First."""

load("@helpers/shared.star", "items")

def verify(ctx):
    ctx.step("Mutate")
    items(ctx).append(2)
`,
		"flows/b.star": `"""Second."""

load("@helpers/shared.star", "items")

def verify(ctx):
    ctx.step("Read")
    expect(len(items(ctx)), "length").to_equal(1)
`,
	})
	res := run(t, root)
	if a := res.Flows[0]; a.Verdict != assay.VerdictError || a.Kind != assay.KindAuthor {
		t.Errorf("a = %q/%q (%s), want error/author for mutating a frozen list", a.Verdict, a.Kind, a.Reason)
	}
	if b := res.Flows[1]; b.Verdict != assay.VerdictPass {
		t.Errorf("b = %q (%s), want pass", b.Verdict, b.Reason)
	}
}

func TestHelpersMayLoadHelpers(t *testing.T) {
	root := helperProject(t, `"""Uses a nested helper."""

load("@helpers/outer.star", "outer")

def verify(ctx):
    ctx.step("Go")
    expect(outer(ctx), "value").to_equal("inner!")
`, map[string]string{
		"outer.star": `"""Outer."""

load("@helpers/inner.star", "inner")

def outer(ctx):
    """Calls inner."""
    return inner(ctx) + "!"
`,
		"inner.star": `"""Inner."""

def inner(ctx):
    """Gives a value."""
    return "inner"
`})
	res := run(t, root)
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	started := readEvents(t, res.RunDir)[0].Payload.(*evidence.RunStartedData)
	if len(started.Sources) != 3 {
		t.Errorf("sources = %v, want the flow and both helpers", started.Sources)
	}
}

func TestHelpersThatLoadEachOtherAreAProblem(t *testing.T) {
	problems := check(t, helperProject(t, `"""Loads a cycle."""

load("@helpers/a.star", "a")

def verify(ctx):
    ctx.step("x")
`, map[string]string{
		"a.star": "\"\"\"A.\"\"\"\n\nload(\"@helpers/b.star\", \"b\")\n\ndef a():\n    \"\"\"A.\"\"\"\n    return b()\n",
		"b.star": "\"\"\"B.\"\"\"\n\nload(\"@helpers/a.star\", \"a\")\n\ndef b():\n    \"\"\"B.\"\"\"\n    return a()\n",
	}))
	var found bool
	for _, p := range problems {
		found = found || p.Code == "helper_cycle"
	}
	if !found {
		t.Fatalf("problems = %v, want helper_cycle", problems)
	}
}

func TestASurfacePassedToAHelperIsChecked(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig, "flows/f.star": `"""Uses a helper."""

load("@helpers/h.star", "fetch", wiper = "wipe")

def verify(ctx, api, db):
    ctx.step("s")
    fetch(api, "/")
    fetch(client = api, path = "/x")
    ctx.defer(wiper, db)
`, "helpers/h.star": `"""Reaches surfaces."""

def fetch(client, path):
    """Fetches path."""
    return client.gett(path)

def wipe(d):
    """Wipes the table."""
    d.execute("DELETE FROM t")
`})
	wantProblem(t, check(t, root), "unknown_primitive", ".assay/helpers/h.star", 5, 19)
	wantProblem(t, checkEnv(t, root, "local"), "primitive_unavailable", ".assay/helpers/h.star", 9, 7)
}

func TestHelpersWhoseCallsAreNotAllKnownAreNotChecked(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": shellConfig, "flows/f.star": `"""Uses helpers the check cannot follow."""

load("@helpers/h.star", "mixed", "as_value", "called_inside", "loaded_elsewhere")
load("@helpers/other.star", "other")

FNS = [as_value]

def verify(ctx, api, shell):
    ctx.step("s")
    mixed(api)
    mixed(shell)
    as_value(api)
    called_inside(api)
    loaded_elsewhere(api)
`, "helpers/h.star": `"""Helpers called where the flow cannot see."""

def mixed(x):
    """Takes anything."""
    return x.anything

def as_value(x):
    """Takes anything."""
    return x.anything

def called_inside(x):
    """Takes anything."""
    return x.anything

def wrapper():
    """Calls called_inside itself."""
    return called_inside(struct(anything = 1))

def loaded_elsewhere(x):
    """Takes anything."""
    return x.anything
`, "helpers/other.star": `"""Loads a helper."""

load("@helpers/h.star", "loaded_elsewhere")

def other():
    """Calls loaded_elsewhere."""
    return loaded_elsewhere(struct(anything = 1))
`})
	if problems := check(t, root); len(problems) != 0 {
		t.Fatalf("problems = %v, want none", problems)
	}
}

// loggingHelper is a helper whose hello logs that it ran.
const loggingHelper = `"""Says hello."""

def hello(ctx):
    """Logs hello."""
    ctx.log("helper ran")
`

// helloFlow loads hello from target and calls it.
func helloFlow(target string) string {
	return `"""Uses a helper."""

load("` + target + `", "hello")

def verify(ctx):
    ctx.step("x")
    hello(ctx)
`
}

func TestAHelperSymlinkedFromOutsideHelpersIsAProblemAndNeverRuns(t *testing.T) {
	cases := map[string]struct {
		link, module string
		// dir links the directory that holds the outside helper, not the file.
		dir bool
	}{
		"file":      {"helpers/hello.star", "@helpers/hello.star", false},
		"directory": {"helpers/dir", "@helpers/dir/hello.star", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target := outsideFile(t, "hello.star", loggingHelper)
			if tc.dir {
				target = filepath.Dir(target)
			}
			root := helperProject(t, helloFlow(tc.module), nil)
			symlink(t, root, tc.link, target)

			p := wantProblem(t, check(t, root), "helper_path", flowFile, 3, 6)
			if !strings.Contains(p.Message, "symlink") {
				t.Errorf("message %q, want it to name the symlink", p.Message)
			}
			res := run(t, root)
			if v := res.Flows[0]; v.Verdict == assay.VerdictPass {
				t.Errorf("verdict = pass, want the flow not to run")
			}
			if got := logs(readEvents(t, res.RunDir)); len(got) != 0 {
				t.Errorf("logs = %q, want the helper never to run", got)
			}
		})
	}
}

func TestAHelperSymlinkThatStaysInHelpersLoads(t *testing.T) {
	root := helperProject(t, helloFlow("@helpers/latest.star"), map[string]string{"v2/hello.star": loggingHelper})
	symlink(t, root, "helpers/latest.star", "v2/hello.star")

	for _, p := range check(t, root) {
		if strings.HasPrefix(p.Code, "helper_") {
			t.Errorf("problem %s, want no helper problem", at(p))
		}
	}
	res := run(t, root)
	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	if got := logs(readEvents(t, res.RunDir)); !reflect.DeepEqual(got, []string{"helper ran"}) {
		t.Errorf("logs = %q, want the helper to run", got)
	}
}

func TestADanglingHelperSymlinkIsMissing(t *testing.T) {
	root := helperProject(t, helloFlow("@helpers/hello.star"), nil)
	symlink(t, root, "helpers/hello.star", filepath.Join(t.TempDir(), "nope.star"))

	wantProblem(t, check(t, root), "helper_missing", flowFile, 3, 6)
}
