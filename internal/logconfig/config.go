// Package logconfig defines the raw YAML shape shared by loader and runtime.
package logconfig

// Config keeps field presence until the enclosing workflow and CLI overlays are known.
type Config struct {
	Handlers map[string]map[string]any `yaml:"handlers,omitempty"`
}
