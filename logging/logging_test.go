package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/plugin/sdk"
)

func TestLevelsAndFilters(t *testing.T) {
	t.Parallel()
	levels := []string{"debug", "info", "notice", "warn", "error", "crit", "alert", "emerg"}
	for i, min := range levels {
		t.Run(min, func(t *testing.T) {
			t.Parallel()
			var out, errOut bytes.Buffer
			c := Config{Handlers: map[string]map[string]any{
				"console":   {"type": "stderr", "level": min},
				"json":      {"type": "stdout", "level": min, "format": "json"},
				"automatic": {"type": "stdout", "sources": []string{Reporter}, "level": "emerg"},
			}}
			s, err := New(t.Context(), c, Options{Stdout: &out, Stderr: &errOut})
			if err != nil {
				t.Fatal(err)
			}
			for j, level := range levels {
				out.Reset()
				errOut.Reset()
				err = (Logger{Scope: s}).Write(t.Context(), Entry{Message: "msg", Level: level, Attrs: map[string]any{"k": true}})
				if err != nil {
					t.Fatal(err)
				}
				if i > j {
					if out.Len()+errOut.Len() != 0 {
						t.Fatal("threshold bypassed")
					}
					continue
				}
				var obj struct {
					Level string
					Attrs map[string]bool
				}
				if err := json.Unmarshal(out.Bytes(), &obj); err != nil || obj.Level != strings.ToUpper(level) || !obj.Attrs["k"] || !strings.Contains(errOut.String(), "level="+obj.Level+" ") {
					t.Fatalf("level %s: %s %s %v", level, out.String(), errOut.String(), err)
				}
			}
		})
	}
}

