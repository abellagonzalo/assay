package evidence

import (
	_ "embed"
	"slices"
)

//go:embed schema.json
var schema []byte

// Schema gives the JSON Schema (draft 2020-12) every event of format
// SchemaVersion validates against, one events.jsonl line at a time.
// Adding event types or fields keeps the version; removing or renaming
// any bumps it.
func Schema() []byte { return slices.Clone(schema) }
