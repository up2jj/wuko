package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/reporter"
	"github.com/up2jj/wuko/step"
	logstep "github.com/up2jj/wuko/steps/log"
)

func TestLoggingCLIAndLua(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "script.lua")
	testfs.Write(t, path, `wuko.log.warn("from-file",{handlers={"audit"},attrs={region="eu",n=3}})`)
	config := filepath.Join(dir, "wuko.yml")
	testfs.Write(t, config, "logging:\n  handlers:\n    audit: {type: stdout, format: json, level: emerg}\n")
	out, stderr, err := runOutputWorkflow(t, fmt.Sprintf(`version: 1
name: demo
logging:
  handlers:
    audit: {level: crit}
    terminal: {type: stderr, level: info}
steps:
  - id: inline
    type: lua
    with:
      source: |
        wuko.log.info("filtered", {handlers={"audit"}})
        wuko.log.notice("inline", {handlers={"audit"}})
  - id: fromfile
    type: lua
    with: {file: %q}
  - id: yaml
    type: log
    with: {message: "yaml", level: warning, handlers: [audit]}
`, path), "--config", config, "--log", "audit.level=notice", "--reporter", "quiet")
	if err != nil || strings.Contains(stderr, "inline") || strings.Contains(out, "filtered") {
		t.Fatalf("out=%s stderr=%s err=%v", out, stderr, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatal(out)
	}
	for i, id := range []string{"inline", "fromfile", "yaml"} {
		var r struct {
			Wuko  map[string]any
			Attrs map[string]any
			Level string
		}
		if err := json.Unmarshal([]byte(lines[i]), &r); err != nil || r.Wuko["step_id"] != id || r.Wuko["source"] != "step" || i == 1 && r.Attrs["n"] != float64(3) {
			t.Fatalf("line %q: %v", lines[i], err)
		}
	}
}

func TestLogReporterIndependenceAndReport(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"plain", "quiet"} {
		path := filepath.Join(t.TempDir(), "events")
		out, stderr, err := runOutputWorkflow(t, `version: 1
name: demo
steps:
  - id: sample
    type: log
    with: {message: "explicit", handlers: [screen]}
`, "--reporter", mode, "--report-json", "-", "--log", "screen.type=stdout", "--log", "events.type=file", "--log", "events.path="+path, "--log", "events.sources=reporter")
		if err != nil || !json.Valid([]byte(out)) || strings.Count(stderr, "msg=explicit") != 1 || strings.Contains(stderr, "Workflow demo succeeded") != (mode == "plain") {
			t.Fatalf("out=%s stderr=%s err=%v", out, stderr, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Count(string(data), "\n") != 4 || strings.Contains(string(data), "explicit") {
			t.Fatalf("data=%s err=%v", data, err)
		}
	}
	out, stderr, err := runOutputWorkflow(t, "invalid: [", "--report-json", "-", "--log", "early.type=stdout", "--log", "early.sources=diagnostic,reporter", "--log", "early.level=debug")
	if err == nil || !json.Valid([]byte(out)) || !strings.Contains(stderr, "wuko.source=diagnostic") || strings.Count(stderr, "msg=invocation_finished") != 1 {
		t.Fatalf("out=%s stderr=%s err=%v", out, stderr, err)
	}
}

func TestLogValidationAndMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ body, want string }{
		{"steps: [{id: print, type: log, with: {message: hello, handlers: [unknown]}}]", "unknown log handler"},
		{"steps: [{id: print, type: log, with: {message: hello, handlers: []}}]", "handlers"},
		{"steps: [{id: print, type: syslog, with: {message: hello}}]", "logging.handlers"},
		{"reporter: syslog\nsteps: []", "logging.handlers"},
		{"reporter: {type: syslog}\nsteps: []", "logging.handlers"},
	} {
		_, _, err := runOutputWorkflow(t, "version: 1\nname: test\n"+tc.body+"\n", "--dry-run")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
}

