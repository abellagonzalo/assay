// Package config loads and validates .assay/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// FileName is the name of the config file inside .assay/, and
// LocalFileName that of the optional, gitignored file of personal
// overrides deep-merged over it.
const (
	FileName      = "config.yaml"
	LocalFileName = "config.local.yaml"
)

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
	// CallTimeout and FlowTimeout are defaults.timeouts.call and .flow, or
	// 0 for the engine's. A binding without its own timeout takes
	// CallTimeout.
	CallTimeout time.Duration
	FlowTimeout time.Duration
	// Files are the config files that contributed, relative to the repo
	// root, and Effective is what they say once merged.
	Files     []string
	Effective map[string]any

	// invalidSurfaces are the surfaces left out for a problem of their
	// own: their bindings are not undeclared.
	invalidSurfaces []string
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
		Timeouts    struct {
			Call string `yaml:"call"`
			Flow string `yaml:"flow"`
		} `yaml:"timeouts"`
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

// Load reads and strictly validates the config file in assayDir, with the
// optional local file deep-merged over it: maps merge, scalars and lists
// are replaced. version is required and must be known, unknown keys are
// problems, every surface has a known type that the local file does not
// change, and every binding decodes into its surface type's config. It
// gives every problem it finds, citing the file relative to the repo root.
// The config is nil when the files cannot be read as a config at all: the
// config file is missing, either is not YAML, or the version is missing or
// unknown. Otherwise it holds everything that is valid, leaving out the
// surfaces and bindings with problems.
func Load(assayDir string, types []*surface.Type) (*Config, []evidence.ProblemData) {
	l := &loader{dir: filepath.Base(assayDir)}
	base, ok := l.read(assayDir, FileName, true)
	if !ok {
		return nil, l.problems
	}
	local, ok := l.read(assayDir, LocalFileName, false)
	if !ok {
		return nil, l.problems
	}
	if base.f.Version == nil {
		l.add(base.rel, problem.ConfigVersion, 0, "version is required", fmt.Sprintf("add `version: %d`", SupportedVersion))
		return nil, l.problems
	}
	for _, src := range []*source{base, local} {
		if src != nil && src.f.Version != nil && *src.f.Version != SupportedVersion {
			l.add(src.rel, problem.ConfigVersion, 0, fmt.Sprintf("unknown config version %d", *src.f.Version), fmt.Sprintf("this engine supports version %d", SupportedVersion))
			return nil, l.problems
		}
	}

	cfg := &Config{
		Version:      SupportedVersion,
		Surfaces:     map[string]*Surface{},
		Environments: map[string]map[string]*Binding{},
		Files:        []string{base.rel},
		Effective:    base.raw,
	}
	f := base.f
	// relOf gives the file a key path comes from: the local file if it
	// sets it, the config file otherwise. A problem with a binding or a
	// declaration both files set cites the config file when the config
	// file alone has it.
	relOf := func(keys ...string) string {
		if local != nil && has(local.raw, keys...) {
			return local.rel
		}
		return base.rel
	}
	if local != nil {
		cfg.Files = append(cfg.Files, local.rel)
		cfg.Effective = merge(base.raw, local.raw)
		// Both files decoded strictly on their own, so what is left to
		// report of the merge is nothing new.
		out, err := yaml.Marshal(cfg.Effective)
		if err == nil {
			f = file{}
			_ = yaml.Unmarshal(out, &f)
		}
		for _, name := range slices.Sorted(maps.Keys(local.f.Surfaces)) {
			was, _ := base.f.Surfaces[name][keyType].(string)
			now, set := local.f.Surfaces[name][keyType]
			if was != "" && set && now != was {
				l.add(local.rel, problem.SurfaceType, 0, fmt.Sprintf("surfaces.%s: the local file changes the type from %s to %v", name, was, now),
					"a surface has one type; remove type from the local file, or declare a new surface")
				delete(f.Surfaces, name)
				cfg.invalidSurfaces = append(cfg.invalidSurfaces, name)
			}
		}
	}
	cfg.DefaultEnvironment = f.Defaults.Environment
	for _, t := range []struct {
		key string
		raw string
		to  *time.Duration
	}{{"call", f.Defaults.Timeouts.Call, &cfg.CallTimeout}, {"flow", f.Defaults.Timeouts.Flow, &cfg.FlowTimeout}} {
		if t.raw == "" {
			continue
		}
		d, err := time.ParseDuration(t.raw)
		if err != nil || d <= 0 {
			l.add(relOf("defaults", "timeouts", t.key), problem.ConfigKey, 0, fmt.Sprintf("defaults.timeouts.%s: want a positive duration such as 10s, got %q", t.key, t.raw), "write it as a Go duration, e.g. 30s or 10m")
			continue
		}
		*t.to = d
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
			l.add(relOf("surfaces", name), problem.SurfaceType, 0, fmt.Sprintf("surfaces.%s: type is required", name), "use one of "+typeNames(types))
			continue
		case t == nil:
			l.add(relOf("surfaces", name, keyType), problem.SurfaceType, 0, fmt.Sprintf("surfaces.%s: unknown surface type %q", name, typeName), "use one of "+typeNames(types))
			continue
		}
		if _, err := bind(&Surface{Name: name, Type: t}, decl, nil, true); err != nil {
			// The config file is to blame if its declaration fails alone.
			rel := relOf("surfaces", name)
			if _, err := bind(&Surface{Name: name, Type: t}, base.f.Surfaces[name], nil, true); err != nil {
				rel = base.rel
			}
			l.add(rel, problem.SurfaceInvalid, 0, fmt.Sprintf("surfaces.%s: %s", name, oneLine(err)),
				fmt.Sprintf("fix the declaration; a %s surface takes the keys its type declares", t.Name))
			cfg.invalidSurfaces = append(cfg.invalidSurfaces, name)
			continue
		}
		desc, _ := decl[keyDescription].(string)
		cfg.Surfaces[name] = &Surface{Name: name, Type: t, Description: desc}
	}
	if f.Defaults.Environment != "" {
		if _, ok := f.Environments[f.Defaults.Environment]; !ok {
			cfg.DefaultEnvironment = ""
			l.add(relOf("defaults", "environment"), problem.DefaultEnvironment, 0, fmt.Sprintf("defaults.environment: %q is not an environment", f.Defaults.Environment),
				"name one of the environments under environments:, or remove it")
		}
	}
	for _, env := range slices.Sorted(maps.Keys(f.Environments)) {
		cfg.Environments[env] = map[string]*Binding{}
		for _, name := range slices.Sorted(maps.Keys(f.Environments[env])) {
			where := fmt.Sprintf("environments.%s.%s", env, name)
			rel := relOf("environments", env, name)
			s, ok := cfg.Surfaces[name]
			if !ok {
				if _, declared := f.Surfaces[name]; !declared && !slices.Contains(cfg.invalidSurfaces, name) {
					l.add(rel, problem.BindingUndeclared, 0, fmt.Sprintf("%s: no surface %q is declared under surfaces", where, name),
						"declare it under surfaces:, or remove the binding")
				}
				continue
			}
			b, err := bind(s, f.Surfaces[name], f.Environments[env][name], false)
			if err != nil {
				// The config file is to blame if its binding fails alone,
				// short of what the local file may complete.
				if baseBinding, ok := base.f.Environments[env][name]; ok {
					if _, err := bind(s, base.f.Surfaces[name], baseBinding, true); err != nil {
						rel = base.rel
					}
				}
				l.add(rel, problem.BindingInvalid, 0, fmt.Sprintf("%s: %s", where, oneLine(err)),
					fmt.Sprintf("fix the binding; a %s surface takes the keys its type declares", s.Type.Name))
				continue
			}
			if b.Timeout == 0 {
				b.Timeout = cfg.CallTimeout
			}
			cfg.Environments[env][name] = b
		}
	}
	return cfg, l.problems
}

