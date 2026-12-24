package logging_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/up2jj/wuko/internal/testhome"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin/plugintest"
	"github.com/up2jj/wuko/plugin/sdk"
)

func TestMain(m *testing.M) { testhome.Run(m) }

type recordingSession struct {
	sdk.LogHandlerSession
	closed *atomic.Int32
}

func (s recordingSession) Close(ctx context.Context) error {
	s.closed.Add(1)
	return s.LogHandlerSession.Close(ctx)
}

func TestPluginLogSession(t *testing.T) {
	t.Parallel()
	p, err := sdk.New("acme")
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	var opens, closes, validations atomic.Int32
	type config struct {
		Stream string `json:"stream"`
	}
	err = sdk.RegisterLogHandler(p, "collector", sdk.LogHandler[config]{
		Validate: func(ctx context.Context, c config) error {
			validations.Add(1)
			if c.Stream != "audit" {
				return errors.New("unknown stream")
			}
			return nil
		},
		Open: func(ctx context.Context, c config) (sdk.LogHandlerSession, error) {
			opens.Add(1)
			return recordingSession{sdk.NewSlogHandler(slog.NewJSONHandler(&data, nil)), &closes}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := plugintest.Connect(t, p)
	ctx := t.Context()
	s, err := logging.New(ctx, logging.Config{Handlers: map[string]map[string]any{
		"audit": {"type": "acme.collector", "sources": []string{"step", "reporter"}, "level": "warn", "on_error": "fail", "with": map[string]any{"stream": "audit"}},
	}}, logging.Options{GlobalPlugins: m})
	if err != nil {
		t.Fatal(err)
	}
	log := logging.Logger{Scope: s, Identity: sdk.LogRecord{StepID: "deploy"}, Redact: func(s string) string { return strings.ReplaceAll(s, "secret", "MASK") }}
	if err := log.Write(ctx, logging.Entry{Message: "filtered"}); err != nil {
		t.Fatal(err)
	}
	s.Event(sdk.LogRecord{Level: "crit", Source: "diagnostic", Message: "filtered"})
	if opens.Load() != 0 || validations.Load() != 1 {
		t.Fatal("session opened before a matching entry")
	}
	s.Event(sdk.LogRecord{Level: "warn", Source: "reporter", Message: "first"})
	log.Scope, err = s.Child(ctx, logging.Config{Handlers: map[string]map[string]any{"audit": {"level": "notice"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Write(ctx, logging.Entry{Level: "notice", Message: "secret", Attrs: map[string]any{"id": 42, "nested": []any{"secret"}}, Handlers: []string{"audit"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if opens.Load() != 1 || closes.Load() != 1 || validations.Load() != 1 {
		t.Errorf("opens %d, closes %d, validations %d", opens.Load(), closes.Load(), validations.Load())
	}
	got := data.String()
	if strings.Contains(got, "secret") || strings.Contains(got, "filtered") || strings.Count(got, "\n") != 2 || strings.Index(got, "first") > strings.Index(got, "MASK") {
		t.Fatal(got)
	}
	for _, part := range []string{"first", `"step_id":"deploy"`, `"msg":"MASK"`, `"id":42`, `"nested":["MASK"]`} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %s in %s", part, got)
		}
	}
}
