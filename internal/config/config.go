// Package config loads and validates .assay/config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// FileName is the name of the config file inside .assay/.
const FileName = "config.yaml"

// SupportedVersion is the only config version this engine understands.
const SupportedVersion = 1

// Config is the parsed project configuration.
type Config struct {
	Version int
}

type file struct {
	Version *int `yaml:"version"`
}

// Load reads and strictly validates the config file in assayDir: version is
// required and must be known, and unknown keys are errors.
func Load(assayDir string) (*Config, error) {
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
	return &Config{Version: *f.Version}, nil
}
