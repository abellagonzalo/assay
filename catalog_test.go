package assay_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// catalogFixture is a project with every Catalog section populated, and
// values the Catalog must never show.
func catalogFixture() map[string]string {
	return map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http, description: "The orders API." }
  db: { type: sql }
  shell: { type: terminal }
secrets:
  api_token: { description: "Bearer token for the orders API." }
  plain_secret: "${env:CATALOG_TEST_UNSET}"
environments:
  local:
    api: { base_url: "https://orders.internal.example.com/v1" }
    db: { dsn: "postgres://app:hunter2hunter2@db.internal.example.com:5432/orders" }
    secrets:
      api_token: "tok-live-0123456789"
  staging:
    api: { base_url: "https://staging.example.com" }
    shell: {}
`,
		"helpers/customers.star": `"""Customer helpers."""

def create_customer(ctx, api, name, vip = False):
    """Creates a customer and returns its id.

    The name is made unique with ctx.uid.
    """
    return api.post("/customers", json = {"name": name}).json["id"]

def _private(ctx):
    """Not offered."""
    return 1
`,
		"helpers/sub/orders.star": `def place_order(ctx, api, customer_id,
                sku = "A-1"):
    """Places an order."""
    return customer_id
`,
		"resources/invoices/inv.pdf": "%PDF-1.4",
		"resources/empty.txt":        "",
		"flows/f.star":               "\"\"\"A flow.\"\"\"\n\ndef verify(ctx):\n    pass\n",
	}
}

func openProject(t *testing.T, root string) *assay.Project {
	t.Helper()
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return p
}

func TestTheCatalogMatchesItsGoldenFile(t *testing.T) {
	p := openProject(t, project(t, catalogFixture()))

	got, err := p.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}

	golden := filepath.Join("testdata", "catalog", "CATALOG.golden.md")
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run the test with -update to write it)", err)
	}
	if string(got) != string(want) {
		t.Errorf("catalog differs from %s (run with -update and review the diff):\n%s", golden, got)
	}
}

func TestTheCatalogNamesNoUrlDsnOrSecretValue(t *testing.T) {
	p := openProject(t, project(t, catalogFixture()))

	got, err := p.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}

	for _, leak := range []string{"internal.example.com", "staging.example.com", "hunter2", "postgres://", "https://", "tok-live"} {
		if strings.Contains(string(got), leak) {
			t.Errorf("catalog contains %q:\n%s", leak, got)
		}
	}
}

func TestTheCatalogIsTheSameWhenRegenerated(t *testing.T) {
	p := openProject(t, project(t, catalogFixture()))

	a, _ := p.Catalog()
	b, _ := p.Catalog()

	if string(a) != string(b) {
		t.Errorf("two renderings differ:\n%s\n---\n%s", a, b)
	}
}

func TestACatalogOfAProjectWithoutConfigContentSaysSoInsteadOfOmittingSections(t *testing.T) {
	p := openProject(t, project(t, map[string]string{"config.yaml": minimalConfig}))

	got, err := p.Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}

	for _, section := range []string{"## Surfaces", "## Environments", "## Secrets", "## Helpers", "## Resources"} {
		if !strings.Contains(string(got), section) {
			t.Errorf("catalog lacks %q:\n%s", section, got)
		}
	}
}

func TestACatalogCannotBeMadeFromABrokenConfig(t *testing.T) {
	p := openProject(t, project(t, map[string]string{"config.yaml": "version: [\n"}))

	if _, err := p.Catalog(); err == nil {
		t.Fatal("Catalog: want an error, got none")
	}
}

func TestWriteCatalogWritesTheFileAndStateSaysItIsFresh(t *testing.T) {
	root := project(t, catalogFixture())
	p := openProject(t, root)
	if state, _ := p.CatalogState(); state != assay.CatalogMissing {
		t.Fatalf("state before writing = %v, want missing", state)
	}

	if err := p.WriteCatalog(); err != nil {
		t.Fatalf("WriteCatalog: %v", err)
	}

	want, _ := p.Catalog()
	got, err := os.ReadFile(filepath.Join(root, ".assay", "CATALOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("file differs from the rendering:\n%s", got)
	}
	if state, err := p.CatalogState(); err != nil || state != assay.CatalogFresh {
		t.Errorf("state after writing = %v, %v, want fresh", state, err)
	}
}

func TestStateSaysStaleAfterAHelperIsAddedAndChecksWriteNothing(t *testing.T) {
	root := project(t, catalogFixture())
	p := openProject(t, root)
	if err := p.WriteCatalog(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".assay", "CATALOG.md")
	before, _ := os.ReadFile(path)
	newHelper := filepath.Join(root, ".assay", "helpers", "extra.star")
	if err := os.WriteFile(newHelper, []byte("def extra(ctx):\n    \"\"\"Extra.\"\"\"\n    return 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	state, err := p.CatalogState()

	if err != nil || state != assay.CatalogStale {
		t.Errorf("state = %v, %v, want stale", state, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("CatalogState changed the file")
	}
}

func TestPreflightWarnsOfAStaleCatalogAndTheRunProceeds(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  terminalConfig,
		"flows/f.star": "\"\"\"A flow.\"\"\"\n\ndef verify(ctx, shell):\n    ctx.step(\"x\")\n    shell.run(\"true\")\n",
		"CATALOG.md":   "# Catalog\n\nold\n",
	})
	p := openProject(t, root)

	res, err := p.Run(context.Background(), assay.RunOptions{})

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	events, _ := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl"))
	if !strings.Contains(string(events), `"code":"catalog_stale"`) || !strings.Contains(string(events), `"severity":"warning"`) {
		t.Errorf("events hold no catalog_stale warning:\n%s", events)
	}
}

func TestPreflightSaysNothingOfAFreshOrAbsentCatalog(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  terminalConfig,
		"flows/f.star": "\"\"\"A flow.\"\"\"\n\ndef verify(ctx, shell):\n    ctx.step(\"x\")\n    shell.run(\"true\")\n",
	})
	p := openProject(t, root)

	run := func() string {
		res, err := p.Run(context.Background(), assay.RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		events, _ := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl"))
		return string(events)
	}

	if events := run(); strings.Contains(events, "catalog_stale") {
		t.Errorf("absent Catalog warned:\n%s", events)
	}
	if err := p.WriteCatalog(); err != nil {
		t.Fatal(err)
	}
	if events := run(); strings.Contains(events, "catalog_stale") {
		t.Errorf("fresh Catalog warned:\n%s", events)
	}
}
