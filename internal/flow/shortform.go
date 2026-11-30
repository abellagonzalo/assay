package flow

import "go.starlark.net/starlark"

// maxShort is how many characters of a value its short form keeps.
const maxShort = 200

// shortForm gives a value as the engine quotes it in messages (expectation
// failures, poll values): its Starlark form, without a result object's
// Verbose fields (such as an HTTP response's headers and raw body), cut to
// maxShort characters. The whole value is in the event's own fields.
func shortForm(v starlark.Value) string {
	s := v.String()
	if o, ok := v.(*objectValue); ok {
		s = o.v.Object.Name + "(" + starlarkFields(o.v, true) + ")"
	}
	return cut(s)
}

// cut gives s cut to maxShort characters, marked with "…" when it was.
func cut(s string) string {
	if r := []rune(s); len(r) > maxShort {
		return string(r[:maxShort]) + "…"
	}
	return s
}
