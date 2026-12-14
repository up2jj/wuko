package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/up2jj/wuko/process"
)

type systemd struct {
	runner
	scope Scope
}

func systemctlPath() string {
	return executableIn("/usr/bin/systemctl", "/bin/systemctl", "/run/current-system/sw/bin/systemctl")
}

func (s systemd) names(name string) (string, string) {
	id := "wuko-" + name + ".service"
	return id, id
}

func (s systemd) render(j job, d definition) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "[Unit]\nDescription=Wuko workflow (%s)\n\n[Service]\nType=exec\n", j.id)
	target := "default.target"
	if d.account != nil {
		fmt.Fprintf(&out, "User=%s\nEnvironment=%s\n", d.account.Uid, unitArg("HOME="+d.account.HomeDir))
		target = "multi-user.target"
	}
	// WorkingDirectory is a single, unquoted value. '/.' also protects trailing
	// whitespace or a backslash from the unit file's line parser.
	fmt.Fprintf(&out, "WorkingDirectory=%s/.\nExecStart=:", unitSpecifier(d.WorkingDir))
	for i, arg := range d.args() {
		if i != 0 {
			out.WriteByte(' ')
		}
		out.WriteString(unitArg(arg))
	}
	fmt.Fprintf(&out, "\nStandardInput=null\nStandardOutput=journal\nStandardError=journal\nRestart=on-failure\nRestartSec=5s\nKillMode=mixed\nTimeoutStopSec=%ds\n\n[Install]\nWantedBy=%s\n", stopTimeoutSeconds, target)
	return seal(j, []byte(out.String()), unitHeader)
}

func unitSpecifier(value string) string { return strings.ReplaceAll(value, "%", "%%") }

func unitArg(value string) string {
	// An isolated semicolon is a command separator in ExecStart, even quoted.
	if value == ";" {
		return "\\;"
	}
	return strconv.Quote(unitSpecifier(value))
}

func (s systemd) command(ctx context.Context, args ...string) (process.Result, error) {
	return s.run(ctx, append([]string{"--" + string(s.scope), "--no-pager", "--no-ask-password"}, args...)...)
}

func (s systemd) inspect(ctx context.Context, j job) (map[string]string, error) {
	result, err := s.command(ctx, "show", "--property=LoadState,FragmentPath,ActiveState,SubState,UnitFileState,Result,ExecMainStatus", j.id)
	if err != nil && (ctx.Err() != nil || result.ExitCode != 1) {
		return nil, err
	}
	fields := make(map[string]string)
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			fields[key] = value
		}
	}
	if err != nil && fields["LoadState"] != "not-found" {
		return nil, err
	}
	if fields["LoadState"] == "" {
		return nil, fmt.Errorf("systemd did not report a load state for %s", j.id)
	}
	return fields, nil
}

func (s systemd) checkNew(ctx context.Context, j job) error {
	fields, err := s.inspect(ctx, j)
	if err != nil {
		return err
	}
	if fields["LoadState"] != "not-found" || fields["FragmentPath"] != "" {
		return fmt.Errorf("systemd already has a definition for %s (%s)", j.id, fields["FragmentPath"])
	}
	return nil
}

func (systemd) prepare(job, definition) error { return nil }

func (s systemd) checkLoaded(ctx context.Context, j job) (map[string]string, error) {
	fields, err := s.inspect(ctx, j)
	if err != nil {
		return nil, err
	}
	if path := fields["FragmentPath"]; path != j.path &&
		!(path == "" && fields["LoadState"] == "not-found") && !sameFile(path, j.path) {
		return nil, fmt.Errorf("systemd resolves %s to %q instead of %s", j.id, path, j.path)
	}
	return fields, nil
}

func (s systemd) start(ctx context.Context, j job, _ bool) (bool, error) {
	if err := s.reload(ctx); err != nil {
		return false, err
	}
	fields, err := s.checkLoaded(ctx, j)
	if err != nil {
		return false, err
	}
	if fields["LoadState"] != "loaded" {
		return false, fmt.Errorf("systemd could not load %s (%s)", j.path, fields["LoadState"])
	}
	_, err = s.command(ctx, "enable", "--now", j.id)
	return false, err
}

func (s systemd) stop(ctx context.Context, j job) error {
	if err := s.reload(ctx); err != nil {
		return err
	}
	if _, err := s.checkLoaded(ctx, j); err != nil {
		return err
	}
	_, err := s.command(ctx, "disable", "--now", j.id)
	return err
}

func (s systemd) status(ctx context.Context, j job) (Status, error) {
	status := Status{Logs: fmt.Sprintf("journalctl --%s -u %s", s.scope, j.id)}
	if s.scope == System {
		status.Logs = "journalctl -u " + j.id
	}
	fields, err := s.checkLoaded(ctx, j)
	if err != nil {
		return status, err
	}
	if fields["LoadState"] == "not-found" {
		status.Native = "systemd definition has not been loaded"
		return status, nil
	}
	status.Native = fmt.Sprintf("state: %s (%s)\nautostart: %s\nresult: %s\nlast exit status: %s",
		fields["ActiveState"], fields["SubState"], fields["UnitFileState"], fields["Result"], fields["ExecMainStatus"])
	return status, nil
}

func (s systemd) reload(ctx context.Context) error {
	_, err := s.command(ctx, "daemon-reload")
	return err
}
