// Package redact keeps secrets out of evidence. A Redactor sits in front
// of every evidence write and replaces, in what is about to be written:
//
//   - every registered value, and its base64 (anywhere in a longer
//     base64 text, so also inside a Basic-auth credential), URL-encoded
//     and JSON-escaped forms, by [REDACTED:<label>];
//   - the value under every sensitive key (a header name, or a JSON or
//     form key) by [REDACTED], in maps and in text that holds JSON or form
//     data, and the value of every sensitive header in a `Name: value`
//     line of text. Under a sensitive key, every value in a list, map,
//     JSON array or JSON object is masked, however deep;
//   - the userinfo of every URL, by [REDACTED].
//
// Redaction is best-effort: a value nobody registered, or one too short to
// redact without mangling evidence, is not redacted.
package redact

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// MinLen is the length of the shortest value that is value-redacted.
// Shorter ones would match too much ordinary text.
const MinLen = 6

// Mask replaces the value under a sensitive key and a URL's userinfo.
const Mask = "[REDACTED]"

// DefaultHeaders are the header names that are always sensitive.
var DefaultHeaders = []string{
	"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie",
	"X-Api-Key", "X-Auth-Token", "X-Csrf-Token", "X-Amz-Security-Token",
}

// DefaultKeys are the JSON and form keys that are always sensitive.
var DefaultKeys = []string{
	"password", "passwd", "pwd", "secret", "client_secret", "token",
	"access_token", "refresh_token", "id_token", "api_key", "apikey",
	"private_key", "authorization",
}

// Redactor redacts what is written as evidence. It is not safe for
// concurrent use; flows run sequentially.
type Redactor struct {
	keys map[string]bool // lowercased sensitive keys and header names
	// jsonText and formText match a sensitive key's value in JSON and in
	// form text, and lineText a sensitive header's value in a
	// `Name: value` line, as curl -v prints it or a server logs it.
	// jsonOpen matches a sensitive key in JSON text up to the bracket
	// that opens the array or object under it.
	jsonText, jsonOpen, formText, lineText *regexp.Regexp

	values []registered
	// forms are every form of every value, longest first, with the
	// index of the value it is a form of.
	forms  []form
	labels []string // labels in the order they were first registered
	counts map[string]int
}

type registered struct {
	value, label string
}

type form struct {
	text string
	of   int // the index in values of the value this is a form of
}

// New gives a Redactor that treats as sensitive the default header names
// and keys, and the given ones.
func New(headers, keys []string) *Redactor {
	r := &Redactor{keys: map[string]bool{}, counts: map[string]int{}}
	for _, k := range slices.Concat(DefaultHeaders, DefaultKeys, headers, keys) {
		if k != "" {
			r.keys[strings.ToLower(k)] = true
		}
	}
	all := alternation(slices.Collect(maps.Keys(r.keys)))
	jsonKey := `"(?:` + all + `)"\s*:\s*`
	r.jsonText = regexp.MustCompile(`(?i)(` + jsonKey + `)(?:"(?:[^"\\]|\\.)*"|-?[0-9][0-9.eE+-]*|true|false)`)
	r.jsonOpen = regexp.MustCompile(`(?i)` + jsonKey + `[\[{]`)
	r.formText = regexp.MustCompile(`(?i)((?:^|[?&;\s])(?:` + all + `)=)[^&;\s"']+`)
	hdrs := alternation(slices.Concat(DefaultHeaders, headers))
	r.lineText = regexp.MustCompile(`(?im)((?:^|[ \t])(?:` + hdrs + `)[ \t]*:[ \t]*)[^\s][^\r\n]*`)
	return r
}

// alternation gives a regexp alternation that matches any of names, in
// any case.
func alternation(names []string) string {
	var out []string
	for _, n := range names {
		if n = regexp.QuoteMeta(strings.ToLower(n)); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "|")
}

// Add registers value for redaction under label, which names it in the
// counts, and says whether it will be redacted: a value shorter than
// MinLen is not. A value registered already keeps its first label.
func (r *Redactor) Add(label, value string) bool {
	if r == nil || len(value) < MinLen {
		return false
	}
	if slices.ContainsFunc(r.values, func(v registered) bool { return v.value == value }) {
		return true
	}
	if !slices.Contains(r.labels, label) {
		r.labels = append(r.labels, label)
		r.counts[label] = 0
	}
	i := len(r.values)
	r.values = append(r.values, registered{value: value, label: label})
	for _, f := range forms(value) {
		r.forms = append(r.forms, form{text: f, of: i})
	}
	slices.SortStableFunc(r.forms, func(a, b form) int { return len(b.text) - len(a.text) })
	return true
}

