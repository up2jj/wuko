package engine

import (
	"context"

	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/workflow"
)

func (o *Options) configureLogs(ctx context.Context, d *workflow.Definition) error {
	parent := o.logs
	if parent == nil {
		parent = logging.FromContext(ctx)
	}
	var err error
	if parent == nil {
		o.logs, err = logging.New(ctx, d.Logging, logging.Options{Dir: o.RunDir, Stdout: o.Stdout, Stderr: o.Stderr, DryRun: o.DryRun})
	} else {
		o.logs, err = parent.Child(ctx, d.Logging)
	}
	return err
}

// Only lifecycle metadata belongs in automatic records. Commands, output,
// errors and user interface messages are deliberately excluded.
func logProgress(scope *logging.Scope, e ProgressEvent) {
	if !scope.Accepts(logging.Reporter) {
		return
	}
	switch e.Kind {
	case WorkflowStarted, WorkflowFinished, StepStarted, StepFinished, RetryScheduled:
	case BackgroundFinished, BackgroundSourceFailed:
		if e.Status != StatusFailed && e.Status != StatusTimedOut {
			return
		}
	default:
		return
	}
	level := "info"
	if e.Kind == RetryScheduled || e.Status == StatusCanceled {
		level = "warn"
	} else if e.Status.Unsuccessful() {
		level = "error"
	}
	a := map[string]any{"event": string(e.Kind), "status": string(e.Status), "depth": e.Depth}
	if e.StepID != "" {
		a["type"] = e.StepType
	}
	switch e.Kind {
	case WorkflowStarted:
		a["total"] = e.Total
	case WorkflowFinished:
		a["duration_ms"] = e.Duration.Milliseconds()
		a["succeeded"] = e.Stats.Succeeded
		a["failed"] = e.Stats.Failed
		a["skipped"] = e.Stats.Skipped
		a["retries"] = e.Stats.Retries
	case StepFinished:
		a["duration_ms"] = e.Duration.Milliseconds()
		a["attempts"] = e.Attempt
	case BackgroundFinished:
		a["duration_ms"] = e.Duration.Milliseconds()
	case RetryScheduled:
		a["attempt"] = e.Attempt
		a["max_attempts"] = e.MaxAttempts
		a["delay_ms"] = e.RetryDelay.Milliseconds()
	}
	scope.Event(sdk.LogRecord{Source: logging.Reporter, Time: e.Time, Level: level, Message: string(e.Kind), Attrs: a, WorkflowName: e.WorkflowName, StepID: e.StepID, StepRunID: string(e.StepRunID), RunID: string(e.RunID), InvocationID: string(e.InvocationID)})
}
