//go:build unix

package reporter

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/engine"
)

func listenSyslog(t *testing.T) net.PacketConn {
	t.Helper()
	// A relative path stays within the short sockaddr_un limit.
	t.Chdir(t.TempDir())
	t.Setenv("WUKO_SYSLOG_SOCKET", "./log")
	conn, err := net.ListenPacket("unixgram", "./log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// drainSyslog returns the records already queued on the socket.
func drainSyslog(t *testing.T, conn net.PacketConn) []string {
	t.Helper()
	var records []string
	buf := make([]byte, 4096)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		n, _, err := conn.ReadFrom(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return records
		}
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, string(buf[:n]))
	}
}

func assertSyslog(t *testing.T, conn net.PacketConn, want ...string) {
	t.Helper()
	records := drainSyslog(t, conn)
	if len(records) != len(want) {
		t.Fatalf("got %d records, want %d: %q", len(records), len(want), records)
	}
	for index, field := range want {
		if !strings.Contains(records[index], field) || strings.Contains(records[index], "private-data") {
			t.Errorf("record %q, want %q without private data", records[index], field)
		}
	}
}

func TestSyslogLogsFailedRunOnce(t *testing.T) {
	conn := listenSyslog(t)
	var syslog Syslog
	syslog.Progress(engine.ProgressEvent{Kind: engine.WorkflowFinished, Status: engine.StatusFailed, RunID: "run_1"})
	// A cleanup timeout can give the command a different status from the engine.
	if err := syslog.Finish(t.Context(), Outcome{RunID: "run_1", Status: engine.StatusTimedOut}); err != nil {
		t.Fatal(err)
	}
	assertSyslog(t, conn, "event=workflow_finished")
}

func TestSyslogLogsBackgroundFailures(t *testing.T) {
	conn := listenSyslog(t)
	var syslog Syslog
	failure := errors.New("private-data")
	for _, event := range []engine.ProgressEvent{
		{Kind: engine.BackgroundFinished, Status: engine.StatusSucceeded},
		{Kind: engine.BackgroundFinished, Status: engine.StatusCanceled},
		{Kind: engine.BackgroundSourceFailed, Status: engine.StatusFailed, StepID: "tolerated", Error: failure},
		{Kind: engine.BackgroundFinished, Status: engine.StatusFailed, StepID: "stopped", Error: failure},
	} {
		syslog.Progress(event)
	}
	assertSyslog(t, conn, `event=background_source_failed workflow="" status=failed`, `step="stopped"`)
}

func TestSyslogLogsScheduleFailures(t *testing.T) {
	conn := listenSyslog(t)
	var syslog Syslog
	waiting := diagnostic.Event{Phase: diagnostic.PhaseSchedule, Status: diagnostic.StatusDetail}
	failed := diagnostic.Event{Phase: diagnostic.PhaseSchedule, Status: diagnostic.StatusFailed, WorkflowName: "nightly", Error: errors.New("private-data")}
	// Two reloads fail, then the engine records a failed attempt itself.
	for range 2 {
		syslog.Diagnostic(waiting)
		syslog.Diagnostic(failed)
	}
	syslog.Diagnostic(waiting)
	syslog.Progress(engine.ProgressEvent{Kind: engine.WorkflowFinished, Status: engine.StatusFailed})
	syslog.Diagnostic(failed)
	if err := syslog.Finish(t.Context(), Outcome{Status: engine.StatusFailed}); err != nil {
		t.Fatal(err)
	}
	assertSyslog(t, conn, `event=schedule_failed workflow="nightly"`, "event=schedule_failed", "event=workflow_finished")
}

func TestSyslogPausesWhenDaemonStalls(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the write deadline")
	}
	listenSyslog(t)
	var syslog Syslog
	event := engine.ProgressEvent{Kind: engine.StepStarted, Status: engine.StatusRunning, StepID: strings.Repeat("x", 500)}
	for count := 0; syslog.firstErr == nil && count < 10_000; count++ {
		syslog.Progress(event)
	}
	if !errors.Is(syslog.firstErr, os.ErrDeadlineExceeded) {
		t.Fatalf("stalled write error = %v, want deadline exceeded", syslog.firstErr)
	}
	started := time.Now()
	for range 100 {
		syslog.Progress(event)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("100 events took %s while syslog was stalled", elapsed)
	}
	if err := syslog.Finish(t.Context(), Outcome{Status: engine.StatusSucceeded}); err == nil {
		t.Fatal("Finish hid the delivery error")
	}
}
