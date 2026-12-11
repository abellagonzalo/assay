// Package redact keeps secrets out of evidence. A Redactor sits in front
// of every evidence write and replaces, in what is about to be written:
//
//   - every registered value, and its base64 (anywhere in a longer
//     base64 text, so also inside a Basic-auth credential), URL-encoded
//     and JSON-escaped forms, by [REDACTED:<label>];
//   - the value under every sensitive key (a header name, or a JSON or
//     form key) by [REDACTED], in maps and in text that holds JSON or form
//     data, also JSON escaped inside a string however many times, and the
//     value of every sensitive header in a `Name: value` line of text, and
//     the rest of the line after an expectation's differing path that goes
//     through a sensitive key, also in JSON escaped inside a string, where
//     the line ends at the escaped newline or quote that ends it.
//     Under a sensitive key, every value in a list, map, JSON array or JSON
//     object is masked, however deep;
//   - the userinfo of every URL, by [REDACTED].
//
// Redaction is best-effort: a value nobody registered, or one too short to
// redact without mangling evidence, is not redacted.
package redact

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/bits"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
	matcher
	// lineText matches a sensitive header's value in a `Name: value` line,
	// as curl -v prints it or a server logs it.
	lineText *regexp.Regexp
	headers  []string // the header names New was given

	*registry // shared by every Redactor With gives
}

// matcher finds the value under a set of keys.
type matcher struct {
	keys map[string]bool // lowercased sensitive keys and header names
	// jsonKey matches a sensitive key in JSON text, escaped or not, up to
	// its value, with the backslashes before each of its quotes. formText
	// matches a sensitive key's value in form text.
	jsonKey, formText *regexp.Regexp
}

// registry holds the registered values and how often each label's were
// redacted.
type registry struct {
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
	r := build(headers, slices.Concat(DefaultKeys, keys))
	r.registry = &registry{counts: map[string]int{}}
	return r
}

// build gives a Redactor, with no registry, that treats as sensitive the
// default header names, and headers and keys.
func build(headers, keys []string) *Redactor {
	hdrs := alternation(slices.Concat(DefaultHeaders, headers))
	return &Redactor{
		matcher:  newMatcher(slices.Concat(DefaultHeaders, headers, keys)),
		lineText: regexp.MustCompile(`(?im)((?:^|[ \t])(?:` + hdrs + `)[ \t]*:[ \t]*)[^\s][^\r\n]*`),
		headers:  headers,
	}
}

func newMatcher(names []string) matcher {
	m := matcher{keys: map[string]bool{}}
	for _, k := range names {
		if k != "" {
			m.keys[strings.ToLower(k)] = true
		}
	}
	all := alternation(slices.Collect(maps.Keys(m.keys)))
	// Whitespace in escaped JSON is escaped too, as \n, \r or \t.
	space := `(?:\s|\\+[nrt])*`
	m.jsonKey = regexp.MustCompile(`(?i)(\\*)"(?:` + all + `)(\\*)"` + space + `:` + space)
	m.formText = regexp.MustCompile(`(?i)((?:^|[?&;\s"'])(?:` + all + `)=)(?:[^&;\s"'\\]|\\[^"'])+`)
	return m
}

// With gives a Redactor that also treats keys as sensitive, such as a
// call's redact= keys for the rest of its flow, or r itself when it
// treats every one of them as sensitive already. It shares r's
// registered values and counts: a value either registers is redacted by
// both. r is left as it was.
func (r *Redactor) With(keys []string) *Redactor {
	if r == nil || !slices.ContainsFunc(keys, func(k string) bool { return k != "" && !r.keys[strings.ToLower(k)] }) {
		return r
	}
	w := build(r.headers, slices.Concat(slices.Collect(maps.Keys(r.keys)), keys))
	w.registry = r.registry
	return w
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
	s = r.Keys(s)
	if strings.Contains(s, "@") {
		s = userinfo.ReplaceAllString(s, "${1}"+Mask+"@")
	}
	return s
}

// Keys gives s with the value under every sensitive key masked, in JSON
// and form text, in header lines and after differing paths, and nothing
// else redacted: no registered value is replaced or counted.
func (r *Redactor) Keys(s string) string {
	if r == nil || s == "" {
		return s
	}
	if strings.Contains(s, "\"") {
		s = r.jsonKeys(s)
	}
	if strings.Contains(s, ":") {
		s = r.lineText.ReplaceAllString(s, "${1}"+Mask)
	}
	if strings.Contains(s, "=") {
		s = r.formText.ReplaceAllString(s, "${1}"+Mask)
	}
	if strings.Contains(s, "$") {
		s = r.pathLines(s)
	}
	return s
}