// Counts gives how many times the values of each label were redacted, for
// every label registered.
func (r *Redactor) Counts() map[string]int {
	out := make(map[string]int, len(r.counts))
	for k, v := range r.counts {
		out[k] = v
	}
	return out
}

// forms gives value and the forms it takes once encoded, each once.
func forms(value string) []string {
	out := []string{value}
	add := func(f string) {
		if len(f) >= MinLen && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	add(url.QueryEscape(value))
	add(url.PathEscape(value))
	if b, err := json.Marshal(value); err == nil {
		add(string(b[1 : len(b)-1]))
	}
	var plain strings.Builder // JSON-escaped without HTML escaping
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if enc.Encode(value) == nil {
		s := strings.TrimSpace(plain.String())
		add(s[1 : len(s)-1])
	}
	for _, f := range base64Forms(value) {
		add(f)
		add(strings.NewReplacer("+", "-", "/", "_").Replace(f))
	}
	return out
}

// base64Forms gives the text value always encodes to in base64, at each
// of the three byte offsets it may start at in a longer text, such as the
// password of a Basic-auth credential: the characters whose bits come
// from value alone.
func base64Forms(value string) []string {
	var out []string
	for k := range 3 {
		data := append(make([]byte, k), value...)
		enc := base64.StdEncoding.EncodeToString(data)
		lo := (8*k + 5) / 6
		hi := 8 * (k + len(value)) / 6
		if hi-lo >= MinLen {
			out = append(out, enc[lo:hi])
		}
	}
	return out
}

// String gives s redacted: registered values, sensitive values in JSON,
// form text and header lines, and URL userinfo.
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	for _, f := range r.forms {
		if n := strings.Count(s, f.text); n > 0 {
			label := r.values[f.of].label
			s = strings.ReplaceAll(s, f.text, "[REDACTED:"+label+"]")
			r.counts[label] += n
		}
	}
	if strings.Contains(s, "\"") {
		s = r.jsonText.ReplaceAllString(s, `$1"`+Mask+`"`)
		s = r.jsonContainers(s)
	}
	if strings.Contains(s, ":") {
		s = r.lineText.ReplaceAllString(s, "${1}"+Mask)
	}
	if strings.Contains(s, "=") {
		s = r.formText.ReplaceAllString(s, "${1}"+Mask)
	}
	if strings.Contains(s, "@") {
		s = userinfo.ReplaceAllString(s, "${1}"+Mask+"@")
	}
	return s
}

// jsonContainers gives s with every value in each array and object under a
// sensitive key in JSON text masked. A regexp cannot match balanced
// brackets, so each one is scanned to the bracket that closes it, or to
// the end of s when nothing does, as in a cut-short text.
func (r *Redactor) jsonContainers(s string) string {
	locs := r.jsonOpen.FindAllStringIndex(s, -1)
	if locs == nil {
		return s
	}
	var b strings.Builder
	at := 0
	for _, loc := range locs {
		open := loc[1] - 1
		if open < at {
			continue // inside a container masked already
		}
		end := closing(s, open)
		b.WriteString(s[at:open])
		b.WriteString(maskJSON(s[open:end]))
		at = end
	}
	b.WriteString(s[at:])
	return b.String()
}

// closing gives the index just past the bracket that closes the one at
// open in s, or len(s) when none does. Brackets in strings do not count.
func closing(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = stringEnd(s, i) - 1
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// stringEnd gives the index just past the JSON string that starts at the
// quote at i in s, or len(s) when it is not closed.
func stringEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(s)
}

// maskJSON gives the JSON text of an array or object with every value in
// it, a string, number or bool, replaced by Mask. Keys and null are kept.
func maskJSON(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"':
			end := stringEnd(s, i)
			if rest := strings.TrimLeft(s[end:], " \t\r\n"); strings.HasPrefix(rest, ":") {
				b.WriteString(s[i:end]) // a key
			} else {
				b.WriteString(`"` + Mask + `"`)
			}
			i = end
		case strings.IndexByte("[]{},: \t\r\n", c) >= 0:
			b.WriteByte(c)
			i++
		default: // a number, true, false or null
			end := i
			for end < len(s) && strings.IndexByte("[]{},:\" \t\r\n", s[end]) < 0 {
				end++
			}
			if s[i:end] == "null" {
				b.WriteString("null")
			} else {
				b.WriteString(`"` + Mask + `"`)
			}
			i = end
		}
	}
	return b.String()
}

