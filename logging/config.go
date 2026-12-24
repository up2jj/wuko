// Package logging routes structured Wuko records to configured destinations.
package logging

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/up2jj/wuko/internal/logconfig"
	"github.com/up2jj/wuko/internal/syslog"
	"github.com/up2jj/wuko/internal/yamlstrict"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/process"
)

const (
	Step       = "step"
	Reporter   = "reporter"
	Diagnostic = "diagnostic"
)

type Config = logconfig.Config

type handler struct {
	Type     string         `yaml:"type"`
	Enabled  bool           `yaml:"enabled"`
	Level    string         `yaml:"level"`
	Sources  []string       `yaml:"sources"`
	Format   string         `yaml:"format"`
	Path     string         `yaml:"path"`
	Tag      string         `yaml:"tag"`
	Facility string         `yaml:"facility"`
	OnError  string         `yaml:"on_error"`
	Rotation *rotation      `yaml:"rotation"`
	With     map[string]any `yaml:"with"`
}

type rotation struct {
	MaxSize    string        `yaml:"max_size"`
	Interval   time.Duration `yaml:"interval"`
	MaxBackups int           `yaml:"max_backups"`
	MaxAge     time.Duration `yaml:"max_age"`
	Compress   bool          `yaml:"compress"`
	bytes      int64
}

var identifier = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_-]*$")

func normalizeLevel(s string) string {
	switch s {
	case "warning":
		return "warn"
	case "err":
		return "error"
	}
	return s
}

// Overrides parses one assignment per flag, preserving commas and equals in paths.
func Overrides(flags []string) (Config, error) {
	c := Config{Handlers: map[string]map[string]any{}}
	for _, f := range flags {
		key, value, ok := strings.Cut(f, "=")
		name, field, hasField := strings.Cut(key, ".")
		if !ok || !hasField || !identifier.MatchString(name) || field == "" {
			return Config{}, fmt.Errorf("--log requires NAME.FIELD=VALUE")
		}
		if c.Handlers[name] == nil {
			c.Handlers[name] = map[string]any{}
		}
		dst := c.Handlers[name]
		if prefix, sub, nested := strings.Cut(field, "."); nested {
			if (prefix != "rotation" && prefix != "with") || sub == "" {
				return Config{}, fmt.Errorf("unknown --log field %q", field)
			}
			if dst[prefix] == nil {
				dst[prefix] = map[string]any{}
			}
			nested, ok := dst[prefix].(map[string]any)
			if !ok {
				return Config{}, fmt.Errorf("invalid --log %s configuration", prefix)
			}
			dst = nested
			if prefix == "with" {
				dst[sub] = value
				continue
			}
			field = sub
		}
		if field == "with" || field == "rotation" {
			return Config{}, fmt.Errorf("--log requires a field under %s", field)
		}
		var v any = value
		var err error
		switch field {
		case "sources":
			v = strings.Split(value, ",")
		case "enabled", "compress":
			v, err = strconv.ParseBool(value)
		case "max_backups":
			v, err = strconv.Atoi(value)
		}
		if err != nil {
			return Config{}, fmt.Errorf("invalid --log %s: %w", key, err)
		}
		dst[field] = v
	}
	return c, nil
}

func overlay(base, extra map[string]any) map[string]any {
	result := maps.Clone(base)
	if result == nil {
		result = map[string]any{}
	}
	for k, v := range extra {
		if nested, ok := v.(map[string]any); ok {
			parent, _ := base[k].(map[string]any)
			v = overlay(parent, nested)
		}
		result[k] = v
	}
	return result
}

func parse(raw map[string]any) (handler, error) {
	h := handler{Enabled: true, Level: "info", Format: "text", OnError: "warn", Sources: []string{Step}, Tag: syslog.DefaultTag, Facility: syslog.DefaultFacility}
	if err := yamlstrict.Convert(raw, &h); err != nil {
		return h, err
	}
	h.Level = normalizeLevel(h.Level)
	if _, ok := sdk.LogLevel(h.Level); !ok {
		return h, fmt.Errorf("invalid level %q", h.Level)
	}
	if h.OnError != "warn" && h.OnError != "fail" {
		return h, fmt.Errorf("on_error must be warn or fail")
	}
	if len(h.Sources) == 0 {
		return h, fmt.Errorf("sources must not be empty")
	}
	for _, s := range h.Sources {
		if s != Step && s != Reporter && s != Diagnostic {
			return h, fmt.Errorf("invalid source %q", s)
		}
	}
	if h.Format != "text" && h.Format != "json" {
		return h, fmt.Errorf("format must be text or json")
	}
	if h.Type != "file" && (h.Path != "" || h.Rotation != nil) {
		return h, fmt.Errorf("path and rotation require type file")
	}
	if h.Type != "syslog" && (raw["tag"] != nil || raw["facility"] != nil) {
		return h, fmt.Errorf("tag and facility require type syslog")
	}
	if !strings.Contains(h.Type, ".") && h.With != nil {
		return h, fmt.Errorf("with requires a plugin handler")
	}
	switch h.Type {
	case "stderr", "stdout":
	case "file":
		if strings.TrimSpace(h.Path) == "" {
			return h, fmt.Errorf("file handler requires path")
		}
		if r := h.Rotation; r != nil {
			var err error
			r.bytes, err = process.ParseCaptureLimit(r.MaxSize)
			if err != nil {
				return h, fmt.Errorf("max_size: %w", err)
			}
			if r.bytes == 0 && r.Interval == 0 || r.Interval < 0 || r.MaxAge < 0 || r.MaxBackups < 0 {
				return h, fmt.Errorf("rotation requires positive max_size or interval and nonnegative limits")
			}
		}
	case "syslog":
		if h.Format != "text" {
			return h, fmt.Errorf("syslog requires text format")
		}
		if err := syslog.ValidateTag(h.Tag); err != nil {
			return h, err
		}
		if err := syslog.ValidateFacility(h.Facility); err != nil {
			return h, err
		}
	default:
		if !strings.Contains(h.Type, ".") {
			return h, fmt.Errorf("unknown handler type %q", h.Type)
		}
		if raw["format"] != nil {
			return h, fmt.Errorf("plugin handlers receive structured records")
		}
	}
	return h, nil
}
