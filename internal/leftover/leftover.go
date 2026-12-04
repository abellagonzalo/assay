// Package leftover finds the data a cleanup was meant to undo: the uids a
// flow minted that appear in the cleanup's recorded arguments.
package leftover

import "strings"

// Find gives, in minting order, the uids in minted that appear in args,
// inside any string there or any key of a dict. A uid ends in its counter,
// so one followed by a digit is part of a longer uid, not itself.
func Find(minted []string, args ...any) []string {
	var texts []string
	var collect func(v any)
	collect = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
		case []any:
			for _, x := range v {
				collect(x)
			}
		case map[string]any:
			for k, x := range v {
				texts = append(texts, k)
				collect(x)
			}
		}
	}
	for _, a := range args {
		collect(a)
	}

	var out []string
	for _, uid := range minted {
		for _, text := range texts {
			if containsUID(text, uid) {
				out = append(out, uid)
				break
			}
		}
	}
	return out
}

// containsUID says whether uid occurs in text other than as the start of a
// longer uid.
func containsUID(text, uid string) bool {
	for i := strings.Index(text, uid); i >= 0; {
		end := i + len(uid)
		if end == len(text) || text[end] < '0' || text[end] > '9' {
			return true
		}
		j := strings.Index(text[i+1:], uid)
		if j < 0 {
			return false
		}
		i += 1 + j
	}
	return false
}
