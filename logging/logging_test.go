package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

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
