package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/up2jj/wuko/process"
)

type linuxManagers struct {
	systemd                  systemd
	systemdDir, systemdState string
	openrc                   openrc
}

func linuxBackends(scope Scope, exec process.Executor) (*linuxManagers, error) {
	l := &linuxManagers{
		systemd:      systemd{runner{systemctlPath(), exec}, scope},
		systemdDir:   "/etc/systemd/system",
		systemdState: "/run/systemd/system",
	}
	r := openrc{
		scope: scope, exec: exec,
		config: "/etc", state: "/run/openrc", logs: "/var/log/wuko",
		service:   executableIn("/sbin/rc-service", "/usr/sbin/rc-service"),
		update:    executableIn("/sbin/rc-update", "/usr/sbin/rc-update"),
		statusCmd: executableIn("/bin/rc-status", "/usr/bin/rc-status", "/sbin/rc-status", "/usr/sbin/rc-status"),
	}
	if scope == User {
		config, err := os.UserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("finding user service directory: %w", err)
		}
		l.systemdDir = filepath.Join(config, "systemd", "user")
		r.config = filepath.Join(config, "rc")
		r.logs = filepath.Join(r.config, "logs")
		if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
			r.session = filepath.Join(dir, "openrc")
		}
	}
	// Only openrc-init reads rc_default_runlevel at boot. Its link is readable
	// by root, which is also required to change system services.
	if init, err := os.Readlink("/proc/1/exe"); err == nil {
		r.openrcInit = filepath.Base(init) == "openrc-init"
	}
	l.openrc = r
	return l, nil
}

func checkName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid service name %q: use 1–63 lowercase letters, digits, hyphens or underscores, starting with a letter or digit", name)
	}
	return nil
}

var errNotInstalled = errors.New("service is not installed")

// resolve works on a copy: one Manager may be used for concurrent operations.
// Only an installation needs a running manager to choose a backend.
func (m Manager) resolve(ctx context.Context, name string, install bool) (*Manager, job, error) {
	if err := checkName(name); err != nil {
		return nil, job{}, err
	}
	if m.linux != nil {
		kind, err := m.linux.installed(name, m.kind)
		if errors.Is(err, errNotInstalled) && install {
			kind, err = m.linux.active(ctx, m.kind)
		}
		if err != nil {
			return nil, job{}, err
		}
		m.kind = kind
		if kind == "systemd" {
			m.native = m.linux.systemd
			m.dir = m.linux.systemdDir
		} else {
			r := m.linux.openrc
			m.dir = filepath.Join(r.config, "init.d")
			m.native = r
		}
	}
	j, err := m.job(name)
	return &m, j, err
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// installed selects the backend that already has a definition for name.
func (l *linuxManagers) installed(name, want string) (string, error) {
	_, unit := l.systemd.names(name)
	_, script := l.openrc.names(name)
	sd, err := exists(filepath.Join(l.systemdDir, unit))
	if err != nil {
		return "", err
	}
	rc, err := exists(filepath.Join(l.openrc.config, "init.d", script))
	if err != nil {
		return "", err
	}
	if !sd && !rc {
		return "", errNotInstalled
	}
	return selectBackend(want, sd, rc, "installed definition")
}

// active selects a running manager. Tools installed in a container or chroot
// do not imply one.
func (l *linuxManagers) active(ctx context.Context, want string) (string, error) {
	var sd, rc bool
	var sdErr, rcErr error
	if want != "openrc" {
		sd, sdErr = l.systemdActive(ctx)
	}
	if want != "systemd" {
		rc, rcErr = l.openrc.active(ctx, false)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !sd && !rc && (sdErr != nil || rcErr != nil) {
		return "", errors.Join(sdErr, rcErr)
	}
	return selectBackend(want, sd, rc, "active manager")
}

func (l *linuxManagers) systemdActive(ctx context.Context) (bool, error) {
	ok, err := exists(l.systemdState)
	if err != nil || !ok {
		return false, err
	}
	if l.systemd.program() == "" {
		return false, errors.New("systemd detected but systemctl is unavailable")
	}
	// A degraded system manager still responds to show. The per-user
	// manager is checked separately by systemd.inspect before installation.
	s := l.systemd
	s.scope = System
	result, err := s.command(ctx, "show", "--property=SystemState")
	if err != nil {
		return false, fmt.Errorf("checking systemd: %w", err)
	}
	state, ok := strings.CutPrefix(strings.TrimSpace(result.Stdout), "SystemState=")
	return ok && state != "" && state != "offline" && state != "stopping", nil
}

func selectBackend(want string, sd, rc bool, what string) (string, error) {
	switch {
	case want == "auto" && sd && rc:
		return "", fmt.Errorf("ambiguous %s: specify --backend systemd or --backend openrc", what)
	case sd && want != "openrc":
		return "systemd", nil
	case rc && want != "systemd":
		return "openrc", nil
	case want != "auto":
		return "", fmt.Errorf("no matching %s for --backend %s", what, want)
	default:
		return "", errors.New("no active service manager found: start systemd or OpenRC on this host")
	}
}

// Before 0.64 rc-status could report sysinit with no state on disk.
func (r openrc) active(ctx context.Context, user bool) (bool, error) {
	dir := r.state
	args := []string{"-r"}
	if user {
		dir = r.session
		args = []string{"--user", "-r"}
	}
	if dir == "" {
		return false, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "softlevel"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return false, nil
	}
	result, err := (runner{r.statusCmd, r.exec}).run(ctx, args...)
	if err != nil {
		return false, fmt.Errorf("checking OpenRC runlevel: %w", err)
	}
	level := strings.TrimSpace(result.Stdout)
	return level != "" && level != "shutdown", nil
}