// pathLines gives s with the rest of the line masked after every path
// that goes through a sensitive key, in any text, written as an
// expectation's differing paths show one, such as
// `$.items[0].pin: expected "x9z", got "a1b"`: a "$", then segments .key,
// ["key"], [n] or [?], then ": ". The value is replaced by Mask.
//
// A path starts where a line of text does, also in JSON escaped inside a
// string however many times: at the start of s, after whitespace, after a
// quote of any level (see jsonKeys) or after an escaped newline, CR or
// tab of any level (\n escaped once, \\n twice, …). Its level is that of
// what is right before it; at the start of s or after real whitespace it
// is 0.
//
// The value is masked to the end of the path's own line, whichever comes
// first of a real CR or LF, the end of s, and, when the path is in a
// string, an escaped newline or CR of its level or a lower one and a quote
// of its level or a lower one, which ends that string. What ends the line
// is kept. A path after a quote or an escape is in a string; one after
// real whitespace is in a string when an odd number of quotes of level 0
// come before it on its line. An odd quote earlier on that line, in text
// that holds no JSON, ends the mask too soon.
func (r *Redactor) pathLines(s string) string {
	var out strings.Builder
	i := 0
	for i < len(s) {
		j := strings.IndexByte(s[i:], '$')
		if j < 0 {
			break
		}
		j += i
		n, inString, ok := pathStart(s, j)
		if !ok {
			out.WriteString(s[i : j+1])
			i = j + 1
			continue
		}
		end, sensitive := r.path(s, j)
		if end < 0 || !sensitive {
			out.WriteString(s[i : j+1])
			i = j + 1
			continue
		}
		out.WriteString(s[i:end])
		out.WriteString(Mask)
		i = lineEnd(s, end, n, inString || quotesBefore(s, j)%2 == 1)
	}
	out.WriteString(s[i:])
	return out.String()
}

// pathStart says whether a path may start at the "$" at j in s, and gives
// its level and whether it follows a quote or an escape, and so is in a
// string.
func pathStart(s string, j int) (n int, inString, ok bool) {
	if j == 0 || strings.ContainsRune(" \t\r\n", rune(s[j-1])) {
		return 0, false, true
	}
	run := backslashesBefore(s, j-1)
	switch s[j-1] {
	case '"':
		return level(run), true, true
	case 'n', 'r', 't':
		if run > 0 {
			return escapeLevel(run), true, true
		}
	}
	return 0, false, false
}

// lineEnd gives where the line of a path of level n ends in s, from i on:
// see pathLines.
func lineEnd(s string, i, n int, inString bool) int {
	for ; i < len(s); i++ {
		switch s[i] {
		case '\r', '\n':
			return i
		case '\\', '"':
			if !inString {
				continue
			}
			end, lv, ok := quoteAt(s, i)
			switch {
			case ok && lv <= n:
				return i
			case ok:
				i = end - 1
			case end == len(s):
				return len(s)
			case s[end] == '\r' || s[end] == '\n':
				return end
			case (s[end] == 'n' || s[end] == 'r') && escapeLevel(end-i) <= n:
				return i
			default:
				i = end // the escaped character
			}
		}
	}
	return len(s)
}

// escapeLevel gives the level of an escaped character, such as \n, with
// run backslashes before its letter: one backslash more than a quote of
// that level has.
func escapeLevel(run int) int { return level(run - 1) }

// backslashesBefore gives how many backslashes come right before s[i].
func backslashesBefore(s string, i int) int {
	run := 0
	for i-run-1 >= 0 && s[i-run-1] == '\\' {
		run++
	}
	return run
}

// quotesBefore gives how many quotes of level 0 come before s[j] on its
// line: since the last real CR or LF.
func quotesBefore(s string, j int) int {
	count := 0
	for i := strings.LastIndexAny(s[:j], "\r\n") + 1; i < j; i++ {
		if s[i] == '"' && level(backslashesBefore(s, i)) == 0 {
			count++
		}
	}
	return count
}

