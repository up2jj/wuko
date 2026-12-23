package shim

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/up2jj/wuko/internal/testfs"
)

// runInstalled runs command, which executes a script the test has just written.
// A process forked by a parallel test can briefly inherit the script's writable
// descriptor, and Linux then refuses to execute it. Only that failure, which
// happens before the script starts, is retried.
func runInstalled(t *testing.T, command *exec.Cmd) error {
	t.Helper()
	for retries := 0; ; retries++ {
		attempt := exec.CommandContext(t.Context(), command.Path, command.Args[1:]...)
		attempt.Dir, attempt.Env = command.Dir, command.Env
		attempt.Stdin, attempt.Stdout, attempt.Stderr = command.Stdin, command.Stdout, command.Stderr
		err := attempt.Run()
		if !errors.Is(err, syscall.ETXTBSY) || retries == 5 {
			return err
		}
		time.Sleep(50 * time.Millisecond << retries)
	}
}

// writeRuntime writes a fake wuko that reports its working directory, arguments
// and stdin. It runs the file once, because a shim that finds it busy exits with
// 126 instead of an error that runInstalled can retry.
func writeRuntime(t *testing.T, bin string) {
	t.Helper()
	path := filepath.Join(bin, "wuko")
	testfs.WriteFile(t, path, []byte("#!/bin/sh\nprintf '%s\\000' \"$PWD\" \"$@\"\ncat\nprintf 'runtime stderr' >&2\nexit 23\n"), 0o755)
	var exit *exec.ExitError
	if err := runInstalled(t, exec.Command(path)); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("fake wuko = %v, want exit 23", err)
	}
}
