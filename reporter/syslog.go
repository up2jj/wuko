package reporter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/syslog"
	"github.com/up2jj/wuko/workflow"
)

// syslogCooldown limits how often a stalled daemon can delay the workflow.
const syslogCooldown = 30 * time.Second

// Syslog records lifecycle metadata on the local host. Use one per reporting session.
type Syslog struct {
	tag, facility string
	firstErr      error
	pausedUntil   time.Time
	// failureLogged keeps one failed run or scheduled occurrence from being recorded twice.
	failureLogged bool
}

func (s *Syslog) Configure(config workflow.ReporterConfig) {
	s.tag, s.facility = config.Tag, config.Facility
}

// Diagnostic records scheduled occurrences that fail before the engine emits a workflow event.
// It never includes free-form messages, errors or attributes.
func (s *Syslog) Diagnostic(event diagnostic.Event) {
	if event.Phase != diagnostic.PhaseSchedule {
		return
	}
	switch event.Status {
	case diagnostic.StatusDetail:
		// The scheduler is waiting for its next occurrence.
		s.failureLogged = false
	case diagnostic.StatusFailed:
		if !s.failureLogged {
			s.failureLogged = true
			s.write(context.Background(), engine.StatusFailed, false, fmt.Sprintf("event=schedule_failed workflow=%q status=%s invocation_id=%s sequence=%d",
				event.WorkflowName, engine.StatusFailed, event.InvocationID, event.Sequence))
		}
	}
}

func (s *Syslog) Progress(event engine.ProgressEvent) {
	if event.Hidden() {
		return
	}
	switch event.Kind {
	case engine.WorkflowStarted, engine.WorkflowFinished, engine.StepStarted, engine.StepFinished, engine.RetryScheduled:
	case engine.BackgroundFinished, engine.BackgroundSourceFailed:
		// Registration already logged a successful step. Stopping a background job cancels it.
		if event.Status != engine.StatusFailed && event.Status != engine.StatusTimedOut {
			return
		}
	default:
		return
	}
	// Only include explicit metadata. Errors, outputs and UI text can contain user data.
	message := fmt.Sprintf("event=%s workflow=%q status=%s invocation_id=%s run_id=%s sequence=%d depth=%d",
		event.Kind, event.WorkflowName, event.Status, event.InvocationID, event.RunID, event.Sequence, event.Depth)
	if event.StepID != "" {
		message += fmt.Sprintf(" step=%q type=%q step_run_id=%s", event.StepID, event.StepType, event.StepRunID)
	}
	switch event.Kind {
	case engine.WorkflowStarted:
		message += fmt.Sprintf(" total=%d", event.Total)
	case engine.WorkflowFinished:
		message += fmt.Sprintf(" duration_ms=%d succeeded=%d failed=%d skipped=%d retries=%d",
			event.Duration.Milliseconds(), event.Stats.Succeeded, event.Stats.Failed, event.Stats.Skipped, event.Stats.Retries)
		if event.Depth == 0 && event.Status.Unsuccessful() {
			s.failureLogged = true
		}
	case engine.StepFinished:
		message += fmt.Sprintf(" duration_ms=%d attempts=%d", event.Duration.Milliseconds(), event.Attempt)
	case engine.BackgroundFinished:
		message += fmt.Sprintf(" duration_ms=%d", event.Duration.Milliseconds())
	case engine.RetryScheduled:
		message += fmt.Sprintf(" attempt=%d max_attempts=%d delay_ms=%d", event.Attempt, event.MaxAttempts, event.RetryDelay.Milliseconds())
	}
	s.write(context.Background(), event.Status, event.Kind == engine.RetryScheduled, message)
}

func (s *Syslog) write(ctx context.Context, status engine.ExecutionStatus, retry bool, message string) {
	if time.Now().Before(s.pausedUntil) {
		return
	}
	level := "info"
	switch {
	case retry || status == engine.StatusCanceled:
		level = "warning"
	case status.Unsuccessful():
		level = "err"
	}
	err := syslog.Write(ctx, cmp.Or(s.tag, syslog.DefaultTag), cmp.Or(s.facility, syslog.DefaultFacility), level, message)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		s.pausedUntil = time.Now().Add(syslogCooldown)
	}
	if err != nil && s.firstErr == nil {
		s.firstErr = err
	}
}

func (s *Syslog) Finish(ctx context.Context, outcome Outcome) error {
	// Loading and preflight can fail before the engine emits a workflow event.
	if !outcome.DryRun && outcome.Status.Unsuccessful() && !s.failureLogged {
		s.write(ctx, outcome.Status, false, fmt.Sprintf("event=invocation_finished workflow=%q status=%s invocation_id=%s duration_ms=%d",
			outcome.WorkflowName, outcome.Status, outcome.InvocationID, outcome.Duration.Milliseconds()))
	}
	return s.firstErr
}