// path parses the path that starts at s[start], a "$", and gives where
// the value after its ": " starts, or -1 when no path followed by ": "
// starts there, and whether one of its keys is sensitive.
func (r *Redactor) path(s string, start int) (int, bool) {
	sensitive := false
	i := start + 1
	for i < len(s) {
		switch s[i] {
		case '.':
			j := i + 1
			for j < len(s) && (s[j] == '_' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || j > i+1 && s[j] >= '0' && s[j] <= '9') {
				j++
			}
			if j == i+1 {
				return -1, false
			}
			sensitive = sensitive || r.keys[strings.ToLower(s[i+1:j])]
			i = j
			continue
		case '[':
			j := i + 1
			if j < len(s) && s[j] == '"' {
				// A quoted key, as Starlark shows it: escapes start with a
				// backslash.
				k := j + 1
				for k < len(s) && s[k] != '"' {
					if s[k] == '\\' {
						k++
					}
					k++
				}
				if k+1 >= len(s) || s[k+1] != ']' {
					return -1, false
				}
				key := s[j+1 : k]
				if u, err := strconv.Unquote(s[j : k+1]); err == nil {
					key = u
				}
				sensitive = sensitive || r.keys[strings.ToLower(key)]
				i = k + 2
				continue
			}
			// An index, [?], or another key as Starlark shows it, such
			// as [(1, 2)].
			k := strings.IndexByte(s[j:], ']')
			if k < 0 || strings.ContainsAny(s[j:j+k], "\r\n") {
				return -1, false
			}
			i = j + k + 1
			continue
		case ':':
			if i+1 < len(s) && s[i+1] == ' ' {
				return i + 2, sensitive
			}
		}
		return -1, false
	}
	return -1, false
}

// jsonKeys gives s with the value under every sensitive key in JSON text
// masked, also in JSON escaped inside a string, however deep. A string,
// number or bool becomes Mask. A regexp cannot match balanced brackets, so
// an array or object is scanned to the bracket that closes it, or to the
// end of s when nothing does, as in a cut-short text, and every value in
// it is masked.
//
// Escaped once, JSON quotes its strings with \" and, escaped n times,
// with 2^n-1 backslashes before the quote. So the backslashes before a
// quote give its level, and a key's value is scanned at its key's level.
func (r *Redactor) jsonKeys(s string) string {
	spans := r.jsonValues(s)
	if spans == nil {
		return s
	}
	var b strings.Builder
	at := 0
	for _, v := range spans {
		b.WriteString(s[at:v.start])
		if v.composite {
			b.WriteString(maskJSON(s[v.start:v.end], v.level))
		} else {
			b.WriteString(maskedAt(v.level))
		}
		at = v.end
	}
	b.WriteString(s[at:])
	return b.String()
}

// span is where a value under a key is in a text, and the level its JSON
// is escaped at. A composite value is an array or an object.
type span struct {
	start, end, level int
	composite         bool
}

// jsonValues gives where the value under every key m matches in JSON text
// s is, in order, leaving out those inside a value given already.
func (m *matcher) jsonValues(s string) []span {
	var out []span
	at := 0
	for _, loc := range m.jsonKey.FindAllStringSubmatchIndex(s, -1) {
		if loc[0] < at {
			continue // inside a value given already
		}
		n, closeLevel := level(loc[3]-loc[2]), level(loc[5]-loc[4])
		if closeLevel != n {
			continue // the key's quotes are not of one level
		}
		v, end := loc[1], -1
		composite := false
		switch {
		case v == len(s):
		case s[v] == '[' || s[v] == '{':
			end, composite = closing(s, v, n), true
		case s[v] == '\\' || s[v] == '"':
			if q, lv, ok := quoteAt(s, v); ok && lv == n {
				end = stringEnd(s, q-1, n)
			}
		default:
			if sc := scalar.FindStringIndex(s[v:]); sc != nil {
				end = v + sc[1]
			}
		}
		if end < 0 {
			continue
		}
		out = append(out, span{start: v, end: end, level: n, composite: composite})
		at = end
	}
	return out
}

// scalar matches a JSON number or bool at the start of a text.
var scalar = regexp.MustCompile(`^(?i:-?[0-9][0-9.eE+-]*|true|false)`)

// level gives the escape level of a quote with run backslashes before it:
// 0 for JSON, 1 for JSON escaped once, and so on.
func level(run int) int { return bits.TrailingZeros(uint(run + 1)) }

// quote gives the text a quote takes in JSON escaped n times.
func quote(n int) string { return strings.Repeat(`\`, 1<<n-1) + `"` }

// maskedAt gives Mask as a string in JSON escaped n times.
func maskedAt(n int) string { return quote(n) + Mask + quote(n) }

// quoteAt gives, when the backslashes at i in s end in a quote, the index
// just past that quote and its level.
func quoteAt(s string, i int) (end, lv int, ok bool) {
	k := i
	for k < len(s) && s[k] == '\\' {
		k++
	}
	if k == len(s) || s[k] != '"' {
		return k, 0, false
	}
	return k + 1, level(k - i), true
}

// closing gives the index just past the bracket that closes the one at
// open in s, JSON escaped n times, or len(s) when none does. Brackets in
// strings do not count, and a quote of a lower level, which ends the
// string the JSON is escaped in, ends it.
func closing(s string, open, n int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			end, lv, ok := quoteAt(s, i)
			switch {
			case !ok: // an escaped character, such as \n
			case lv < n:
				return i
			case lv == n:
				end = stringEnd(s, end-1, n)
			}
			i = end - 1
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

// stringEnd gives the index just past the string, JSON escaped n times,
// that starts at the quote at i in s, or len(s) when it is not closed. A
// quote of a higher level is in the string.
func stringEnd(s string, i, n int) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] != '"' {
			continue
		}
		run := 0
		for j-run-1 > i && s[j-run-1] == '\\' {
			run++
		}
		if level(run) <= n {
			return j + 1
		}
	}
	return len(s)
}

