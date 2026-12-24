package logging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/up2jj/wuko/plugin/sdk"
)

// Plugins validates a declared handler and returns a lazy session opener.
type Plugins interface {
	PrepareLog(context.Context, string, map[string]any) (func(context.Context) (sdk.LogHandlerSession, error), error)
}

// Options supplies command-owned streams, plugin resolvers and overrides.
type Options struct {
	Stdout, Stderr  io.Writer
	Dir             string
	WorkflowPlugins func(context.Context) Plugins
	GlobalPlugins   Plugins
	Overrides       Config
	DryRun          bool
	RedirectStdout  bool
}

type session struct {
	Options
	global       Config
	mu           sync.Mutex // warnings and deferred errors
	bindMu       sync.Mutex // destination registry
	destinations map[string]*destination
	declared     map[string]bool // override names that reached a typed handler
	warned       map[string]bool
	failures     map[string]error
	seq          atomic.Uint64
}

type destination struct {
	name   string
	h      handler
	writer sdk.LogHandlerSession
}

// A disabled handler keeps its route, without a destination, so a child
// workflow can enable it with the plugins of the scope that declared it.
type route struct {
	*destination
	name    string
	h       handler
	plugins Plugins
}

// Scope owns a routing table and shares its destinations with child workflows.
type Scope struct {
	root   *session
	config Config // declared handlers, before command line overrides
	routes []route
}

type key struct{}

// WithScope shares an invocation with the engine and its nested workflows.
func WithScope(ctx context.Context, s *Scope) context.Context {
	return context.WithValue(ctx, key{}, s)
}

func FromContext(ctx context.Context) *Scope {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(key{}).(*Scope)
	return s
}

func New(ctx context.Context, c Config, o Options) (*Scope, error) {
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	root := &session{Options: o, global: c, destinations: map[string]*destination{}, declared: map[string]bool{}, warned: map[string]bool{}, failures: map[string]error{}}
	return (&Scope{root: root}).derive(ctx, c, true)
}

// Reopen rebinds the global handlers after an interactive picker has closed
// the previous run and reset its plugin manager. No writers may still be active.
func (s *Scope) Reopen(ctx context.Context) error {
	next, err := (&Scope{root: s.root}).derive(ctx, s.root.global, true)
	if err == nil {
		*s = *next
	}
	return err
}

func (s *Scope) Child(ctx context.Context, c Config) (*Scope, error) {
	if len(c.Handlers) == 0 && len(s.root.Overrides.Handlers) == 0 {
		return s, nil
	}
	return s.derive(ctx, c, false)
}

func (s *Scope) derive(ctx context.Context, c Config, global bool) (*Scope, error) {
	declared := map[string]map[string]any{}
	maps.Copy(declared, s.config.Handlers)
	for name, fields := range c.Handlers {
		declared[name] = overlay(declared[name], fields)
	}
	raw := maps.Clone(declared)
	for name, fields := range s.root.Overrides.Handlers {
		// A flag may override a field of a handler that only another workflow declares.
		if name != "default" && declared[name] == nil && fields["type"] == nil {
			continue
		}
		raw[name] = overlay(raw[name], fields)
	}
	child := &Scope{root: s.root, config: Config{Handlers: declared}}
	if len(raw) == 0 {
		raw["default"] = map[string]any{"type": "stderr"}
	}
	s.root.bindMu.Lock()
	for name := range raw {
		s.root.declared[name] = true
	}
	s.root.bindMu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		if !identifier.MatchString(name) {
			return nil, fmt.Errorf("invalid log handler name %q", name)
		}
		fields := raw[name]
		if name == "default" && fields["type"] == nil {
			fields = overlay(map[string]any{"type": "stderr"}, fields)
		}
		h, err := parse(fields)
		if err != nil {
			return nil, fmt.Errorf("logging.handlers.%s: %w", name, err)
		}
		if h.Path != "" {
			if !filepath.IsAbs(h.Path) {
				h.Path = filepath.Join(s.root.Dir, h.Path)
			}
			h.Path = filepath.Clean(h.Path)
			if slices.ContainsFunc(child.routes, func(other route) bool {
				return other.h.Path == h.Path && !reflect.DeepEqual(other.h.Rotation, h.Rotation)
			}) {
				return nil, fmt.Errorf("logging.handlers.%s: conflicting rotation settings for %s", name, h.Path)
			}
		}
		rt := route{name: name, h: h}
		if strings.Contains(h.Type, ".") {
			rt.plugins = s.pluginsFor(ctx, name, h.Type, global)
		}
		if h.Enabled {
			rt.destination, err = s.root.bind(ctx, name, h, rt.plugins)
			if err != nil {
				return nil, fmt.Errorf("logging.handlers.%s: %w", name, err)
			}
		}
		child.routes = append(child.routes, rt)
	}
	return child, nil
}

