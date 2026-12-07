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
	"github.com/abellagonzalo/assay/internal/secret"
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
	// Secrets are the declared secrets by name.
	Secrets map[string]*Secret
	// RedactHeaders and RedactKeys are redact.headers and redact.keys: the
	// header names and the JSON and form keys whose values are redacted,
	// on top of the engine's own.
	RedactHeaders []string
	RedactKeys    []string
	// Files are the config files that contributed, relative to the repo
	// root, and Effective is what they say once merged.
	Files     []string
	Effective map[string]any

	// secretValues holds, by environment, the raw value each secret is
	// set to there, references and all; "" holds the top-level values. A
	// secret without a value there is unset.
	secretValues map[string]map[string]string

	// invalidSurfaces are the surfaces left out for a problem of their
	// own: their bindings are not undeclared.
	invalidSurfaces []string
}

// Secret is one declared secret.
type Secret struct {
	Name        string
	Description string
}

// SecretValue gives the raw value, references and all, that secret name
// is set to in env, and whether it is set there.
func (c *Config) SecretValue(env, name string) (string, bool) {
	if v, ok := c.secretValues[env][name]; ok {
		return v, v != ""
	}
	v, ok := c.secretValues[""][name]
	return v, ok && v != ""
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
	// Via, if set, is the tunnel the binding reaches its endpoint through:
	// its endpoint fields hold {endpoint}, which stands for the tunnel's
	// local address.
	Via *Via

	// fields are the merged fields Config was decoded from, references
	// and all.
	fields map[string]any
}

// Refs says whether the binding's fields hold a ${…} reference or a $${
// escape, so that Resolve must interpolate them.
func (b *Binding) Refs() bool {
	found := false
	walkStrings(b.fields, func(s string) string {
		found = found || secret.Has(s)
		return s
	})
	return found
}

// Resolve gives the binding's config with every string in its fields
// interpolated by interp and, when endpoint is not empty, {endpoint} in
// its endpoint fields replaced by endpoint, decoded anew. It gives the
// first error interp gives.
func (b *Binding) Resolve(interp func(string) (string, error), endpoint string) (any, error) {
	var first error
	fields, _ := walkStrings(b.fields, func(s string) string {
		// Every reference is resolved, also after one fails, so that each
		// failure is reported and each value is known to redaction.
		if !secret.Has(s) {
			return s
		}
		v, err := interp(s)
		if err != nil && first == nil {
			first = err
		}
		return v
	}).(map[string]any)
	if first != nil {
		return nil, first
	}
	if endpoint != "" {
		for _, key := range EndpointKeys(b.Surface.Type) {
			if v, ok := fields[key].(string); ok {
				fields[key] = strings.ReplaceAll(v, Placeholder, endpoint)
			}
		}
	}
	return decode(b.Surface.Type.Config, fields, false)
}

// walkStrings gives a copy of v with fn applied to every string in it.
func walkStrings(v any, fn func(string) string) any {
	switch v := v.(type) {
	case string:
		return fn(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = walkStrings(x, fn)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = walkStrings(x, fn)
		}
		return out
	}
	return v
}

// checkRefs gives an error for each string in v, under the key path at,
// that is not a valid config string.
func checkRefs(at string, v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		if err := secret.Check(v); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", at, err))
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = append(out, checkRefs(at+"."+k, v[k])...)
		}
	case []any:
		for i, x := range v {
			out = append(out, checkRefs(fmt.Sprintf("%s[%d]", at, i), x)...)
		}
	}
	return out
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
	Surfaces map[string]map[string]any `yaml:"surfaces"`
	Secrets  map[string]any            `yaml:"secrets"`
	Redact   struct {
		Headers []string `yaml:"headers"`
		Keys    []string `yaml:"keys"`
	} `yaml:"redact"`
	Environments map[string]environment `yaml:"environments"`
}

// environment is one environment in a config file: its bindings, by
// surface name, and the secrets it sets.
type environment struct {
	Secrets  map[string]any            `yaml:"secrets,omitempty"`
	Bindings map[string]map[string]any `yaml:",inline"`
}

