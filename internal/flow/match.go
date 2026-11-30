package flow

import (
	"fmt"
	"regexp"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// identKey matches dict keys a path can show as .key.
var identKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// keyPath extends path with a dict key.
func keyPath(path string, k starlark.Value) string {
	if s, ok := k.(starlark.String); ok && identKey.MatchString(string(s)) {
		return path + "." + string(s)
	}
	return path + "[" + k.String() + "]"
}

func indexPath(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

// diff lists every path where actual differs from expected, one line each,
// in expected's order, then actual's extra keys.
func diff(path string, actual, expected starlark.Value) ([]string, error) {
	if a, ok := actual.(*starlark.Dict); ok {
		if e, ok := expected.(*starlark.Dict); ok {
			return diffDicts(path, a, e)
		}
	}
	if a, ok := actual.(starlark.Indexable); ok && isSequence(actual) && actual.Type() == expected.Type() {
		return diffSequences(path, a, expected.(starlark.Indexable))
	}
	eq, err := starlark.Equal(actual, expected)
	if err != nil || eq {
		return nil, err
	}
	return []string{fmt.Sprintf("%s: expected %s, got %s", path, shortForm(expected), shortForm(actual))}, nil
}

func isSequence(v starlark.Value) bool {
	switch v.(type) {
	case *starlark.List, starlark.Tuple:
		return true
	}
	return false
}

func diffDicts(path string, actual, expected *starlark.Dict) ([]string, error) {
	var out []string
	for _, item := range expected.Items() {
		k, e := item[0], item[1]
		a, found, err := actual.Get(k)
		if err != nil {
			return nil, err
		}
		if !found {
			out = append(out, fmt.Sprintf("%s: missing, expected %s", keyPath(path, k), shortForm(e)))
			continue
		}
		lines, err := diff(keyPath(path, k), a, e)
		if err != nil {
			return nil, err
		}
		out = append(out, lines...)
	}
	for _, item := range actual.Items() {
		if _, found, _ := expected.Get(item[0]); !found {
			out = append(out, fmt.Sprintf("%s: unexpected %s", keyPath(path, item[0]), shortForm(item[1])))
		}
	}
	return out, nil
}

func diffSequences(path string, actual, expected starlark.Indexable) ([]string, error) {
	var out []string
	for i := 0; i < max(actual.Len(), expected.Len()); i++ {
		switch {
		case i >= actual.Len():
			out = append(out, fmt.Sprintf("%s: missing, expected %s", indexPath(path, i), shortForm(expected.Index(i))))
		case i >= expected.Len():
			out = append(out, fmt.Sprintf("%s: unexpected %s", indexPath(path, i), shortForm(actual.Index(i))))
		default:
			lines, err := diff(indexPath(path, i), actual.Index(i), expected.Index(i))
			if err != nil {
				return nil, err
			}
			out = append(out, lines...)
		}
	}
	return out, nil
}

// maxMessageLines caps how many lines a to_equal failure message shows, and
// maxPaths how many differing paths its expect event lists.
const (
	maxMessageLines = 20
	maxPaths        = 100
)

// diffMessage shows paths in at most maxMessageLines lines.
func diffMessage(paths []string) string {
	if len(paths) <= maxMessageLines {
		return strings.Join(paths, "\n")
	}
	shown := paths[:maxMessageLines-1]
	return strings.Join(shown, "\n") + fmt.Sprintf("\n… and %d more differing paths", len(paths)-len(shown))
}

func toEqual(actual, expected starlark.Value) (judgement, error) {
	paths, err := diff("$", actual, expected)
	if err != nil {
		return judgement{}, err
	}
	return judgement{
		matched:       len(paths) == 0,
		failed:        diffMessage(paths),
		negatedFailed: fmt.Sprintf("expected a value other than %s", shortForm(expected)),
		paths:         paths[:min(len(paths), maxPaths)],
		pathsOmitted:  max(len(paths)-maxPaths, 0),
	}, nil
}

// toMatch matches a string against an unanchored RE2 pattern.
func toMatch(actual, expected starlark.Value) (judgement, error) {
	s, ok := actual.(starlark.String)
	if !ok {
		return judgement{}, fmt.Errorf("the actual value must be a string, got %s %s", actual.Type(), shortForm(actual))
	}
	pattern, ok := expected.(starlark.String)
	if !ok {
		return judgement{}, fmt.Errorf("the pattern must be a string, got %s", expected.Type())
	}
	re, err := regexp.Compile(string(pattern))
	if err != nil {
		return judgement{}, fmt.Errorf("invalid pattern: %w", err)
	}
	return judgement{
		matched:       re.MatchString(string(s)),
		failed:        fmt.Sprintf("expected a match for /%s/, got %s", string(pattern), shortForm(s)),
		negatedFailed: fmt.Sprintf("expected no match for /%s/, got %s", string(pattern), shortForm(s)),
	}, nil
}

// bound compares actual to a bound with op; both must be numbers.
func bound(op syntax.Token, holds, fails string) matcher {
	return func(actual, expected starlark.Value) (judgement, error) {
		if !isNumber(actual) || !isNumber(expected) {
			return judgement{}, fmt.Errorf("bounds compare numbers, got %s %s and bound %s %s", actual.Type(), shortForm(actual), expected.Type(), shortForm(expected))
		}
		ok, err := starlark.Compare(op, actual, expected)
		if err != nil {
			return judgement{}, err
		}
		return judgement{
			matched:       ok,
			failed:        fmt.Sprintf("expected %s %s, got %s", holds, shortForm(expected), shortForm(actual)),
			negatedFailed: fmt.Sprintf("expected %s %s, got %s", fails, shortForm(expected), shortForm(actual)),
		}, nil
	}
}

func isNumber(v starlark.Value) bool {
	switch v.(type) {
	case starlark.Int, starlark.Float:
		return true
	}
	return false
}

// toContain matches a substring of a string, an element of a list or tuple
// that contains expected, or, for a dict, a partial match (see contains).
func toContain(actual, expected starlark.Value) (judgement, error) {
	j := judgement{negatedFailed: fmt.Sprintf("expected a value not containing %s, got %s", shortForm(expected), shortForm(actual))}
	switch a := actual.(type) {
	case starlark.String:
		e, ok := expected.(starlark.String)
		if !ok {
			return judgement{}, fmt.Errorf("a string can only contain a string, got %s %s", expected.Type(), shortForm(expected))
		}
		j.matched = strings.Contains(string(a), string(e))
		j.failed = fmt.Sprintf("$: expected a string containing %s, got %s", shortForm(e), shortForm(a))
	case *starlark.Dict:
		if _, ok := expected.(*starlark.Dict); !ok {
			return judgement{}, fmt.Errorf("a dict can only contain a dict (a partial match), got %s %s; to check for a key, use expect(key in d, …).to_equal(True)", expected.Type(), shortForm(expected))
		}
		d, err := contains("$", actual, expected)
		if err != nil {
			return judgement{}, err
		}
		j.matched, j.failed = d == nil, d.String()
	case *starlark.List, starlark.Tuple:
		d, err := containsElement("$", a.(starlark.Indexable), expected)
		if err != nil {
			return judgement{}, err
		}
		j.matched, j.failed = d == nil, d.String()
	default:
		return judgement{}, fmt.Errorf("the actual value must be a string, list, tuple or dict, got %s %s", actual.Type(), shortForm(actual))
	}
	return j, nil
}

// divergence is where a value first stops containing an expected one.
// depth counts the levels contains descended to find it.
type divergence struct {
	message string
	depth   int
}

func (d *divergence) String() string {
	if d == nil {
		return ""
	}
	return d.message
}

// contains reports where actual first diverges from expected, or nil when
// it contains it: dicts match partially (extra keys ignored), lists and
// tuples match in any order with each expected element matching a distinct
// actual element, and scalars must be equal.
func contains(path string, actual, expected starlark.Value) (*divergence, error) {
	switch e := expected.(type) {
	case *starlark.Dict:
		a, ok := actual.(*starlark.Dict)
		if !ok {
			break
		}
		for _, item := range e.Items() {
			k := item[0]
			x, found, err := a.Get(k)
			if err != nil {
				return nil, err
			}
			if !found {
				return &divergence{message: fmt.Sprintf("%s: missing, expected %s", keyPath(path, k), shortForm(item[1])), depth: 1}, nil
			}
			d, err := contains(keyPath(path, k), x, item[1])
			if d != nil || err != nil {
				if d != nil {
					d.depth++
				}
				return d, err
			}
		}
		return nil, nil
	case *starlark.List, starlark.Tuple:
		if !isSequence(actual) {
			break
		}
		return containsAll(path, actual.(starlark.Indexable), e.(starlark.Indexable))
	}
	eq, err := starlark.Equal(actual, expected)
	if err != nil || eq {
		return nil, err
	}
	return &divergence{message: fmt.Sprintf("%s: expected %s, got %s", path, shortForm(expected), shortForm(actual))}, nil
}

// containsAll matches every expected element to a distinct actual element
// that contains it.
func containsAll(path string, actual, expected starlark.Indexable) (*divergence, error) {
	// candidates[j] lists the actual elements that contain expected[j].
	candidates := make([][]int, expected.Len())
	for j := range candidates {
		for i := range actual.Len() {
			d, err := contains(path, actual.Index(i), expected.Index(j))
			if err != nil {
				return nil, err
			}
			if d == nil {
				candidates[j] = append(candidates[j], i)
			}
		}
	}
	unmatched := unmatchedElement(candidates, actual.Len())
	if unmatched < 0 {
		return nil, nil
	}
	e := expected.Index(unmatched)
	if len(candidates[unmatched]) > 0 {
		return &divergence{message: fmt.Sprintf("%s[?]: expected %s, but each matching element already matches another expected element", path, shortForm(e))}, nil
	}
	return containsElement(path, actual, e)
}

// containsElement reports, when no element of actual contains expected,
// the deepest divergence among them.
func containsElement(path string, actual starlark.Indexable, expected starlark.Value) (*divergence, error) {
	elem := path + "[?]"
	if actual.Len() == 0 {
		return &divergence{message: fmt.Sprintf("%s: expected %s, got an empty list", elem, shortForm(expected))}, nil
	}
	var best *divergence
	var all []string
	for i := range actual.Len() {
		d, err := contains(elem, actual.Index(i), expected)
		if d == nil || err != nil {
			return nil, err
		}
		if best == nil || d.depth > best.depth {
			best = d
		}
		all = append(all, shortForm(actual.Index(i)))
	}
	if best.depth == 0 {
		// No element shares any structure with expected: list them.
		return &divergence{message: fmt.Sprintf("%s: expected %s, got none of %s", elem, shortForm(expected), cut(strings.Join(all, ", ")))}, nil
	}
	return best, nil
}

// unmatchedElement finds a maximum matching of expected elements to
// distinct actual elements (candidates[j] lists those expected[j] may
// take) and returns an expected element it leaves unmatched, or -1.
func unmatchedElement(candidates [][]int, actualLen int) int {
	owner := make([]int, actualLen) // owner[i] is the expected element actual[i] is matched to
	for i := range owner {
		owner[i] = -1
	}
	var assign func(j int, seen []bool) bool
	assign = func(j int, seen []bool) bool {
		for _, i := range candidates[j] {
			if seen[i] {
				continue
			}
			seen[i] = true
			if owner[i] < 0 || assign(owner[i], seen) {
				owner[i] = j
				return true
			}
		}
		return false
	}
	for j := range candidates {
		if !assign(j, make([]bool, actualLen)) {
			return j
		}
	}
	return -1
}
