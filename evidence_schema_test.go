package assay_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// everyEventFlow exercises every built-in surface and every kind of event
// a flow can record.
const everyEventFlow = `"""Exercises every kind of event."""

def undo(id):
    fail("cannot delete " + id)

def forget(*ids):
    pass

def setup(ctx, db):
    db.execute("CREATE TABLE t (id int)")
    ctx.defer(undo, ctx.uid("cust"))
    ctx.defer(forget, *list(range(20000)))
    return {"n": 1}

def verify(ctx, shell, api, db, data):
    ctx.log("starting", data = {"n": data["n"], "rows": list(range(20000))})
    ctx.now()
    ctx.random.int(1, 6)
    out = shell.run("head -c 70000 /dev/zero | tr '\\0' x")
    expect(out.exit_code, "exit code").to_equal(0)
    api.get("/bin")
    db.query("SELECT 1 AS one")
    poll(lambda: 1, until = lambda n: n == 1, timeout = "1s", interval = "10ms")
    ctx.step("Last")
    expect(1, "one").to_equal(2)
    ctx.step("Never")
`

func TestEveryEventValidatesAgainstTheEmbeddedSchema(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{0xff, 0x00, 0xfe})
	}))
	defer srv.Close()
	full := project(t, map[string]string{"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
  api: { type: http }
  db: { type: sql }
environments:
  local:
    shell: {}
    api: { base_url: "` + srv.URL + `" }
    db: { dsn: "` + postgresDB(t, "") + `", read_only: false }
`, "flows/every.star": everyEventFlow})
	broken := project(t, map[string]string{"config.yaml": `version: 1
secrets: { tok: "${env:ASSAY_TEST_NEVER_SET}" }
`, "flows/s.star": "\"\"\"Reads a secret.\"\"\"\n\ndef verify(ctx):\n    ctx.step(\"s\")\n    ctx.secret(\"tok\")\n"})

	var schemaDoc any
	if err := json.Unmarshal(evidence.Schema(), &schemaDoc); err != nil {
		t.Fatalf("the embedded schema is not JSON: %v", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("events.json", schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("events.json")
	if err != nil {
		t.Fatalf("the embedded schema does not compile: %v", err)
	}

	seen := map[string]bool{}
	for _, root := range []string{full, broken} {
		res := runWith(t, root, assay.RunOptions{})
		if root == full && res.Outcome != assay.OutcomeCompleted {
			t.Fatalf("outcome = %s, problems %v", res.Outcome, res.Problems)
		}
		f, err := os.Open(filepath.Join(res.RunDir, evidence.EventsFile))
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if err := checkUniqueMemberNames(sc.Bytes()); err != nil {
				t.Errorf("event is not strict JSON: %s\n%v", sc.Bytes(), err)
			}
			v, err := jsonschema.UnmarshalJSON(bytes.NewReader(sc.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(v); err != nil {
				t.Errorf("event does not validate: %s\n%v", sc.Bytes(), err)
			}
			seen[v.(map[string]any)["type"].(string)] = true
		}
		f.Close()
	}

	// The schema names the closed set of event types; the runs above
	// record each of them.
	types := schemaDoc.(map[string]any)["properties"].(map[string]any)["type"].(map[string]any)["enum"].([]any)
	var want []string
	for _, ty := range types {
		want = append(want, ty.(string))
	}
	slices.Sort(want)
	if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, want) {
		t.Errorf("the runs recorded event types %q, want every type the schema names, %q", got, want)
	}
}

// checkUniqueMemberNames reports the first object in a JSON document that names a
// member twice, which strict readers such as encoding/json/v2 reject.
func checkUniqueMemberNames(doc []byte) error {
	dec := json.NewDecoder(bytes.NewReader(doc))
	var value func() error
	value = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				name, err := dec.Token()
				if err != nil {
					return err
				}
				if seen[name.(string)] {
					return fmt.Errorf("duplicate object member name %q", name)
				}
				seen[name.(string)] = true
				if err := value(); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case json.Delim('['):
			for dec.More() {
				if err := value(); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		return nil
	}
	return value()
}

// The schema test above checks every event type, but needs postgres; this
// one checks poll_attempt, whose envelope and payload once both wrote
// "attempt", wherever the tests run.
func TestPollAttemptEventsNameEachMemberOnce(t *testing.T) {
	_, events, runDir := runFlowDir(t, `"""A value becomes ready on the second attempt."""

def verify(ctx):
    ctx.step("Wait")
    seen = []
    poll(lambda: seen.append(1) or len(seen), until = lambda n: n == 2, interval = "1ms")
`)
	data, err := os.ReadFile(filepath.Join(runDir, evidence.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		if err := checkUniqueMemberNames(line); err != nil {
			t.Errorf("%v in %s", err, line)
		}
	}
	if attempts := len(slices.DeleteFunc(events, func(e evidence.Event) bool { return e.Type != evidence.PollAttempt })); attempts != 2 {
		t.Errorf("poll_attempt events = %d, want 2", attempts)
	}
}

// The schema test above needs postgres; this one checks, wherever the
// tests run, that expect events validate with and without the producing
// call they cite. Only a failed expectation cites one: a passed expect on
// a call's result cites none.
func TestExpectEventsValidateAndOnlyFailedOnesCiteTheirProducingCall(t *testing.T) {
	var schemaDoc any
	if err := json.Unmarshal(evidence.Schema(), &schemaDoc); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("events.json", schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("events.json")
	if err != nil {
		t.Fatal(err)
	}
	res := run(t, project(t, map[string]string{"config.yaml": terminalConfig, "flows/greet.star": `"""Greets."""

def verify(ctx, shell):
    ctx.step("Say hi")
    res = shell.run(["echo", "hi"])
    expect(res.stdout, "greeting").to_equal("hi\n")
    expect(res.stdout, "farewell").to_equal("bye\n")
`, "flows/literal.star": `"""Judges a literal."""

def verify(ctx, shell):
    ctx.step("Judge")
    expect("hello", "literal").to_equal("bye")
`}))
	data, err := os.ReadFile(filepath.Join(res.RunDir, evidence.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	type key struct{ ok, cited bool }
	got := map[key]int{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
		if err != nil {
			t.Fatal(err)
		}
		e := v.(map[string]any)
		if e["type"] != "expect" {
			continue
		}
		_, cited := e["call"]
		got[key{e["ok"] == true, cited}]++
		if err := schema.Validate(v); err != nil {
			t.Errorf("event does not validate: %s\n%v", line, err)
		}
	}
	want := map[key]int{{ok: true}: 1, {ok: false, cited: true}: 1, {ok: false}: 1}
	if !maps.Equal(got, want) {
		t.Errorf("expect events by (ok, cites a call) = %v, want %v", got, want)
	}
}