// maskJSON gives the text of an array or object, JSON escaped n times,
// with every value in it, a string, number or bool, replaced by Mask. Keys
// and null are kept.
func maskJSON(s string, n int) string {
	masked := maskedAt(n)
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' || c == '"':
			end, lv, ok := quoteAt(s, i)
			switch {
			case !ok: // an escaped character, such as \n
				end = min(end+1, len(s))
				b.WriteString(s[i:end])
			case lv != n:
				b.WriteString(s[i:end])
			default:
				end = stringEnd(s, end-1, n)
				if isKey(s[end:]) {
					b.WriteString(s[i:end])
				} else {
					b.WriteString(masked)
				}
			}
			i = end
		case strings.IndexByte("[]{},: \t\r\n", c) >= 0:
			b.WriteByte(c)
			i++
		default: // a number, true, false or null
			end := i
			for end < len(s) && strings.IndexByte("[]{},:\"\\ \t\r\n", s[end]) < 0 {
				end++
			}
			if s[i:end] == "null" {
				b.WriteString("null")
			} else {
				b.WriteString(masked)
			}
			i = end
		}
	}
	return b.String()
}

// isKey says whether s, the text after a string, starts with the colon
// that makes the string a key, after whitespace, escaped or not.
func isKey(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
		case '\\': // whitespace escaped as \n, \r or \t, at any level
			for i < len(s) && s[i] == '\\' {
				i++
			}
			if i == len(s) || strings.IndexByte("nrt", s[i]) < 0 {
				return false
			}
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

// Under gives every string under one of keys in v, wherever Value would
// mask it were keys sensitive: in a map, and in JSON and form text, also
// JSON escaped inside a string. Under a key, every string in a list, map,
// JSON array or JSON object counts. A string is given once, decoded from
// its JSON escaping or form encoding; a number or bool is not given.
func Under(keys []string, v any) []string {
	if len(keys) == 0 || v == nil {
		return nil
	}
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	m := newMatcher(keys)
	m.find(reflect.ValueOf(v), false, add)
	return out
}

// find gives add every string under one of m's keys in v, or, when under
// is set, every string in v.
func (m *matcher) find(v reflect.Value, under bool, add func(string)) {
	switch v.Kind() {
	case reflect.String:
		m.text(v.String(), under, add)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			m.text(string(v.Bytes()), under, add)
			return
		}
		fallthrough
	case reflect.Array:
		for i := range v.Len() {
			m.find(v.Index(i), under, add)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			k := iter.Key()
			m.find(iter.Value(), under || k.Kind() == reflect.String && m.keys[strings.ToLower(k.String())], add)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			m.find(v.Elem(), under, add)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			m.find(v.Field(i), under, add)
		}
	}
}

// text gives add s, when it is under a key, or else every string under
// one of m's keys in the JSON and form text in s.
func (m *matcher) text(s string, under bool, add func(string)) {
	if under {
		add(s)
	} else {
		m.findText(s, add)
	}
}

// findText gives add every string under one of m's keys in the JSON and
// form text in s. A JSON value cut short is not given.
func (m *matcher) findText(s string, add func(string)) {
	if strings.Contains(s, "\"") {
		for _, sp := range m.jsonValues(s) {
			text, ok := unescape(s[sp.start:sp.end], sp.level)
			var x any
			if ok && json.Unmarshal([]byte(text), &x) == nil {
				m.find(reflect.ValueOf(x), true, add)
			}
		}
	}
	if strings.Contains(s, "=") {
		for _, loc := range m.formText.FindAllStringSubmatchIndex(s, -1) {
			raw := s[loc[3]:loc[1]]
			if d, err := url.QueryUnescape(raw); err == nil {
				add(d)
			} else {
				add(raw)
			}
		}
	}
}

// unescape gives text, JSON escaped n times, as plain JSON.
func unescape(text string, n int) (string, bool) {
	for range n {
		var u string
		if json.Unmarshal([]byte(`"`+text+`"`), &u) != nil {
			return "", false
		}
		text = u
	}
	return text, true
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