func TestGlobalLogPluginPinnedBeforeStart(t *testing.T) {
	t.Parallel()
	dir, cache, configDir := t.TempDir(), t.TempDir(), t.TempDir()
	commandPluginBundle(t, filepath.Join(configDir, "bundle"))
	cfg := filepath.Join(configDir, "wuko.yml")
	sink := filepath.Join(dir, "collector.jsonl")
	testfs.Write(t, cfg, fmt.Sprintf(`plugins:
  acme: {source: ./bundle/plugin.json}
logging:
  handlers:
    audit:
      type: acme.collector
      level: warn
      on_error: fail
      with: {path: %q}
`, sink))
	wf := filepath.Join(dir, "test.yaml")
	testfs.Write(t, wf, `version: 1
name: demo
steps:
  - {id: first, type: log, with: {message: filtered}}
  - {id: second, type: log, with: {message: delivered, level: warn, handlers: [audit]}}
`)
	run := func(args ...string) error {
		deps := pluginCommandDeps(t, dir, cache, nil)
		deps.registry = step.NewRegistry()
		if err := registerBuiltinSteps(deps.registry); err != nil {
			t.Fatal(err)
		}
		return executePluginCommand(t, deps, append([]string{"--config", cfg}, args...)...)
	}
	if err := run("run", "--file", wf); err == nil || !strings.Contains(err.Error(), "missing plugin pin") {
		t.Fatalf("unlocked run: %v", err)
	}
	if err := run("plugin", "lock", cfg); err != nil {
		t.Fatal(err)
	}
	if err := run("run", "--file", wf, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sink); !os.IsNotExist(err) {
		t.Fatal("opened before first write")
	}
	if err := run("run", "--file", wf, "--frozen-lockfile"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(sink)
	if err != nil || !strings.HasSuffix(string(data), "\nclosed\n") || strings.Count(string(data), "\n") != 2 || !strings.Contains(string(data), `"message":"delivered"`) {
		t.Fatalf("sink=%s err=%v", data, err)
	}
}

func TestLogDefaultsAndRedirect(t *testing.T) {
	t.Parallel()
	const workflow = `version: 1
name: demo
steps:
  - {id: first, type: log, with: {message: filtered, level: debug}}
  - {id: second, type: log, with: {message: delivered}}
`
	for _, args := range [][]string{nil, {"--report-json", "-", "--log", "a.type=stdout", "--log", "b.type=stderr"}} {
		out, stderr, err := runOutputWorkflow(t, workflow, args...)
		if err != nil || strings.Contains(stderr, "filtered") || strings.Count(stderr, "level=INFO msg=delivered") != 1 || strings.Contains(out, "msg=delivered") {
			t.Fatalf("args=%v stderr=%s err=%v", args, stderr, err)
		}
	}
}

func TestLogConcurrentChildOverrides(t *testing.T) {
	t.Parallel()
	root, dir := runWorkflowFixture(t)
	path := filepath.Join(root, "audit.jsonl")
	testfs.Write(t, filepath.Join(dir, "parent.yaml"), fmt.Sprintf(`version: 1
name: parent
logging:
  handlers:
    audit: {type: file, path: %q, format: json, on_error: fail}
steps:
  - concurrent:
      max_concurrency: 2
      steps:
        - {id: restrict, type: run_workflow, with: {workflow: restrict}}
        - {id: inherit, type: run_workflow, with: {workflow: inherit}}
  - {id: after, type: log, with: {message: parent, handlers: [audit]}}
`, path))
	testfs.Write(t, filepath.Join(dir, "restrict.yaml"), `version: 1
name: restrict
logging:
  handlers:
    audit: {level: warn}
steps:
  - {id: skip, type: log, with: {message: filtered}}
  - {id: warn, type: log, with: {message: restrict, level: warn, handlers: [audit]}}
`)
	testfs.Write(t, filepath.Join(dir, "inherit.yaml"), `version: 1
name: inherit
steps:
  - {id: note, type: log, with: {message: inherit, handlers: [audit]}}
`)
	cmd := runWorkflowCommand(t, root, nil, func(r *step.Registry) {
		if err := logstep.Register(r); err != nil {
			t.Fatal(err)
		}
	})
	cmd.SetArgs([]string{"run", "parent"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "\n") != 3 {
		t.Fatal(string(data))
	}
	for _, name := range []string{"parent", "inherit", "restrict"} {
		if !strings.Contains(string(data), fmt.Sprintf(`"msg":"%s"`, name)) {
			t.Fatal(string(data))
		}
	}
}

func TestLogObserverReportsOutcomeStatus(t *testing.T) {
	t.Parallel()
	for status, level := range map[engine.ExecutionStatus]string{engine.StatusCanceled: "WARN", engine.StatusTimedOut: "ERROR", engine.StatusFailed: "ERROR"} {
		var stderr bytes.Buffer
		scope, err := logging.New(t.Context(), logging.Config{Handlers: map[string]map[string]any{
			"events": {"type": "stderr", "sources": []string{logging.Reporter}},
		}}, logging.Options{Stderr: &stderr})
		if err != nil {
			t.Fatal(err)
		}
		command := &cobra.Command{}
		command.SetContext(logging.WithScope(t.Context(), scope))
		if err := logObserver(command).Finish(t.Context(), reporter.Outcome{Status: status, Duration: time.Second}); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"level=" + level, "attrs.status=" + string(status), "attrs.duration_ms=1000"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("missing %q in %q", want, stderr.String())
			}
		}
	}
}
