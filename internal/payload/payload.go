// Package payload walks the dynamic values of an event payload: the
// fields of type any, map[string]any or []any that hold values a flow or
// a surface produced, such as a call's arguments and result.
package payload

import "reflect"

// Map replaces each dynamic value in the struct p points to with what f
// gives for it. f sees every value inside those fields, depth first, after
// the maps and lists holding it have been copied, so f never changes a
// container the payload's producer still holds. p may be nil or not a
// struct pointer, in which case Map does nothing.
func Map(p any, f func(any) any) {
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return
	}
	s := v.Elem()
	for i := range s.NumField() {
		fv := s.Field(i)
		if !fv.CanSet() || !Dynamic(fv.Type()) || fv.IsZero() {
			continue
		}
		out := Value(fv.Interface(), f)
		if out == nil {
			fv.SetZero()
			continue
		}
		ov := reflect.ValueOf(out)
		if !ov.Type().AssignableTo(fv.Type()) {
			continue // f turned the container itself into something else
		}
		fv.Set(ov)
	}
}

var (
	anyType  = reflect.TypeFor[any]()
	mapType  = reflect.TypeFor[map[string]any]()
	listType = reflect.TypeFor[[]any]()
)

// Dynamic reports whether a field of type t holds dynamic values: any,
// map[string]any or []any.
func Dynamic(t reflect.Type) bool { return t == anyType || t == mapType || t == listType }

// Value gives v with f applied to every value inside it, depth first,
// copying the maps and lists it goes through.
func Value(v any, f func(any) any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = Value(x, f)
		}
		return f(out)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = Value(x, f)
		}
		return f(out)
	}
	return f(v)
}