// An inherited handler keeps the plugins of the scope that declared it.
func (s *Scope) pluginsFor(ctx context.Context, name, kind string, global bool) Plugins {
	for _, parent := range s.routes {
		if parent.name == name && parent.h.Type == kind {
			return parent.plugins
		}
	}
	if !global && s.root.WorkflowPlugins != nil {
		return s.root.WorkflowPlugins(ctx)
	}
	return s.root.GlobalPlugins
}

func (s *session) bind(ctx context.Context, name string, h handler, plugins Plugins) (*destination, error) {
	// Reuse a session when a descendant changes only filters.
	identity := h
	identity.Level = ""
	identity.Sources = nil
	data, err := json.Marshal(identity)
	if err != nil {
		return nil, err
	}
	id := name + string(data)
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	if d := s.destinations[id]; d != nil {
		return d, nil
	}
	d := &destination{name: name, h: h}
	var output io.Writer
	var file *fileWriter
	switch h.Type {
	case "stderr":
		output = s.Stderr
	case "stdout":
		output = s.Stdout
		if s.RedirectStdout {
			output = s.Stderr
		}
	case "file":
		file = &fileWriter{path: h.Path, policy: h.Rotation, failed: func(err error) { s.failure(d, err, false) }}
		output = file
	case "syslog":
		d.writer = &systemWriter{tag: h.Tag, facility: h.Facility}
	default:
		if plugins == nil {
			return nil, fmt.Errorf("plugin handler %q unavailable", h.Type)
		}
		// Resolving a pinned release and starting the executable can take
		// longer than a single write, especially with a cold cache.
		validateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		open, err := plugins.PrepareLog(validateCtx, h.Type, h.With)
		if err != nil {
			return nil, err
		}
		d.writer = &queuedWriter{open: open, failed: func(err error) { s.failure(d, err, false) }}
	}
	if output != nil {
		opts := &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.LevelKey {
				if l, ok := a.Value.Any().(slog.Level); ok {
					return slog.String(a.Key, sdk.LevelName(l))
				}
			}
			return a
		}}
		var handler slog.Handler = slog.NewTextHandler(output, opts)
		if h.Format == "json" {
			handler = slog.NewJSONHandler(output, opts)
		}
		d.writer = sdk.NewSlogHandler(handler)
		if file != nil {
			d.writer = fileSession{d.writer, file}
		}
	}
	s.destinations[id] = d
	return d, nil
}

// Entry is an explicit log call shared by YAML and the script adapters.
type Entry struct {
	Message  string         `yaml:"message" json:"message"`
	Level    string         `yaml:"level,omitempty" json:"level,omitempty"`
	Handlers []string       `yaml:"handlers,omitempty" json:"handlers,omitempty"`
	Attrs    map[string]any `yaml:"attrs,omitempty" json:"attrs,omitempty"`
}

// Validate checks message fields before routing.
func (e Entry) Validate() error {
	if strings.TrimSpace(e.Message) == "" {
		return fmt.Errorf("log message is required")
	}
	if e.Level != "" {
		if _, ok := sdk.LogLevel(normalizeLevel(e.Level)); !ok {
			return fmt.Errorf("invalid log level %q", e.Level)
		}
	}
	if e.Handlers != nil && len(e.Handlers) == 0 {
		return fmt.Errorf("handlers must not be empty")
	}
	return nil
}

// Validate checks an explicit log message against the effective handler names.
func (s *Scope) Validate(e Entry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	for _, name := range e.Handlers {
		if !slices.ContainsFunc(s.routes, func(r route) bool { return r.name == name }) {
			return fmt.Errorf("unknown log handler %q", name)
		}
	}
	return nil
}

// Logger binds the host's immutable step identity and redactor to script and YAML calls.
type Logger struct {
	Scope    *Scope
	Identity sdk.LogRecord
	Redact   func(string) string
}

