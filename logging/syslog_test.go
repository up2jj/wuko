//go:build unix

package logging

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/up2jj/wuko/plugin/sdk"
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

func TestSyslogPausesWhenDaemonStalls(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the write deadline")
	}
	listenSyslog(t)
	w := systemWriter{tag: "wuko", facility: "user"}
	event := sdk.LogRecord{Level: "info", Message: strings.Repeat("x", 500)}
	var firstErr error
	for count := 0; firstErr == nil && count < 10000; count++ {
		firstErr = w.Write(t.Context(), event)
	}
	if !errors.Is(firstErr, os.ErrDeadlineExceeded) {
		t.Fatalf("stalled write error = %v, want deadline exceeded", firstErr)
	}
	started := time.Now()
	for range 100 {
		_ = w.Write(t.Context(), event)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("100 events took %s while syslog was stalled", elapsed)
	}
}