// reference matches a config string that is one ${source:arg} reference.
var reference = regexp.MustCompile(`^\$\{(?:env|cmd|file):[^{}]*\}$`)

// userinfo matches the userinfo of a URL.
var userinfo = regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^/?#@\s"']+@`)

// Sensitive says whether key is a sensitive key or header name.
func (r *Redactor) Sensitive(key string) bool { return r != nil && r.keys[strings.ToLower(key)] }

// Value gives a redacted copy of v, which it leaves as it was: every
// string in it is redacted, and the value under every sensitive map key
// is masked. Struct fields keep their types; unexported fields are copied
// as they are.
func (r *Redactor) Value(v any) any {
	if r == nil || v == nil {
		return nil
	}
	out := r.walk(reflect.ValueOf(v))
	return out.Interface()
}

func (r *Redactor) walk(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		if red := r.String(s); red != s {
			out := reflect.New(v.Type()).Elem()
			out.SetString(red)
			return out
		}
		return v
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		if v.Type().Elem().Kind() == reflect.Uint8 {
			b := v.Bytes()
			red := r.String(string(b))
			if red == string(b) {
				return v
			}
			out := reflect.New(v.Type()).Elem()
			out.SetBytes([]byte(red))
			return out
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(r.walk(v.Index(i)))
		}
		return out
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			out.Index(i).Set(r.walk(v.Index(i)))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			k, e := iter.Key(), iter.Value()
			if k.Kind() == reflect.String && r.Sensitive(k.String()) {
				if m, ok := r.mask(e); ok {
					out.SetMapIndex(k, m)
					continue
				}
			}
			out.SetMapIndex(r.walk(k), r.walk(e))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(r.walk(v.Elem()))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(r.walk(v.Elem()))
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			if f := out.Field(i); f.CanSet() {
				f.Set(r.walk(v.Field(i)))
			}
		}
		return out
	}
	return v
}

// mask gives what stands for e, the value under a sensitive key, and
// whether it can stand there. Text becomes Mask. So does a number or bool
// held where any type may stand. A list or a map, which may hold several
// values, has each value in it masked, and a map keeps its keys.
func (r *Redactor) mask(e reflect.Value) (reflect.Value, bool) {
	if e.Kind() == reflect.Interface && !e.IsNil() {
		// A number or bool cannot hold Mask, but a slot of any type can
		// hold Mask in its place.
		if numberOrBool(e.Elem().Kind()) && reflect.TypeOf(Mask).AssignableTo(e.Type()) {
			out := reflect.New(e.Type()).Elem()
			out.Set(reflect.ValueOf(Mask))
			return out, true
		}
		inner, ok := r.mask(e.Elem())
		if !ok {
			return e, false
		}
		out := reflect.New(e.Type()).Elem()
		out.Set(inner)
		return out, true
	}
	switch e.Kind() {
	case reflect.String:
		// A config string that is one reference holds where a value
		// comes from, never the value, which evidence records.
		if e.Len() == 0 || reference.MatchString(e.String()) {
			return e, true
		}
		out := reflect.New(e.Type()).Elem()
		out.SetString(Mask)
		return out, true
	case reflect.Slice:
		if e.Type().Elem().Kind() == reflect.Uint8 {
			if e.Len() == 0 {
				return e, true
			}
			out := reflect.New(e.Type()).Elem()
			out.SetBytes([]byte(Mask))
			return out, true
		}
		out := reflect.MakeSlice(e.Type(), e.Len(), e.Len())
		for i := range e.Len() {
			out.Index(i).Set(r.maskOrWalk(e.Index(i)))
		}
		return out, true
	case reflect.Map:
		if e.IsNil() {
			return e, true
		}
		out := reflect.MakeMapWithSize(e.Type(), e.Len())
		iter := e.MapRange()
		for iter.Next() {
			out.SetMapIndex(r.walk(iter.Key()), r.maskOrWalk(iter.Value()))
		}
		return out, true
	}
	return e, false
}

// maskOrWalk gives e masked, the value in a list or map under a sensitive
// key, or redacted when it cannot be masked.
func (r *Redactor) maskOrWalk(e reflect.Value) reflect.Value {
	if m, ok := r.mask(e); ok {
		return m
	}
	return r.walk(e)
}

// numberOrBool says whether k is the kind of a number or a bool.
func numberOrBool(k reflect.Kind) bool {
	switch k {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
