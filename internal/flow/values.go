package flow

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	starlarktime "go.starlark.net/lib/time"
	"go.starlark.net/starlark"

	"github.com/abellagonzalo/assay/surface"
)

// unpack binds a call's arguments to params and converts them to Go values
// of each param's kind. The first positional params may be passed by
// position; the rest only by name. A None argument counts as not given.
func unpack(fn string, params []surface.Param, positional int, args starlark.Tuple, kwargs []starlark.Tuple) (map[string]any, error) {
	if len(args) > positional {
		return nil, fmt.Errorf("%s: got %d positional arguments, want at most %d", fn, len(args), positional)
	}
	given := map[string]starlark.Value{}
	for i, a := range args {
		given[params[i].Name] = a
	}
	for _, kv := range kwargs {
		k := string(kv[0].(starlark.String))
		if !slices.ContainsFunc(params, func(p surface.Param) bool { return p.Name == k }) {
			return nil, fmt.Errorf("%s: unexpected keyword argument %q; parameters are %s", fn, k, paramNames(params))
		}
		if _, dup := given[k]; dup {
			return nil, fmt.Errorf("%s: got multiple values for %q", fn, k)
		}
		given[k] = kv[1]
	}
	out := map[string]any{}
	for _, p := range params {
		v, ok := given[p.Name]
		if !ok || v == starlark.None {
			if p.Required {
				return nil, fmt.Errorf("%s: missing argument %q", fn, p.Name)
			}
			continue
		}
		g, err := convert(v, p.Kind)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", fn, p.Name, err)
		}
		out[p.Name] = g
	}
	return out, nil
}

func paramNames(params []surface.Param) string {
	var names []string
	for _, p := range params {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}

// convert turns a Starlark argument into the Go value of the first kind in
// kinds it fits.
func convert(v starlark.Value, kinds surface.Kind) (any, error) {
	switch v := v.(type) {
	case starlark.String:
		if kinds&surface.String != 0 {
			return string(v), nil
		}
		if kinds&surface.Duration != 0 {
			d, err := time.ParseDuration(string(v))
			if err != nil {
				return nil, fmt.Errorf("want a duration such as \"10s\", got %q", string(v))
			}
			return d, nil
		}
	case starlark.Bytes:
		if kinds&surface.Bytes != 0 {
			return []byte(v), nil
		}
	case starlarktime.Duration:
		if kinds&surface.Duration != 0 {
			return time.Duration(v), nil
		}
	case starlark.Bool:
		if kinds&surface.Bool != 0 {
			return bool(v), nil
		}
	case starlark.Int:
		if kinds&surface.Int != 0 {
			if i, ok := v.Int64(); ok {
				return i, nil
			}
		}
		if kinds&(surface.Float|surface.Duration) != 0 {
			f, _ := starlark.AsFloat(v)
			return number(f, kinds), nil
		}
	case starlark.Float:
		if kinds&(surface.Float|surface.Duration) != 0 {
			return number(float64(v), kinds), nil
		}
	case *starlark.List, starlark.Tuple:
		if kinds&surface.List != 0 {
			return fromStarlark(v)
		}
	case *starlark.Dict:
		if kinds&surface.Map != 0 {
			return fromStarlark(v)
		}
	}
	return nil, fmt.Errorf("want %s, got %s", kindNames(kinds), v.Type())
}

// number gives a float as a float or, for a duration, as seconds.
func number(f float64, kinds surface.Kind) any {
	if kinds&surface.Float != 0 {
		return f
	}
	return time.Duration(f * float64(time.Second))
}

func kindNames(k surface.Kind) string {
	names := []struct {
		k    surface.Kind
		name string
	}{
		{surface.String, "string"}, {surface.Int, "int"}, {surface.Float, "float"}, {surface.Bool, "bool"},
		{surface.Bytes, "bytes"}, {surface.List, "list"}, {surface.Map, "dict"}, {surface.Duration, "duration"},
	}
	var out []string
	for _, n := range names {
		if k&n.k != 0 {
			out = append(out, n.name)
		}
	}
	return strings.Join(out, " or ")
}

// fromStarlark converts any plain Starlark value to a Go surface value.
func fromStarlark(v starlark.Value) (any, error) {
	switch v := v.(type) {
	case starlark.NoneType:
		return nil, nil
	case starlark.Bool:
		return bool(v), nil
	case starlark.Int:
		if i, ok := v.Int64(); ok {
			return i, nil
		}
		return nil, fmt.Errorf("integer %s is out of range", v)
	case starlark.Float:
		return float64(v), nil
	case starlark.String:
		return string(v), nil
	case starlark.Bytes:
		return []byte(v), nil
	case *starlark.List, starlark.Tuple:
		out := []any{}
		iter := v.(starlark.Iterable).Iterate()
		defer iter.Done()
		var x starlark.Value
		for iter.Next(&x) {
			g, err := fromStarlark(x)
			if err != nil {
				return nil, err
			}
			out = append(out, g)
		}
		return out, nil
	case *starlark.Dict:
		out := make(map[string]any, v.Len())
		for _, item := range v.Items() {
			k, ok := item[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("dict keys must be strings, got %s", item[0].Type())
			}
			g, err := fromStarlark(item[1])
			if err != nil {
				return nil, err
			}
			out[string(k)] = g
		}
		return out, nil
	case *resourceValue:
		return v.r, nil
	}
	return nil, fmt.Errorf("cannot pass a %s to a surface", v.Type())
}

// toStarlark converts a Go surface value to Starlark. Dict keys are sorted
// so that iteration order is stable.
func toStarlark(v any) starlark.Value {
	switch v := v.(type) {
	case nil:
		return starlark.None
	case bool:
		return starlark.Bool(v)
	case int:
		return starlark.MakeInt(v)
	case int64:
		return starlark.MakeInt64(v)
	case float64:
		return starlark.Float(v)
	case string:
		return starlark.String(v)
	case []byte:
		return starlark.Bytes(v)
	case time.Duration:
		return starlark.String(v.String())
	case time.Time:
		return starlark.String(v.Format(time.RFC3339Nano))
	case []string:
		out := make([]starlark.Value, len(v))
		for i, x := range v {
			out[i] = starlark.String(x)
		}
		return starlark.NewList(out)
	case []any:
		out := make([]starlark.Value, len(v))
		for i, x := range v {
			out[i] = toStarlark(x)
		}
		return starlark.NewList(out)
	case map[string]any:
		d := starlark.NewDict(len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			_ = d.SetKey(starlark.String(k), toStarlark(v[k]))
		}
		return d
	case map[string]string:
		d := starlark.NewDict(len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			_ = d.SetKey(starlark.String(k), starlark.String(v[k]))
		}
		return d
	case surface.Value:
		return &objectValue{v: v}
	}
	return starlark.String(fmt.Sprint(v))
}

// toEvidence converts a Go surface value for an event: result objects
// become their fields.
func toEvidence(v any) any {
	switch v := v.(type) {
	case surface.Value:
		out := make(map[string]any, len(v.Fields))
		for k, x := range v.Fields {
			out[k] = toEvidence(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = toEvidence(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = toEvidence(x)
		}
		return out
	case time.Duration:
		return v.String()
	case surface.Resource:
		return map[string]any{"resource": v.Path, "size": int64(len(v.Content)), "sha256": v.SHA256}
	}
	return v
}