func (l Logger) Write(ctx context.Context, e Entry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.Scope == nil {
		return fmt.Errorf("logger unavailable")
	}
	if err := l.Scope.Validate(e); err != nil {
		return err
	}
	r := l.Identity
	r.Source = Step
	r.Message = e.Message
	r.Level = normalizeLevel(e.Level)
	r.Attrs = e.Attrs
	if r.Level == "" {
		r.Level = "info"
	}
	if l.Redact != nil {
		r.Message = l.Redact(r.Message)
		r.Attrs = redactMap(e.Attrs, l.Redact)
	}
	return l.Scope.emit(ctx, r, e.Handlers)
}

func redactMap(m map[string]any, redact func(string) string) map[string]any {
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[redact(k)] = redactValue(v, redact)
	}
	return result
}

func redactValue(v any, redact func(string) string) any {
	switch x := v.(type) {
	case string:
		return redact(x)
	case map[string]any:
		return redactMap(x, redact)
	case []any:
		a := make([]any, len(x))
		for i, sub := range x {
			a[i] = redactValue(sub, redact)
		}
		return a
	default:
		return v
	}
}

func (s *Scope) Event(r sdk.LogRecord) {
	if s != nil {
		_ = s.emit(context.Background(), r, nil)
	}
}

func (rt route) matches(r sdk.LogRecord, names []string) bool {
	l, _ := sdk.LogLevel(r.Level)
	threshold, _ := sdk.LogLevel(rt.h.Level)
	return rt.h.Enabled && l >= threshold && slices.Contains(rt.h.Sources, r.Source) && (names == nil || slices.Contains(names, rt.name))
}

func (s *Scope) emit(ctx context.Context, r sdk.LogRecord, names []string) error {
	if s.root.DryRun {
		return nil
	}
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	if r.Sequence == 0 {
		r.Sequence = s.root.seq.Add(1)
	}
	var result error
	for _, target := range s.routes {
		h := target.h
		if !target.matches(r, names) {
			continue
		}
		if s.root.RedirectStdout && h.Type == "stdout" && slices.ContainsFunc(s.routes, func(other route) bool {
			return other.h.Type == "stderr" && other.h.Format == h.Format && other.h.OnError == h.OnError && other.matches(r, names)
		}) {
			continue
		}
		if err := target.writer.Write(ctx, r); err != nil {
			result = errors.Join(result, s.root.failure(target.destination, err, r.Source == Step))
		}
	}
	return result
}

func (s *session) failure(d *destination, err error, explicit bool) error {
	err = fmt.Errorf("log handler %s (%s): %w", d.name, d.h.Type, err)
	if explicit && d.h.OnError == "fail" {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.h.OnError == "fail" {
		if s.failures[d.name] == nil {
			s.failures[d.name] = err
		}
	} else if !s.warned[d.name] {
		s.warned[d.name] = true
		fmt.Fprintln(s.Stderr, "Warning:", err)
	}
	return nil
}

// Close drains all destinations once at the invocation boundary, never on a child return.
func (s *Scope) Close(ctx context.Context) error {
	root := s.root
	root.bindMu.Lock()
	dest := root.destinations
	root.destinations = map[string]*destination{}
	root.bindMu.Unlock()
	// One slow destination must not use up the deadline of the others.
	var wg sync.WaitGroup
	for _, d := range dest {
		wg.Go(func() {
			if err := d.writer.Close(ctx); err != nil {
				root.failure(d, err, false)
			}
		})
	}
	wg.Wait()
	return s.TakeFailures()
}

// TakeFailures returns and clears the deferred errors of on_error: fail handlers,
// so a long-lived scheduler can report them after each occurrence.
func (s *Scope) TakeFailures() error {
	if s == nil {
		return nil
	}
	root := s.root
	root.mu.Lock()
	defer root.mu.Unlock()
	var result error
	for _, name := range slices.Sorted(maps.Keys(root.failures)) {
		result = errors.Join(result, root.failures[name])
	}
	clear(root.failures)
	return result
}

// UnusedOverrides names the command line overrides that matched no handler.
func (s *Scope) UnusedOverrides() []string {
	s.root.bindMu.Lock()
	defer s.root.bindMu.Unlock()
	var names []string
	for _, name := range slices.Sorted(maps.Keys(s.root.Overrides.Handlers)) {
		if !s.root.declared[name] {
			names = append(names, name)
		}
	}
	return names
}

func (s *Scope) Accepts(source string) bool {
	if s == nil || s.root.DryRun {
		return false
	}
	for _, r := range s.routes {
		if r.h.Enabled && slices.Contains(r.h.Sources, source) {
			return true
		}
	}
	return false
}
