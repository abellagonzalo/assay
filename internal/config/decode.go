package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// decode fills a new value of zero's struct type from fields, by the
// fields' `assay` tags: unknown keys are errors, required fields must be
// present, and `default` tags fill the rest. A partial decode does not
// require the required fields: it checks what a surface declaration holds
// before any environment completes it.
func decode(zero any, fields map[string]any, partial bool) (any, error) {
	t := reflect.TypeOf(zero)
	if t == nil {
		if len(fields) > 0 {
			return nil, fmt.Errorf("unknown keys %s; this surface type has no fields", keyList(fields))
		}
		return nil, nil
	}
	v, err := decodeStruct(t, fields, ", "+keyTimeout, partial)
	if err != nil {
		return nil, err
	}
	return v.Interface(), nil
}

// decodeStruct fills a new value of struct type t from fields. engineKeys
// lists, for the error message, keys valid here besides t's own.
func decodeStruct(t reflect.Type, fields map[string]any, engineKeys string, partial bool) (reflect.Value, error) {
	v := reflect.New(t).Elem()
	known := map[string]bool{}
	var errs []error
	for i := range t.NumField() {
		sf := t.Field(i)
		tag, ok := sf.Tag.Lookup("assay")
		if !ok {
			continue
		}
		key, opts, _ := strings.Cut(tag, ",")
		known[key] = true
		raw, present := fields[key]
		if !present {
			if def, ok := sf.Tag.Lookup("default"); ok {
				var parsed any
				if err := yaml.Unmarshal([]byte(def), &parsed); err != nil {
					return v, fmt.Errorf("%s: bad default %q: %w", key, def, err)
				}
				raw, present = parsed, true
			}
		}
		if !present && sf.Type.Kind() == reflect.Struct && sf.Type != durationType {
			// An absent mapping still gets its fields' defaults and checks.
			raw, present = map[string]any{}, true
		}
		if !present {
			if !partial && slices.Contains(strings.Split(opts, ","), "required") {
				errs = append(errs, fmt.Errorf("%s is required", key))
			}
			continue
		}
		if err := set(v.Field(i), raw, partial); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	var unknown []string
	for k := range fields {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		errs = append(errs, fmt.Errorf("unknown keys %s; known keys are %s%s", strings.Join(unknown, ", "), strings.Join(slices.Sorted(maps.Keys(known)), ", "), engineKeys))
	}
	return v, errors.Join(errs...)
}

var durationType = reflect.TypeOf(time.Duration(0))

// set assigns a YAML value to a config struct field.
func set(f reflect.Value, raw any, partial bool) error {
	if f.Type() == durationType {
		d, err := duration(raw)
		if err != nil {
			return err
		}
		f.SetInt(int64(d))
		return nil
	}
	switch f.Kind() {
	case reflect.String:
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("want a string, got %v", raw)
		}
		f.SetString(s)
	case reflect.Bool:
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("want true or false, got %v", raw)
		}
		f.SetBool(b)
	case reflect.Int, reflect.Int64:
		i, ok := raw.(int)
		if !ok {
			return fmt.Errorf("want an integer, got %v", raw)
		}
		f.SetInt(int64(i))
	case reflect.Float64:
		switch n := raw.(type) {
		case int:
			f.SetFloat(float64(n))
		case float64:
			f.SetFloat(n)
		default:
			return fmt.Errorf("want a number, got %v", raw)
		}
	case reflect.Slice:
		list, ok := raw.([]any)
		if !ok || f.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("want a list of strings, got %v", raw)
		}
		out := reflect.MakeSlice(f.Type(), 0, len(list))
		for _, x := range list {
			s, ok := x.(string)
			if !ok {
				return fmt.Errorf("want a list of strings, got element %v", x)
			}
			out = reflect.Append(out, reflect.ValueOf(s))
		}
		f.Set(out)
	case reflect.Map:
		m, ok := raw.(map[string]any)
		if !ok || f.Type().Key().Kind() != reflect.String || f.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("want a map of strings, got %v", raw)
		}
		out := reflect.MakeMapWithSize(f.Type(), len(m))
		for k, x := range m {
			s, ok := x.(string)
			if !ok {
				return fmt.Errorf("%s: want a string, got %v", k, x)
			}
			out.SetMapIndex(reflect.ValueOf(k), reflect.ValueOf(s))
		}
		f.Set(out)
	case reflect.Struct:
		m, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("want a mapping, got %v", raw)
		}
		v, err := decodeStruct(f.Type(), m, "", partial)
		if err != nil {
			return err
		}
		f.Set(v)
	default:
		return fmt.Errorf("unsupported config field type %s", f.Type())
	}
	return nil
}

func duration(raw any) (time.Duration, error) {
	s, ok := raw.(string)
	if !ok {
		return 0, fmt.Errorf("want a duration such as 10s, got %v", raw)
	}
	return time.ParseDuration(s)
}

func keyList(fields map[string]any) string {
	return strings.Join(slices.Sorted(maps.Keys(fields)), ", ")
}
