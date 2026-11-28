// Package config loads and validates .assay/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/abellagonzalo/assay/surface"
)

// FileName is the name of the config file inside .assay/.
const FileName = "config.yaml"

// SupportedVersion is the only config version this engine understands.
const SupportedVersion = 1

// Config is the parsed project configuration.
type Config struct {
	Version int
	// DefaultEnvironment is defaults.environment, or "".
	DefaultEnvironment string
	// Surfaces are the declared surfaces by name.
	Surfaces map[string]*Surface
	// Environments maps each environment to its bindings, by surface name.
	Environments map[string]map[string]*Binding
}

// Surface is one declared surface.
type Surface struct {
	Name        string
	Type        *surface.Type
	Description string
}

// Binding is how one environment reaches one surface, with the surface's
// fields and the environment's merged and decoded.
type Binding struct {
	Surface *Surface
	// Config is a value of the surface type's Config struct type.
	Config any
	// Timeout is the binding's default call timeout, or 0 for the engine's.
	Timeout time.Duration
}

type file struct {
	Version  *int `yaml:"version"`
	Defaults struct {
		Environment string `yaml:"environment"`
	} `yaml:"defaults"`
	Surfaces     map[string]map[string]any            `yaml:"surfaces"`
	Environments map[string]map[string]map[string]any `yaml:"environments"`
}

// Engine keys every surface declaration or binding may hold besides its
// type's own fields.
const (
	keyType        = "type"
	keyDescription = "description"
	keyTimeout     = "timeout"
)

// Load reads and strictly validates the config file in assayDir: version is
// required and must be known, unknown keys are errors, every surface has a
// known type, and every binding decodes into its surface type's config.
func Load(assayDir string, types []*surface.Type) (*Config, error) {
	path := filepath.Join(assayDir, FileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f file
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Version == nil {
		return nil, fmt.Errorf("%s: version is required; add `version: %d`", path, SupportedVersion)
	}
	if *f.Version != SupportedVersion {
		return nil, fmt.Errorf("%s: unknown config version %d; this engine supports version %d", path, *f.Version, SupportedVersion)
	}

	cfg := &Config{
		Version:            *f.Version,
		DefaultEnvironment: f.Defaults.Environment,
		Surfaces:           map[string]*Surface{},
		Environments:       map[string]map[string]*Binding{},
	}
	byName := map[string]*surface.Type{}
	for _, t := range types {
		byName[t.Name] = t
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(f.Surfaces)) {
		decl := f.Surfaces[name]
		typeName, _ := decl[keyType].(string)
		t := byName[typeName]
		switch {
		case typeName == "":
			errs = append(errs, fmt.Errorf("surfaces.%s: type is required; one of %s", name, typeNames(types)))
			continue
		case t == nil:
			errs = append(errs, fmt.Errorf("surfaces.%s: unknown surface type %q; one of %s", name, typeName, typeNames(types)))
			continue
		}
		desc, _ := decl[keyDescription].(string)
		cfg.Surfaces[name] = &Surface{Name: name, Type: t, Description: desc}
	}
	if f.Defaults.Environment != "" {
		if _, ok := f.Environments[f.Defaults.Environment]; !ok {
			errs = append(errs, fmt.Errorf("defaults.environment: %q is not an environment", f.Defaults.Environment))
		}
	}
	for _, env := range slices.Sorted(maps.Keys(f.Environments)) {
		cfg.Environments[env] = map[string]*Binding{}
		for _, name := range slices.Sorted(maps.Keys(f.Environments[env])) {
			where := fmt.Sprintf("environments.%s.%s", env, name)
			s, ok := cfg.Surfaces[name]
			if !ok {
				if _, declared := f.Surfaces[name]; !declared {
					errs = append(errs, fmt.Errorf("%s: no surface %q is declared under surfaces", where, name))
				}
				continue
			}
			b, err := bind(s, f.Surfaces[name], f.Environments[env][name])
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", where, err))
				continue
			}
			cfg.Environments[env][name] = b
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// bind merges a surface's declaration with one environment's binding and
// decodes the result.
func bind(s *Surface, decl, binding map[string]any) (*Binding, error) {
	if _, ok := binding[keyType]; ok {
		return nil, fmt.Errorf("a binding cannot set type; the surface is %s everywhere", s.Type.Name)
	}
	fields := map[string]any{}
	for k, v := range decl {
		if k != keyType && k != keyDescription {
			fields[k] = v
		}
	}
	fields = merge(fields, binding)

	b := &Binding{Surface: s}
	if raw, ok := fields[keyTimeout]; ok {
		d, err := duration(raw)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("timeout: want a positive duration such as 10s, got %v", raw)
		}
		b.Timeout = d
		delete(fields, keyTimeout)
	}
	c, err := decode(s.Type.Config, fields)
	if err != nil {
		return nil, err
	}
	b.Config = c
	return b, nil
}

// merge deep-merges over onto base: maps merge, everything else is replaced.
func merge(base, over map[string]any) map[string]any {
	out := maps.Clone(base)
	for k, v := range over {
		if bm, ok := out[k].(map[string]any); ok {
			if om, ok := v.(map[string]any); ok {
				out[k] = merge(bm, om)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func typeNames(types []*surface.Type) string {
	var names []string
	for _, t := range types {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
