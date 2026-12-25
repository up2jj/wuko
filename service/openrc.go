package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/up2jj/wuko/process"
)

type openrc struct {
	scope                        Scope
	exec                         process.Executor
	config, state, session, logs string
	service, update, statusCmd   string
	openrcInit                   bool
}

func (r openrc) names(name string) (string, string) { return "wuko-" + name, "wuko-" + name }
func (r openrc) program() string                    { return r.service }
func (openrc) reload(context.Context) error         { return nil }

func (r openrc) logBase(j job, d definition) string {
	base := filepath.Join(r.logs, j.id)
	if d.account != nil {
		base += "." + d.account.Uid
	}
	return base
}

// openrc-run sources the script. Avoid the default start function's eval of
// command_args: pass each workflow argument literally to start-stop-daemon.
func shellArg(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (r openrc) render(j job, d definition) []byte {
	var b strings.Builder
	if r.scope == User {
		fmt.Fprintf(&b, "pidfile=\"$XDG_RUNTIME_DIR/%s.pid\"\n", j.id)
	} else {
		fmt.Fprintf(&b, "pidfile=/run/%s.pid\n", j.id)
	}
	log := r.logBase(j, d)
	fmt.Fprintf(&b, "success=%s\n", shellArg(log+".success"))
	// Logs may be on a tmpfs or cleaned up between activations.
	mode, owner := "0700", ""
	if d.account != nil {
		mode, owner = "0755", " --owner "+shellArg(d.account.Username)
	}
	fmt.Fprintf(&b, "start_pre() {\n  checkpath --directory --mode %s %s &&\n", mode, shellArg(r.logs))
	fmt.Fprintf(&b, "    checkpath --file --mode 0600%s %s &&\n", owner, shellArg(log+".log"))
	fmt.Fprintf(&b, "    checkpath --file --mode 0644%s \"$success\"\n}\n", owner)
	// A finite run may exit before rc_start_wait expires; that is not a failure.
	fmt.Fprintf(&b, "start() {\n  SSD_STARTWAIT=0 start-stop-daemon --start --background --make-pidfile --pidfile \"$pidfile\" --exec %s --chdir %s", shellArg(d.Executable), shellArg(d.WorkingDir))
	if d.account != nil {
		fmt.Fprintf(&b, " --user %s --env %s", shellArg(d.account.Username), shellArg("HOME="+d.account.HomeDir))
	}
	fmt.Fprintf(&b, " --stdout %s --stderr %s -- %s \"$success\"", shellArg(log+".log"), shellArg(log+".log"), SuperviseCommand)
	for _, arg := range d.args()[1:] {
		fmt.Fprintf(&b, " %s", shellArg(arg))
	}
	// The pidfile outlives a finite run and its PID can be reused, so check
	// that the process is this service's supervisor before trusting it.
	b.WriteString(`
}
supervised() {
  [ -s "$pidfile" ] && read -r pid <"$pidfile" && [ -r "/proc/$pid/cmdline" ] &&
    tr '\0' '\n' 2>/dev/null <"/proc/$pid/cmdline" | grep -Fqx -e "$success"
}
`)
	// The supervisor needs time to kill a stuck workflow before it is killed.
	fmt.Fprintf(&b, "stop() {\n  if ! supervised; then\n    rm -f \"$pidfile\"\n    return\n  fi\n  start-stop-daemon --stop --pidfile \"$pidfile\" --exec %s --retry TERM/%d/KILL/2\n}\n", shellArg(d.Executable), stopTimeoutSeconds+5)
	// OpenRC reports any exited process as crashed. Recognize a successful run
	// by this activation's PID, not an earlier result.
	b.WriteString(`status() {
  if ! service_started; then
    default_status
    return
  fi
  if supervised; then
    einfo "status: started"
    return 0
  fi
  if [ -r "$success" ] && [ -s "$pidfile" ] && [ "$(head -c 16 "$success")" = "$(cat "$pidfile")" ]; then
    einfo "status: completed"
    return 3
  fi
  eerror "status: crashed"
  return 32
}
`)
	return seal(j, []byte(b.String()), rcHeader)
}

func (r openrc) prepare(j job, d definition) error {
	owner := os.Geteuid()
	uid := owner
	mode := os.FileMode(0700)
	if d.account != nil {
		mode = 0755
		var err error
		uid, err = strconv.Atoi(d.account.Uid)
		if err != nil {
			return err
		}
	}
	if err := ensureDirectory(r.logs, owner, mode); err != nil {
		return err
	}
	base := r.logBase(j, d)
	if err := createOutput(base+".log", uid, 0o600); err != nil {
		return err
	}
	// Like the pidfile, the success marker contains only a PID. Other
	// accounts need to read it to query the status of system services.
	return createOutput(base+".success", uid, 0o644)
}

func (r openrc) command(ctx context.Context, binary string, args ...string) (process.Result, error) {
	if r.scope == User {
		args = append([]string{"--user"}, args...)
	}
	return (runner{binary, r.exec}).run(ctx, args...)
}

func (r openrc) available(ctx context.Context) (bool, error) {
	active, err := r.active(ctx, false)
	if err != nil {
		return false, err
	}
	if !active {
		return false, errors.New("OpenRC is not active on this host")
	}
	if r.scope == User {
		return r.active(ctx, true)
	}
	return true, nil
}

func (r openrc) checkNew(ctx context.Context, j job) error {
	if r.update == "" || executableIn("/sbin/openrc-run") == "" || executableIn("/sbin/start-stop-daemon", "/usr/sbin/start-stop-daemon") == "" {
		return errors.New("OpenRC requires rc-update, /sbin/openrc-run and start-stop-daemon")
	}
	if r.scope == User {
		help, err := (runner{r.service, r.exec}).run(ctx, "--help")
		if err != nil {
			return err
		}
		if !strings.Contains(help.Stdout+help.Stderr, "--user") {
			return errors.New("OpenRC user services require rc-service --user (use OpenRC 0.62 or newer)")
		}
	}
	active, err := r.available(ctx)
	if err != nil {
		return err
	}
	if _, err := r.defaultLevel(); err != nil {
		return err
	}
	levels, err := r.autostartLevels(j)
	if err != nil {
		return err
	}
	if len(levels) != 0 {
		return fmt.Errorf("OpenRC already starts %s in runlevel %s", j.id, strings.Join(levels, ", "))
	}
	if !active {
		// --user cannot be used without XDG_RUNTIME_DIR.
		if found, err := exists(filepath.Join("/etc/user/init.d", j.id)); err != nil {
			return err
		} else if found {
			return fmt.Errorf("OpenRC already has a user definition for %s", j.id)
		}
		return nil
	}
	res, err := r.command(ctx, r.service, "--resolve", j.id)
	if err == nil {
		return fmt.Errorf("OpenRC already resolves %s to %s", j.id, strings.TrimSpace(res.Stdout))
	}
	if ctx.Err() == nil && res.ExitCode == 1 && res.Stderr == "" {
		return nil
	}
	return err
}

func (r openrc) verify(ctx context.Context, j job) (bool, error) {
	active, err := r.available(ctx)
	if err != nil || !active {
		return active, err
	}
	res, err := r.command(ctx, r.service, "--resolve", j.id)
	if err != nil {
		return false, err
	}
	if path := strings.TrimSpace(res.Stdout); path != j.path && !sameFile(path, j.path) {
		return false, fmt.Errorf("OpenRC resolves %s to %q instead of %s", j.id, path, j.path)
	}
	return true, nil
}

func (r openrc) start(ctx context.Context, j job, _ bool) (bool, error) {
	active, err := r.verify(ctx, j)
	if err != nil {
		return false, err
	}
	if err := r.enable(ctx, j, active, true); err != nil {
		return false, fmt.Errorf("enabling OpenRC autostart: %w", err)
	}
	if !active {
		return true, nil
	}
	state, err := r.processState(ctx, j)
	if err != nil {
		return false, err
	}
	switch state {
	case "started", "starting":
		return false, nil
	case "completed", "crashed":
		// OpenRC still considers the old service started after a finite run.
		if _, err := r.command(ctx, r.service, j.id, "stop"); err != nil {
			return false, err
		}
	case "stopped":
	default:
		return false, fmt.Errorf("cannot start %s while %s", j.id, state)
	}
	_, err = r.command(ctx, r.service, j.id, "start")
	return false, err
}

func (r openrc) stop(ctx context.Context, j job) error {
	active, err := r.verify(ctx, j)
	if err != nil {
		return err
	}
	if err := r.enable(ctx, j, active, false); err != nil {
		return err
	}
	if !active {
		return errors.New("autostart disabled, process state unknown; retry from an active OpenRC user session")
	}
	_, err = r.command(ctx, r.service, j.id, "stop")
	return err
}

func (r openrc) processState(ctx context.Context, j job) (string, error) {
	res, err := r.command(ctx, r.service, j.id, "status")
	if err == nil {
		return "started", nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	switch res.ExitCode {
	case 3:
		if strings.Contains(res.Stdout+res.Stderr, "status: completed") {
			return "completed", nil
		}
		return "stopped", nil
	case 4:
		return "stopping", nil
	case 8:
		return "starting", nil
	case 16:
		return "inactive", nil
	case 32:
		return "crashed", nil
	}
	return "", err
}

func (r openrc) status(ctx context.Context, j job) (Status, error) {
	status := Status{Logs: filepath.Join(r.logs, j.id+".log")}
	if r.scope == System {
		status.Logs = filepath.Join(r.logs, j.id+".*.log")
	}
	levels, err := r.autostartLevels(j)
	if err != nil {
		return status, err
	}
	auto := "disabled"
	if len(levels) != 0 {
		auto = "enabled"
	}
	state := "unknown (OpenRC user session unavailable)"
	active, err := r.verify(ctx, j)
	if active && err == nil {
		state, err = r.processState(ctx, j)
	}
	if err != nil {
		state = "unknown"
	}
	status.Native = "state: " + state + "\nautostart: " + auto
	return status, err
}
