package flow

import (
	"slices"

	"go.starlark.net/starlark"
)

// produced is a call made outside poll attempts and what it gave the flow:
// its result and what the flow got from that result through its methods.
// An expectation's producing call is the most recent one that holds the
// value it judged.
type produced struct {
	seq    int64 // the call's call_started
	values []starlark.Value
}

// noteResult remembers v as what the call seq returned, unless the call
// was made in a poll attempt, and gives v.
func (st *state) noteResult(seq int64, v starlark.Value) starlark.Value {
	if len(st.polls) > 0 {
		return v
	}
	p := &produced{seq: seq}
	st.produced = append(st.produced, p)
	return p.add(v)
}

// add remembers v as given by p's call, and gives v. A nil p remembers
// nothing.
func (p *produced) add(v starlark.Value) starlark.Value {
	if p == nil {
		return v
	}
	p.values = append(p.values, p.adopt(v))
	return v
}

// adopt ties a result object in v to p's call, so what its methods
// return is remembered too, and gives v.
func (p *produced) adopt(v starlark.Value) starlark.Value {
	if o, ok := v.(*objectValue); ok && p != nil {
		o.made = p
	}
	return v
}

// producer gives the seq of the call_started of the most recent call
// whose result holds x, or 0 when none does.
func (st *state) producer(x starlark.Value) int64 {
	for _, p := range slices.Backward(st.produced) {
		for _, v := range p.values {
			if holds(v, x, 0) {
				return p.seq
			}
		}
	}
	return 0
}

// maxHoldDepth bounds how deep holds looks, so a list a flow made hold
// itself ends the search.
const maxHoldDepth = 64

// holds says whether x equals v or any value nested in it: a result
// object's field, a dict's value at any key, a list's or tuple's element.
func holds(v, x starlark.Value, depth int) bool {
	if depth > maxHoldDepth {
		return false
	}
	if eq, err := starlark.Equal(v, x); err == nil && eq {
		return true
	}
	switch v := v.(type) {
	case *objectValue:
		for _, f := range v.v.Object.Fields {
			if holds(toStarlark(v.v.Fields[f.Name]), x, depth+1) {
				return true
			}
		}
	case *starlark.Dict:
		for _, kv := range v.Items() {
			if holds(kv[1], x, depth+1) {
				return true
			}
		}
	case starlark.String, starlark.Bytes:
		return false
	case starlark.Indexable:
		for i := range v.Len() {
			if holds(v.Index(i), x, depth+1) {
				return true
			}
		}
	}
	return false
}
