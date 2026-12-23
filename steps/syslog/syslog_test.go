package syslog

import (
	"context"
	"errors"
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/step"
)

func TestSyslogValidation(t *testing.T) {
	t.Parallel()
	for _, raw := range []map[string]any{
		{}, {"message": " "}, {"message": 42}, {"message": "ok", "tag": "bad\ntag"},
		{"message": "ok", "level": "loud"}, {"message": "ok", "facility": "local8"},
		{"message": "ok", "unknown": true}, {"message": step.DeferredValue{}, "level": "wrong"},
	} {
		if _, err := New(raw); err == nil {
			t.Errorf("accepted %#v", raw)
		}
	}
	deferred := step.DeferredValue{}
	steptest.Build(t, New, map[string]any{"message": deferred, "tag": deferred, "facility": deferred, "level": deferred})
}

func TestSyslogCanceled(t *testing.T) {
	t.Parallel()
	runner := steptest.Build(t, New, map[string]any{"message": "test"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runner.Run(ctx, step.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write: %v", err)
	}
}
