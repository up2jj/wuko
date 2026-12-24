package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"
)

func TestLogHandlerRequiresV5(t *testing.T) {
	t.Parallel()
	for _, version := range []string{ProtocolV3, ProtocolV4, Protocol} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			for _, register := range []bool{false, true} {
				p, err := New("acme")
				if err != nil {
					t.Fatal(err)
				}
				if register {
					h := LogHandler[struct{}]{Open: func(context.Context, struct{}) (LogHandlerSession, error) {
						return nil, errors.New("not opened during initialization")
					}}
					if err := RegisterLogHandler(p, "collector", h); err != nil {
						t.Fatal(err)
					}
					if err := RegisterLogHandler(p, "collector", h); err == nil {
						t.Fatal("duplicate handler")
					}
					if err := RegisterStep(p, "collector", StepHandler[struct{}]{Run: func(context.Context, RunRequest[struct{}]) (Result, error) { return Result{}, nil }}); err == nil {
						t.Fatal("step shadows handler")
					}
				}
				raw, err := json.Marshal(map[string]string{"protocol": version})
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.dispatch(t.Context(), wireRequest{Method: "initialize", Params: raw}, &peer{})
				if (err != nil) != (register && version != Protocol) {
					t.Fatalf("register=%v protocol=%s error=%v", register, version, err)
				}
			}
		})
	}
}

type captureSlog struct {
	slog.Handler
	record slog.Record
	err    error
}

func (h *captureSlog) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureSlog) Handle(_ context.Context, r slog.Record) error {
	h.record = r.Clone()
	return h.err
}

func TestSlogAdapter(t *testing.T) {
	t.Parallel()
	h := &captureSlog{err: errors.New("delivery")}
	session := NewSlogHandler(h)
	for i, name := range []string{"debug", "info", "notice", "warn", "error", "crit", "alert", "emerg"} {
		r := LogRecord{Time: time.Now(), Level: name, Message: "msg", Source: "step", StepID: "demo", Attrs: map[string]any{"count": json.Number("42"), "success": true}}
		if err := session.Write(t.Context(), r); !errors.Is(err, h.err) {
			t.Fatalf("write: %v", err)
		}
		got := h.record
		if got.Time != r.Time || got.Level != []slog.Level{-4, 0, 2, 4, 8, 12, 16, 20}[i] || got.Message != r.Message {
			t.Fatal(got)
		}
		groups := map[string]map[string]slog.Value{}
		got.Attrs(func(a slog.Attr) bool {
			groups[a.Key] = map[string]slog.Value{}
			for _, v := range a.Value.Group() {
				groups[a.Key][v.Key] = v.Value
			}
			return true
		})
		if groups["wuko"]["source"].String() != r.Source || groups["wuko"]["step_id"].String() != r.StepID || groups["attrs"]["count"].Any() != int64(42) || groups["attrs"]["success"].Any() != true {
			t.Fatal(groups)
		}
	}
}
