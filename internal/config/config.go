// Package config loads and validates .assay/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.starlark.net/syntax"
	"gopkg.in/yaml.v3"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/problem"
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
// required and must be known, unknown keys are problems, every surface has a
// known type, and every binding decodes into its surface type's config. It
// gives every problem it finds, citing the file relative to the repo root.
// The config is nil when the file cannot be read as a config at all: it is
// missing, it is not YAML, or its version is missing or unknown. Otherwise
// it holds everything that is valid, leaving out the surfaces and bindings
// with problems.
func Load(assayDir string, types []*surface.Type) (*Config, []evidence.ProblemData) {
	rel := path.Join(filepath.Base(assayDir), FileName)
	var problems []evidence.ProblemData
	add := func(code problem.Code, line int, msg, hint string) {
		pos := syntax.Position{}
		if line > 0 {
			pos = syntax.MakePosition(&rel, int32(line), 0)
		}
		problems = append(problems, problem.New(code, rel, pos, msg, hint))
	}
	data, err := os.ReadFile(filepath.Join(assayDir, FileName))
	if err != nil {
		add(problem.ConfigSyntax, 0, fmt.Sprintf("reading config: %v", err), fmt.Sprintf("create %s with at least `version: %d`", rel, SupportedVersion))
		return nil, problems
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f file
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		// A type error leaves the rest of the file decoded; any other error
		// leaves nothing to check.
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			add(problem.ConfigSyntax, 0, err.Error(), "fix the YAML")
			return nil, problems
		}
		for _, msg := range te.Errors {
			line, msg := yamlLine(msg)
			add(problem.ConfigKey, line, msg, "see the engine reference for the keys config.yaml takes")
		}
	}
	if f.Version == nil {
		add(problem.ConfigVersion, 0, "version is required", fmt.Sprintf("add `version: %d`", SupportedVersion))
		return nil, problems
	}
	if *f.Version != SupportedVersion {
		add(problem.ConfigVersion, 0, fmt.Sprintf("unknown config version %d", *f.Version), fmt.Sprintf("this engine supports version %d", SupportedVersion))
		return nil, problems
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
	for _, name := range slices.Sorted(maps.Keys(f.Surfaces)) {
		decl := f.Surfaces[name]
		typeName, _ := decl[keyType].(string)
		t := byName[typeName]
		switch {
		case typeName == "":
			add(problem.SurfaceType, 0, fmt.Sprintf("surfaces.%s: type is required", name), "use one of "+typeNames(types))
			continue
		case t == nil:
			add(problem.SurfaceType, 0, fmt.Sprintf("surfaces.%s: unknown surface type %q", name, typeName), "use one of "+typeNames(types))
			continue
		}
		desc, _ := decl[keyDescription].(string)
		cfg.Surfaces[name] = &Surface{Name: name, Type: t, Description: desc}
	}
	if f.Defaults.Environment != "" {
		if _, ok := f.Environments[f.Defaults.Environment]; !ok {
			cfg.DefaultEnvironment = ""
			add(problem.DefaultEnvironment, 0, fmt.Sprintf("defaults.environment: %q is not an environment", f.Defaults.Environment),
				"name one of the environments under environments:, or remove it")
		}
	}
	for _, env := range slices.Sorted(maps.Keys(f.Environments)) {
		cfg.Environments[env] = map[string]*Binding{}
		for _, name := range slices.Sorted(maps.Keys(f.Environments[env])) {
			where := fmt.Sprintf("environments.%s.%s", env, name)
			s, ok := cfg.Surfaces[name]
			if !ok {
				if _, declared := f.Surfaces[name]; !declared {
					add(problem.BindingUndeclared, 0, fmt.Sprintf("%s: no surface %q is declared under surfaces", where, name),
						"declare it under surfaces:, or remove the binding")
				}
				continue
			}
			b, err := bind(s, f.Surfaces[name], f.Environments[env][name])
			if err != nil {
				add(problem.BindingInvalid, 0, fmt.Sprintf("%s: %s", where, strings.ReplaceAll(err.Error(), "\n", "; ")),
					fmt.Sprintf("fix the binding; a %s surface takes the keys its type declares", s.Type.Name))
				continue
			}
			cfg.Environments[env][name] = b
		}
	}
	return cfg, problems
}

// yamlLine splits the "line N: " prefix off a YAML error message.
func yamlLine(msg string) (int, string) {
	if m := yamlLinePattern.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n, m[2]
	}
	return 0, msg
}

var yamlLinePattern = regexp.MustCompile(`^line (\d+): (.*)$`)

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
