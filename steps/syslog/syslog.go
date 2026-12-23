// Package syslog implements explicit messages to the host system log.
package syslog

import (
	"context"
	"fmt"
	"strings"

	"github.com/up2jj/wuko/internal/syslog"
	"github.com/up2jj/wuko/step"
)

type Config struct {
	Message  string `yaml:"message"`
	Tag      string `yaml:"tag,omitempty"`
	Facility string `yaml:"facility,omitempty"`
	Level    string `yaml:"level,omitempty"`
}

type Runner struct{ config Config }

func Register(registry *step.Registry) error {
	return registry.RegisterDefinition("syslog", step.Registration{Builder: New, Config: Config{}, Outputs: step.ClosedOutputs()})
}

func New(raw map[string]any) (step.Runner, error) {
	config := Config{Tag: syslog.DefaultTag, Facility: syslog.DefaultFacility, Level: "info"}
	if err := step.DecodeConfig(raw, &config); err != nil {
		return nil, err
	}
	for _, name := range []string{"message", "tag", "facility", "level"} {
		if value, ok := raw[name]; ok && step.ConfigKnown(raw, name) {
			if err := step.CheckBindingType(Config{}, []string{name}, value); err != nil {
				return nil, err
			}
		}
	}
	if step.ConfigKnown(raw, "message") && strings.TrimSpace(config.Message) == "" {
		return nil, fmt.Errorf("message is required")
	}
	if step.ConfigKnown(raw, "tag") {
		if err := syslog.ValidateTag(config.Tag); err != nil {
			return nil, err
		}
	}
	if step.ConfigKnown(raw, "facility") {
		if err := syslog.ValidateFacility(config.Facility); err != nil {
			return nil, err
		}
	}
	if step.ConfigKnown(raw, "level") {
		if err := syslog.ValidateLevel(config.Level); err != nil {
			return nil, err
		}
	}
	return &Runner{config: config}, nil
}

func (runner *Runner) Run(ctx context.Context, request step.Request) (step.Result, error) {
	config := runner.config
	if request.Redact != nil {
		config.Message = request.Redact(config.Message)
		config.Tag = request.Redact(config.Tag)
	}
	return step.Result{}, syslog.Write(ctx, config.Tag, config.Facility, config.Level, config.Message)
}
