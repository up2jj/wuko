//go:build unix

package cmd

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/steps/syslog"
)

// Keep the address short even when the OS temp directory nearly fills sockaddr_un.
func syslogReceiver(t *testing.T) func(string, ...string) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("WUKO_SYSLOG_SOCKET", "./log")
	conn, err := net.ListenPacket("unixgram", "./log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return func(priority string, fields ...string) {
		t.Helper()
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4096)
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		record := string(buf[:n])
		if !strings.HasPrefix(record, "<"+priority+">") || strings.ContainsAny(record, "\r\n\x00") || strings.Contains(record, "private-data") {
			t.Fatalf("unexpected syslog record %q", record)
		}
		for _, field := range fields {
			if !strings.Contains(record, field) {
				t.Errorf("missing %q in %q", field, record)
			}
		}
	}
}

func TestSyslogWorkflow(t *testing.T) {
	read := syslogReceiver(t)
	_, stderr, err := runOutputWorkflow(t, `version: 1
name: backup
reporter: {type: syslog, tag: scheduler, facility: local0, hide_skipped: true}
steps:
  - {id: skipped, type: assert, if: 'false', with: {expr: 'true', message: ok}}
  - {id: note, type: print, with: {message: private-data}}
  - id: save
    type: syslog
    with:
      message: "{{ .workflow.name }}\nready"
      tag: storage
      facility: local7
      level: notice
  - {id: check, type: assert, quiet: true, with: {expr: 'false', message: private-data}}
`)
	if err == nil || !strings.Contains(stderr, "private-data") {
		t.Fatalf("stderr=%q err=%v", stderr, err)
	}
	read("134", "scheduler[", "event=workflow_started", `workflow="backup"`, "invocation_id=inv_", "run_id=run_")
	read("134", "event=step_started", `step="save"`, "step_run_id=step_")
	read("189", "storage[", "]: backup ready")
	read("134", "event=step_finished", "status=succeeded", "duration_ms=")
	read("131", "event=step_finished", `step="check"`, "status=failed")
	read("131", "event=workflow_finished", "status=failed", "failed=1", "skipped=1")
	// The next record must be from the next invocation, not a duplicate failure.
	_, stderr, err = runOutputWorkflow(t, `version: 1
name: next
steps:
  - {id: log, type: syslog, with: {message: {expr: 'workflow.name + " done"'}}}
`, "--reporter", "plain", "--reporter", "syslog", "--reporter", "syslog")
	if err != nil || !strings.Contains(stderr, "Workflow next succeeded") {
		t.Fatalf("stderr=%q err=%v", stderr, err)
	}
	read("14", "wuko[", "event=workflow_started", `workflow="next"`)
	read("14", "event=step_started")
	read("14", "wuko[", "]: next done")
	read("14", "event=step_finished")
	read("14", "event=workflow_finished", "status=succeeded")
}

func TestSyslogRedactsMessages(t *testing.T) {
	read := syslogReceiver(t)
	runner := steptest.Build(t, syslog.New, map[string]any{"message": "token=private-data", "level": "error"})
	_, err := runner.Run(t.Context(), step.Request{Redact: func(text string) string {
		return strings.ReplaceAll(text, "private-data", "<redacted>")
	}})
	if err != nil {
		t.Fatal(err)
	}
	read("11", "token=<redacted>")
}

func TestSyslogRetry(t *testing.T) {
	read := syslogReceiver(t)
	_, _, err := runOutputWorkflow(t, `version: 1
name: retry
reporter: syslog
steps:
  - id: try_again
    attempt:
      max_attempts: 2
      initial_delay: 0s
      steps:
        - {id: check, type: assert, with: {expr: 'false', message: private-data}}
`)
	if err == nil {
		t.Fatal("expected assertion failure")
	}
	read("14", "event=workflow_started")
	read("14", "event=step_started", `step="try_again"`)
	read("14", "event=step_started", `step="check"`)
	read("11", "event=step_finished", "status=failed")
	read("12", "event=retry_scheduled", "attempt=2", "max_attempts=2")
	read("14", "event=step_started", `step="check"`)
	read("11", "event=step_finished", "status=failed")
	read("11", "event=step_finished", `step="try_again"`)
	read("11", "event=workflow_finished", "retries=1")
}

func TestSyslogPreflightFailure(t *testing.T) {
	read := syslogReceiver(t)
	_, _, err := runOutputWorkflow(t, "invalid: private-data", "--reporter", "syslog")
	if err == nil {
		t.Fatal("expected loading to fail")
	}
	read("11", "event=invocation_finished", "status=failed")
}

func TestSyslogUnavailable(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("WUKO_SYSLOG_SOCKET", "./nonexistent/socket")
	const source = `version: 1
name: example
reporter: syslog
steps:
  - {id: check, type: assert, with: {expr: 'true', message: ok}}
`
	if _, _, err := runOutputWorkflow(t, source, "--dry-run"); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, _, err := runOutputWorkflow(t, source, "--reporter", "plain"); err != nil {
		t.Fatalf("CLI override: %v", err)
	}
	_, stderr, err := runOutputWorkflow(t, source, "--reporter", "plain", "--reporter", "syslog")
	if err == nil || !strings.Contains(err.Error(), "syslog") || !strings.Contains(stderr, "Workflow example succeeded") {
		t.Fatalf("stderr=%q err=%v", stderr, err)
	}
	_, _, err = runOutputWorkflow(t, `version: 1
name: example
steps:
  - {id: write, type: syslog, with: {message: private-data}}
`)
	if err == nil || !strings.Contains(err.Error(), "syslog") || strings.Contains(err.Error(), "private-data") {
		t.Fatalf("step error=%v", err)
	}
}