func TestScopeInheritanceAndSelection(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	flags, err := Overrides([]string{"file.level=notice", "file.type=stdout"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := New(t.Context(), Config{Handlers: map[string]map[string]any{
		"audit": {"type": "stderr", "format": "json", "sources": []string{Step, Reporter}},
		"file":  {"type": "stderr", "level": "debug"},
	}}, Options{Stdout: &stdout, Stderr: &stderr, Overrides: flags})
	if err != nil {
		t.Fatal(err)
	}
	child, err := parent.Child(t.Context(), Config{Handlers: map[string]map[string]any{
		"audit": {"level": "warn", "sources": []string{Step}}, "file": {"level": "emerg"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range []*Scope{parent, child, parent} {
		log := Logger{Scope: s}
		for _, e := range []Entry{{Message: fmt.Sprint("info", i)}, {Message: "notice", Level: "notice", Handlers: []string{"file", "file"}}, {Message: "warn", Level: "warning", Handlers: []string{"audit"}}} {
			if err := log.Write(t.Context(), e); err != nil {
				t.Fatal(err)
			}
		}
		s.Event(sdk.LogRecord{Source: Reporter, Level: "error", Message: "automatic"})
	}
	if strings.Contains(stderr.String(), "info1") || strings.Count(stderr.String(), `"msg":"info`) != 2 || strings.Count(stderr.String(), "automatic") != 2 || strings.Count(stderr.String(), `"msg":"warn"`) != 3 || strings.Count(stdout.String(), "msg=notice") != 3 || strings.Count(stdout.String(), "\n") != 3 {
		t.Fatalf("stdout=%s stderr=%s", stdout.String(), stderr.String())
	}
	for _, names := range [][]string{{}, {"unknown"}} {
		if err := child.Validate(Entry{Message: "hi", Handlers: names}); err == nil {
			t.Errorf("accepted %v", names)
		}
	}
}

func TestDeliveryFailure(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"warn", "fail"} {
		var out, warn bytes.Buffer
		s, err := New(t.Context(), Config{Handlers: map[string]map[string]any{
			"broken": {"type": "file", "path": t.TempDir(), "on_error": policy, "sources": []string{Step, Reporter}},
			"other":  {"type": "stdout"},
		}}, Options{Stdout: &out, Stderr: &warn})
		if err != nil {
			t.Fatal(err)
		}
		err = (Logger{Scope: s}).Write(t.Context(), Entry{Message: "still delivered"})
		if (err != nil) != (policy == "fail") || !strings.Contains(out.String(), "still delivered") {
			t.Fatalf("%v %s", err, out.String())
		}
		for range 4 {
			s.Event(sdk.LogRecord{Source: Reporter, Level: "info", Message: "event"})
		}
		err = s.Close(t.Context())
		if (err != nil) != (policy == "fail") || strings.Count(warn.String(), "Warning:") != map[string]int{"warn": 1, "fail": 0}[policy] {
			t.Fatalf("%s %v", warn.String(), err)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	t.Parallel()
	for _, fields := range []map[string]any{
		{"type": "syslog", "format": "json"}, {"type": "stdout", "facility": "user"}, {"type": "file", "path": "log", "rotation": map[string]any{"interval": "-1s"}}, {"type": "stdout", "level": "no"}, {"type": "stderr", "sources": []string{"other"}}, {"type": "stderr", "on_error": "ignore"}, {"type": "stderr", "typo": 1},
	} {
		if _, err := parse(fields); err == nil {
			t.Errorf("accepted %+v", fields)
		}
	}
	for _, args := range [][]string{{"bad"}, {"x.with=42", "x.with.k=foo"}, {"x.enabled=nope"}} {
		if _, err := Overrides(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestOverrideForHandlerOfAnotherWorkflow(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	flags, err := Overrides([]string{"audit.level=warn", "typo.level=warn"})
	if err != nil {
		t.Fatal(err)
	}
	root, err := New(t.Context(), Config{}, Options{Stderr: &stderr, Overrides: flags})
	if err != nil {
		t.Fatal(err)
	}
	other, err := root.Child(t.Context(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := (Logger{Scope: other}).Write(t.Context(), Entry{Message: "fallback"}); err != nil || !strings.Contains(stderr.String(), "fallback") {
		t.Fatalf("stderr=%s err=%v", stderr.String(), err)
	}
	if err := other.Validate(Entry{Message: "hi", Handlers: []string{"audit"}}); err == nil {
		t.Error("accepted a handler this workflow does not declare")
	}
	child, err := root.Child(t.Context(), Config{Handlers: map[string]map[string]any{"audit": {"type": "stderr"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := (Logger{Scope: child}).Write(t.Context(), Entry{Message: "filtered"}); err != nil || strings.Contains(stderr.String(), "filtered") {
		t.Fatalf("stderr=%s err=%v", stderr.String(), err)
	}
	if err := root.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := root.Reopen(t.Context()); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"typo"}, root.UnusedOverrides()); diff != "" {
		t.Errorf("UnusedOverrides() mismatch (-want +got):\n%s", diff)
	}
}

func TestRotationPolicyMayChangeBetweenRuns(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit")
	file := func(size string) map[string]any {
		return map[string]any{"type": "file", "path": path, "rotation": map[string]any{"max_size": size}}
	}
	root, err := New(t.Context(), Config{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []string{"1MiB", "2MiB"} {
		if _, err := root.Child(t.Context(), Config{Handlers: map[string]map[string]any{"audit": file(size)}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := root.Child(t.Context(), Config{Handlers: map[string]map[string]any{"a": file("1MiB"), "b": file("2MiB")}}); err == nil {
		t.Error("accepted conflicting policies in one workflow")
	}
}

func TestTakeFailuresReportsEachOccurrence(t *testing.T) {
	t.Parallel()
	s, err := New(t.Context(), Config{Handlers: map[string]map[string]any{
		"broken": {"type": "file", "path": t.TempDir(), "on_error": "fail", "sources": []string{Reporter}},
	}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.Event(sdk.LogRecord{Source: Reporter, Level: "info", Message: "event"})
		if err := s.TakeFailures(); err == nil {
			t.Fatal("failure not reported")
		}
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("failure reported twice: %v", err)
	}
}

type stubPlugins struct{}

func (stubPlugins) PrepareLog(context.Context, string, map[string]any) (func(context.Context) (sdk.LogHandlerSession, error), error) {
	return func(context.Context) (sdk.LogHandlerSession, error) { return discardSession{}, nil }, nil
}

func TestChildEnablesInheritedPluginHandler(t *testing.T) {
	t.Parallel()
	root, err := New(t.Context(), Config{Handlers: map[string]map[string]any{
		"audit": {"type": "acme.collector", "enabled": false},
	}}, Options{GlobalPlugins: stubPlugins{}, WorkflowPlugins: func(context.Context) Plugins { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Child(t.Context(), Config{Handlers: map[string]map[string]any{"audit": {"enabled": true}}}); err != nil {
		t.Fatal(err)
	}
}
