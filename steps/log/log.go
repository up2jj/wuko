// Package log implements the structured log step.
package log

import (
	"context"

	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/step"
)

type Runner struct {
	entry    logging.Entry
	deferred bool
}

func Register(registry *step.Registry) error {
	return registry.RegisterDefinition("log", step.Registration{Builder: New, Config: logging.Entry{}, Outputs: step.ClosedOutputs()})
}

func New(raw map[string]any) (step.Runner, error) {
	var e logging.Entry
	if err := step.DecodeConfig(raw, &e); err != nil {
		return nil, err
	}
	for _, name := range []string{"message", "level"} {
		if v, ok := raw[name]; ok && step.ConfigKnown(raw, name) {
			if err := step.CheckBindingType(logging.Entry{}, []string{name}, v); err != nil {
				return nil, err
			}
		}
	}
	known := e
	if !step.ConfigKnown(raw, "message") {
		known.Message = "deferred"
	}
	if !step.ConfigKnown(raw, "level") {
		known.Level = ""
	}
	if !step.ConfigKnown(raw, "handlers") {
		known.Handlers = nil
	}
	if err := known.Validate(); err != nil {
		return nil, err
	}
	return &Runner{e, !step.ConfigKnown(raw, "handlers")}, nil
}

func (r *Runner) Validate(_ context.Context, req step.Request) error {
	if r.deferred || req.Logger.Scope == nil {
		return nil
	}
	return req.Logger.Scope.Validate(logging.Entry{Message: "validate", Handlers: r.entry.Handlers})
}

func (r *Runner) Run(ctx context.Context, req step.Request) (step.Result, error) {
	return step.Result{}, req.Logger.Write(ctx, r.entry)
}
