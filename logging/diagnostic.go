package logging

import (
	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/plugin/sdk"
)

func (scope *Scope) Diagnostic(e diagnostic.Event) {
	if !scope.Accepts(Diagnostic) {
		return
	}
	attrs := map[string]any{"phase": string(e.Phase), "status": string(e.Status), "duration_ms": e.Duration.Milliseconds()}
	for _, a := range e.Attributes {
		attrs[a.Key] = a.Value
	}
	level := "debug"
	if e.Status == diagnostic.StatusFailed {
		level = "error"
	}
	msg := e.Message
	if msg == "" {
		msg = string(e.Phase)
	}
	scope.Event(sdk.LogRecord{Level: level, Time: e.Time, Source: Diagnostic, Message: msg, Attrs: attrs, WorkflowName: e.WorkflowName, StepID: e.StepID, StepRunID: string(e.StepRunID), InvocationID: string(e.InvocationID), RunID: string(e.RunID)})
}