// Engine keys every surface declaration or binding may hold besides its
// type's own fields.
const (
	keyType        = "type"
	keyDescription = "description"
	keyTimeout     = "timeout"
	keyVia         = "via"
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
//
// label is assayDir as problems cite it, such as ".assay".
func Load(assayDir, label string, types []*surface.Type) (*Config, []evidence.ProblemData) {
	l := &loader{dir: label}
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
	cfg.RedactHeaders, cfg.RedactKeys = f.Redact.Headers, f.Redact.Keys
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
		if bad := checkRefs("surfaces."+name, fieldsOf(decl)); bad != nil {
			for _, msg := range bad {
				l.add(relOf("surfaces", name), problem.SecretReference, 0, msg, referenceHint)
			}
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
		for _, name := range slices.Sorted(maps.Keys(f.Environments[env].Bindings)) {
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
			if bad := checkRefs(where, f.Environments[env].Bindings[name]); bad != nil {
				for _, msg := range bad {
					l.add(rel, problem.SecretReference, 0, msg, referenceHint)
				}
				continue
			}
			b, err := bind(s, f.Surfaces[name], f.Environments[env].Bindings[name], false)
			if err != nil {
				// The config file is to blame if its binding fails alone,
				// short of what the local file may complete.
				if baseBinding, ok := base.f.Environments[env].Bindings[name]; ok {
					if _, err := bind(s, base.f.Surfaces[name], baseBinding, true); err != nil {
						rel = base.rel
					}
				}
				code, hint := problem.BindingInvalid, fmt.Sprintf("fix the binding; a %s surface takes the keys its type declares", s.Type.Name)
				var pe *placeholderError
				if errors.As(err, &pe) {
					code, hint = problem.EndpointPlaceholder, pe.hint
				}
				l.add(rel, code, 0, fmt.Sprintf("%s: %s", where, oneLine(err)), hint)
				continue
			}
			if b.Timeout == 0 {
				b.Timeout = cfg.CallTimeout
			}
			cfg.Environments[env][name] = b
		}
	}
	l.loadSecrets(cfg, f, relOf)
	return cfg, l.problems
}

// Keys a secret given as a mapping may hold.
const keyValue = "value"

// loadSecrets reads the declared secrets and the values each environment
// sets them to into cfg. A secret is a string, its value, or a mapping
// with an optional value and description; an empty or missing value
// leaves it unset. An environment can set only declared secrets.
func (l *loader) loadSecrets(cfg *Config, f file, relOf func(...string) string) {
	cfg.Secrets = map[string]*Secret{}
	cfg.secretValues = map[string]map[string]string{"": {}}
	read := func(env, name string, raw any) {
		where, keys := "secrets."+name, []string{"secrets", name}
		if env != "" {
			where, keys = fmt.Sprintf("environments.%s.secrets.%s", env, name), []string{"environments", env, "secrets", name}
		}
		rel := relOf(keys...)
		value, desc, err := secretEntry(raw)
		if err != nil {
			l.add(rel, problem.ConfigKey, 0, fmt.Sprintf("%s: %v", where, err),
				`write the value as a string, or as { value: "…", description: "…" }`)
			return
		}
		if err := secret.Check(value); err != nil {
			l.add(rel, problem.SecretReference, 0, fmt.Sprintf("%s: %v", where, err), referenceHint)
			return
		}
		if env == "" {
			cfg.Secrets[name] = &Secret{Name: name, Description: desc}
		} else if _, declared := f.Secrets[name]; !declared {
			l.add(rel, problem.SecretUndeclared, 0, fmt.Sprintf("%s: no secret %q is declared under secrets", where, name),
				"declare it under secrets:, unset or with a default value, or remove it")
			return
		}
		cfg.secretValues[env][name] = value
	}
	for _, name := range slices.Sorted(maps.Keys(f.Secrets)) {
		read("", name, f.Secrets[name])
	}
	for _, env := range slices.Sorted(maps.Keys(f.Environments)) {
		cfg.secretValues[env] = map[string]string{}
		for _, name := range slices.Sorted(maps.Keys(f.Environments[env].Secrets)) {
			read(env, name, f.Environments[env].Secrets[name])
		}
	}
}

// referenceHint says how to write a reference.
const referenceHint = "write ${env:VAR}, ${cmd:command} or ${file:path}, or $${ for a literal ${"

// secretEntry reads a secret's entry: its value and description.
func secretEntry(raw any) (value, desc string, err error) {
	switch raw := raw.(type) {
	case nil:
		return "", "", nil
	case string:
		return raw, "", nil
	case map[string]any:
		for k, v := range raw {
			s, ok := v.(string)
			if v != nil && !ok {
				return "", "", fmt.Errorf("%s: want a string, got %v", k, v)
			}
			switch k {
			case keyValue:
				value = s
			case keyDescription:
				desc = s
			default:
				return "", "", fmt.Errorf("unknown key %s; a secret takes value and description", k)
			}
		}
		return value, desc, nil
	}
	return "", "", fmt.Errorf("want a string or a mapping, got %v", raw)
}

// loader collects the problems of loading the config files.
type loader struct {
	dir      string // the project directory as problems cite it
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
	fields := merge(fieldsOf(decl), binding)

	b := &Binding{Surface: s}
	if raw, ok := fields[keyTimeout]; ok {
		d, err := duration(raw)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("timeout: want a positive duration such as 10s, got %v", raw)
		}
		b.Timeout = d
		delete(fields, keyTimeout)
	}
	if raw, ok := fields[keyVia]; ok {
		if len(EndpointKeys(s.Type)) == 0 {
			return nil, fmt.Errorf("via: a %s surface has no endpoint field, so it cannot be reached through a tunnel", s.Type.Name)
		}
		v, err := parseVia(raw)
		if err != nil {
			return nil, fmt.Errorf("via: %w", err)
		}
		b.Via = v
		delete(fields, keyVia)
	}
	c, err := decode(s.Type.Config, fields, partial)
	if err != nil {
		return nil, err
	}
	if !partial {
		if err := checkPlaceholder(s.Type, fields, b.Via != nil); err != nil {
			return nil, err
		}
	}
	b.Config = c
	b.fields = fields
	return b, nil
}

// fieldsOf gives a surface declaration's fields: all but its type and
// description.
func fieldsOf(decl map[string]any) map[string]any {
	fields := map[string]any{}
	for k, v := range decl {
		if k != keyType && k != keyDescription {
			fields[k] = v
		}
	}
	return fields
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
