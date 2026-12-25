package service

import (
	"context"
	"os"
	"syscall"
	"time"
)

// Internal commands of the Wuko binary used by OpenRC services.
const (
	SuperviseCommand  = "__openrc-supervise"
	SupervisedCommand = "__openrc-run"
)

// Descriptors the supervisor passes to the workflow process in ExtraFiles.
const (
	runLockFD  = 3 // Holds the run lock while either process is alive.
	lifelineFD = 4 // Reaches EOF when the supervisor exits.
)

// FollowSupervisor holds the inherited run lock until this process exits and
// requests a graceful shutdown if the supervisor dies. Unlike Pdeathsig, which
// can fire for each thread of the supervisor, this sends only one signal: a
// second one would force the shutdown and skip cleanup.
func FollowSupervisor() {
	// A process the workflow leaves in the background must not keep the lock.
	syscall.CloseOnExec(runLockFD)
	syscall.CloseOnExec(lifelineFD)
	lifeline := os.NewFile(lifelineFD, "supervisor")
	go func() {
		_, _ = lifeline.Read(make([]byte, 1))
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
}

func supervise(ctx context.Context, run func(context.Context) error) bool {
	for ctx.Err() == nil {
		if run(ctx) == nil {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Second):
		}
	}
	return false
}
