package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// LogRecord is the language-neutral record sent to a v5 log handler.
// The host applies source, level and secret filters before dispatch.
type LogRecord struct {
	Time         time.Time      `json:"time"`
	Level        string         `json:"level"`
	Source       string         `json:"source"`
	Message      string         `json:"message"`
	Attrs        map[string]any `json:"attrs,omitempty"`
	WorkflowName string         `json:"workflow,omitempty"`
	StepID       string         `json:"step_id,omitempty"`
	InvocationID string         `json:"invocation_id,omitempty"`
	RunID        string         `json:"run_id,omitempty"`
	StepRunID    string         `json:"step_run_id,omitempty"`
	Sequence     uint64         `json:"sequence,omitempty"`
}

// LogHandlerSession owns one configured destination. Close should flush pending writes.
type LogHandlerSession interface {
	Write(context.Context, LogRecord) error
	Close(context.Context) error
}

// LogHandler validates configuration and opens one session per destination.
type LogHandler[C any] struct {
	Validate func(context.Context, C) error
	Open     func(context.Context, C) (LogHandlerSession, error)
}

type registeredLog func(context.Context, json.RawMessage, bool) (LogHandlerSession, error)

// RegisterLogHandler registers an unqualified name in the plugin's namespace.
func RegisterLogHandler[C any](p *Plugin, name string, h LogHandler[C]) error {
	if p == nil || !actionIdentifier.MatchString(name) || h.Open == nil {
		return fmt.Errorf("invalid log handler %q or missing Open", name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.canRegister(name, p.logs); err != nil {
		return err
	}
	p.logs[name] = func(ctx context.Context, raw json.RawMessage, open bool) (LogHandlerSession, error) {
		c, err := decodeConfig[C](raw)
		if err != nil {
			return nil, err
		}
		if open {
			return h.Open(ctx, c)
		}
		if h.Validate != nil {
			return nil, h.Validate(ctx, c)
		}
		return nil, nil
	}
	return nil
}

func (p *Plugin) handleLog(ctx context.Context, req wireRequest) (any, error) {
	var params struct {
		Type    string
		With    json.RawMessage
		Session string
		Record  LogRecord
	}
	if err := decodeParams(req.Params, &params); err != nil {
		return nil, err
	}
	if req.Method == "log.validate" || req.Method == "log.open" {
		name, ok := strings.CutPrefix(params.Type, p.namespace+".")
		h := p.logs[name]
		if !ok || h == nil {
			return nil, fmt.Errorf("unknown log handler %q", params.Type)
		}
		s, err := h(ctx, params.With, req.Method == "log.open")
		if err != nil || req.Method == "log.validate" {
			return struct{}{}, err
		}
		if s == nil {
			return nil, fmt.Errorf("log handler returned no session")
		}
		if err := ctx.Err(); err != nil {
			// The host gave up on this request and will never learn the session ID.
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return nil, errors.Join(err, s.Close(closeCtx))
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.nextSession++
		id := fmt.Sprintf("log-%d", p.nextSession)
		p.logSessions[id] = s
		return map[string]string{"session": id}, nil
	}
	p.mu.Lock()
	s := p.logSessions[params.Session]
	if req.Method == "log.close" {
		delete(p.logSessions, params.Session)
	}
	p.mu.Unlock()
	if s == nil {
		return nil, fmt.Errorf("unknown log session %q", params.Session)
	}
	if req.Method == "log.close" {
		return struct{}{}, s.Close(ctx)
	}
	return struct{}{}, s.Write(ctx, params.Record)
}

var levels = map[string]slog.Level{
	"debug": slog.LevelDebug, "info": slog.LevelInfo, "notice": 2, "warn": slog.LevelWarn,
	"error": slog.LevelError, "crit": 12, "alert": 16, "emerg": 20,
}

// LogLevel maps a protocol level to its Go equivalent.
func LogLevel(name string) (slog.Level, bool) {
	level, ok := levels[name]
	return level, ok
}

// LevelName formats all eight Wuko levels, including the nonstandard slog levels.
func LevelName(level slog.Level) string {
	for name, n := range levels {
		if n == level {
			return strings.ToUpper(name)
		}
	}
	return level.String()
}

// SlogRecord keeps Wuko metadata separate from user-supplied attributes.
func (r LogRecord) SlogRecord() (slog.Record, error) {
	l, ok := LogLevel(r.Level)
	if !ok {
		return slog.Record{}, fmt.Errorf("invalid log level %q", r.Level)
	}
	rec := slog.NewRecord(r.Time, l, r.Message, 0)
	meta := []slog.Attr{slog.String("source", r.Source)}
	for _, v := range []struct{ k, v string }{{"workflow", r.WorkflowName}, {"step_id", r.StepID}, {"invocation_id", r.InvocationID}, {"run_id", r.RunID}, {"step_run_id", r.StepRunID}} {
		if v.v != "" {
			meta = append(meta, slog.String(v.k, v.v))
		}
	}
	if r.Sequence != 0 {
		meta = append(meta, slog.Uint64("sequence", r.Sequence))
	}
	rec.AddAttrs(slog.GroupAttrs("wuko", meta...))
	if len(r.Attrs) > 0 {
		attrs := make([]slog.Attr, 0, len(r.Attrs))
		for _, k := range sortedKeys(r.Attrs) {
			value := r.Attrs[k]
			if num, ok := value.(json.Number); ok {
				if i, err := num.Int64(); err == nil {
					value = i
				} else if strings.ContainsAny(string(num), ".eE") {
					if f, err := num.Float64(); err == nil {
						value = f
					}
				}
			}
			attrs = append(attrs, slog.Any(k, value))
		}
		rec.AddAttrs(slog.GroupAttrs("attrs", attrs...))
	}
	return rec, nil
}

type slogSession struct{ handler slog.Handler }

// NewSlogHandler adapts a standard handler. The caller retains ownership of its writer.
func NewSlogHandler(h slog.Handler) LogHandlerSession { return slogSession{h} }
func (s slogSession) Write(ctx context.Context, r LogRecord) error {
	rec, err := r.SlogRecord()
	if err != nil {
		return err
	}
	if !s.handler.Enabled(ctx, rec.Level) {
		return nil
	}
	return s.handler.Handle(ctx, rec)
}

func (slogSession) Close(context.Context) error { return nil }
