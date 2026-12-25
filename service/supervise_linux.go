package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/up2jj/wuko/internal/filelock"
)

// Supervise runs under start-stop-daemon as the service account. Native
// supervise-daemon would restart a successful one-shot workflow too.
func Supervise(args []string) error {
	if os.Geteuid() == 0 || len(args) < 2 || args[1] != "run" || !strings.HasSuffix(args[0], ".success") {
		return errors.New("invalid OpenRC supervisor invocation")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	result, err := os.OpenFile(args[0], os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("opening OpenRC result: %w", err)
	}
	defer result.Close()
	info, err := result.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !ownedBy(info, os.Geteuid()) || info.Mode().Perm()&^0o644 != 0 {
		return errors.New("unsafe OpenRC result file")
	}
	// The workflow shares this lock. If a previous supervisor was killed, wait
	// for its workflow to finish cleaning up before starting another.
	if err := filelock.Lock(ctx, result); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	if err := result.Truncate(0); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	lifeline, alive, err := os.Pipe()
	if err != nil {
		return err
	}
	defer lifeline.Close()
	defer alive.Close()
	completed := supervise(ctx, func(ctx context.Context) error {
		child := exec.CommandContext(ctx, executable, append([]string{SupervisedCommand}, args[1:]...)...)
		child.ExtraFiles = []*os.File{result, lifeline} // runLockFD, lifelineFD
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
		child.WaitDelay = stopTimeoutSeconds * time.Second
		err := child.Run()
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "wuko: workflow failed, restarting in 5s:", err)
		}
		return err
	})
	if completed {
		_, err = result.WriteString(strconv.Itoa(os.Getpid()))
	}
	return err
}