// loader collects the problems of loading the config files.
type loader struct {
	dir      string // the base name of the .assay/ directory
	problems []evidence.ProblemData
}

// source is one config file as read.
type source struct {
	rel string // the file relative to the repo root
	raw map[string]any
	f   file
}

// add records a problem in the file rel, at line if it is known.
func (l *loader) add(rel string, code problem.Code, line int, msg, hint string) {
	pos := syntax.Position{}
	if line > 0 {
		pos = syntax.MakePosition(&rel, int32(line), 0)
	}
	l.problems = append(l.problems, problem.New(code, rel, pos, msg, hint))
}

// read reads and strictly decodes one config file. It gives a nil source
// for an optional file that does not exist, and false when the file
// cannot be read as a config at all.
func (l *loader) read(assayDir, name string, required bool) (*source, bool) {
	src := &source{rel: path.Join(l.dir, name)}
	data, err := os.ReadFile(filepath.Join(assayDir, name))
	if err != nil {
		if !required && errors.Is(err, fs.ErrNotExist) {
			return nil, true
		}
		hint := "make it readable, or remove it"
		if required {
			hint = fmt.Sprintf("create %s with at least `version: %d`", src.rel, SupportedVersion)
		}
		l.add(src.rel, problem.ConfigSyntax, 0, fmt.Sprintf("reading config: %v", err), hint)
		return nil, false
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&src.f); err != nil && !errors.Is(err, io.EOF) {
		// A type error leaves the rest of the file decoded; any other error
		// leaves nothing to check.
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			l.add(src.rel, problem.ConfigSyntax, 0, err.Error(), "fix the YAML")
			return nil, false
		}
		for _, msg := range te.Errors {
			line, msg := yamlLine(msg)
			l.add(src.rel, problem.ConfigKey, line, msg, "see the engine reference for the keys config files take")
		}
	}
	var raw any
	_ = yaml.Unmarshal(data, &raw)
	src.raw, _ = plain(raw).(map[string]any)
	if src.raw == nil {
		src.raw = map[string]any{}
	}
	return src, true
}

// oneLine gives err's message on one line.
func oneLine(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}

// plain gives v with every mapping keyed by strings, so that it can be
// recorded as JSON.
func plain(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = plain(x)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[fmt.Sprint(k)] = plain(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = plain(x)
		}
		return out
	}
	return v
}

// has says whether m holds the key path keys.
func has(m map[string]any, keys ...string) bool {
	for i, k := range keys {
		v, ok := m[k]
		if !ok {
			return false
		}
		if i == len(keys)-1 {
			return true
		}
		if m, ok = v.(map[string]any); !ok {
			return false
		}
	}
	return true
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
// decodes the result. A partial bind checks a declaration on its own,
// without requiring what only a binding may give.
func bind(s *Surface, decl, binding map[string]any, partial bool) (*Binding, error) {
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
	c, err := decode(s.Type.Config, fields, partial)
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
