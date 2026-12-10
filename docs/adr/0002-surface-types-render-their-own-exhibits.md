# Surface types render their own exhibits

A report shows each call as an exhibit, and a call reads best the way its surface would show it: a console transcript for a terminal command, an HTTP message for a request, a table for an SQL query. Rendering lives in each surface package, behind an optional `Render` hook on a primitive (`surface.Primitive.Render`), not in `internal/report`. The hook gets the call as its evidence holds it (`surface.Recorded`: redacted, with artifacts read back) and gives the blocks of the body and short facts for the line above it. A primitive without a hook, or a hook that gives no blocks, falls back to its args and result as pretty-printed JSON, so a custom surface type gets a readable exhibit without writing one.

## Considered options

- **A central renderer that switches on the surface type** in `internal/report`: one place to read, but the report would have to know every built-in type's args and result shapes, and a custom surface type compiled into a team's own binary could never get anything but the fallback. Each new primitive would need a change far from its own package.
- **Leaving payloads as JSON**: nothing to maintain, and the report stays a pure dump of evidence, but a reviewer reads a nested `{"method": …, "headers": …}` object instead of the request, and SQL rows as arrays instead of a table.
- **A render hook per primitive** (chosen): the knowledge of what a call's evidence means stays with the code that recorded it, custom surface types use the same extension point as the built-ins, and the fallback keeps every call renderable.

## Consequences

- A hook renders only what the evidence holds; the report still adds nothing evidence does not have, and redaction has already happened before any hook sees a value.
- Hooks get numbers back from evidence as `float64` and a result object as a `surface.Value` whose fields are a map, so they must not assume the types a primitive returned at run time.
- Changing how a surface's calls look in reports is a change to that surface package and its render tests, plus the report golden files.
