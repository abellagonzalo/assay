package assay_test

import (
	"bufio"
	"bytes"
	"encoding/json"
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
    shell.run("head -c 70000 /dev/zero | tr '\\0' x")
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
