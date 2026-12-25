package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/up2jj/wuko/process"
)

type runner struct {
	binary string
	exec   process.Executor
}

func (r runner) run(ctx context.Context, args ...string) (process.Result, error) {
	if r.binary == "" {
		return process.Result{}, fmt.Errorf("service manager command is unavailable")
	}
	result, err := r.exec.Run(ctx, process.Options{
		Command: r.binary, Args: args, CaptureLimit: 256 << 10,
		Env: commandEnv(),
	})
	if err == nil {
		return result, nil
	}
	message := strings.TrimSpace(result.Stderr)
	verb := args[0]
	for _, arg := range args {
		if !strings.HasPrefix(arg, "--") {
			verb = arg
			break
		}
	}
	if message != "" {
		return result, fmt.Errorf("%s %s: %s: %w", filepath.Base(r.binary), verb, message, err)
	}
	return result, fmt.Errorf("%s %s: %w", filepath.Base(r.binary), verb, err)
}

func (r runner) program() string { return r.binary }

// commandEnv returns the child environment for service-manager commands. The
// executor replaces the environment rather than extending it, so the variables
// systemctl --user and launchctl need to reach the user's session are copied
// from the host.
func commandEnv() map[string]string {
	env := map[string]string{"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C", "SYSTEMD_COLORS": "0", "SYSTEMD_PAGER": "cat"}
	for _, key := range []string{"HOME", "USER", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	return env
}
