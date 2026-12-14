package service

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type launchd struct {
	runner
	domain string
	logs   string
	uid    int
}

// launchctl returns these bootstrap status codes for absent domains and jobs.
const (
	launchdNoDomain  = 112
	launchdNoService = 113
)

func (l launchd) names(name string) (string, string) {
	id := "com.wuko.workflow." + name
	return id, id + ".plist"
}

func (l launchd) target(j job) string { return l.domain + "/" + j.id }

func (l launchd) logPaths(j job, d definition) [2]string {
	log := filepath.Join(l.logs, j.id)
	if d.account != nil {
		log += "." + d.account.Uid
	}
	return [2]string{log + ".stdout.log", log + ".stderr.log"}
}

func (l launchd) render(j job, d definition) []byte {
	var out strings.Builder
	out.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>`)
	plistString(&out, j.id)
	out.WriteString("\n  <key>ProgramArguments</key><array>")
	for _, arg := range d.args() {
		plistString(&out, arg)
	}
	out.WriteString("</array>\n  <key>WorkingDirectory</key>")
	plistString(&out, d.WorkingDir)
	if d.account != nil {
		out.WriteString("\n  <key>UserName</key>")
		plistString(&out, d.account.Username)
		out.WriteString("\n  <key>EnvironmentVariables</key><dict><key>HOME</key>")
		plistString(&out, d.account.HomeDir)
		out.WriteString("</dict>")
	}
	logs := l.logPaths(j, d)
	out.WriteString("\n  <key>StandardInPath</key><string>/dev/null</string>\n  <key>StandardOutPath</key>")
	plistString(&out, logs[0])
	out.WriteString("\n  <key>StandardErrorPath</key>")
	plistString(&out, logs[1])
	fmt.Fprintf(&out, "\n  <key>RunAtLoad</key><true/>\n  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>\n  <key>ThrottleInterval</key><integer>5</integer>\n  <key>ExitTimeOut</key><integer>%d</integer>\n</dict>\n</plist>\n", stopTimeoutSeconds)
	return seal(j, []byte(out.String()), plistHeader)
}

func plistString(out *strings.Builder, value string) {
	out.WriteString("<string>")
	_ = xml.EscapeText(out, []byte(value))
	out.WriteString("</string>")
}

func (l launchd) prepare(j job, d definition) error {
	mode := os.FileMode(0o700)
	uid := l.uid
	if d.account != nil {
		mode = 0o755 // The runtime account must be able to traverse the system log directory.
		owner, err := strconv.Atoi(d.account.Uid)
		if err != nil {
			return fmt.Errorf("resolving launchd log owner: %w", err)
		}
		uid = owner
	}
	if err := ensureDirectory(l.logs, l.uid, mode); err != nil {
		return err
	}
	for _, path := range l.logPaths(j, d) {
		if err := createLog(path, uid); err != nil {
			return err
		}
	}
	return nil
}

func createLog(path string, uid int) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		info, inspectErr := os.Lstat(path)
		if inspectErr != nil {
			return fmt.Errorf("checking launchd log %s: %w", path, inspectErr)
		}
		if info.Mode().IsRegular() && ownedBy(info, uid) && info.Mode().Perm()&0o077 == 0 {
			return nil
		}
		return fmt.Errorf("unsafe launchd log %s: expected a private file owned by UID %d", path, uid)
	}
	if err != nil {
		return fmt.Errorf("creating launchd log %s: %w", path, err)
	}
	if uid != os.Geteuid() {
		if err := file.Chown(uid, -1); err != nil {
			_ = file.Close()
			_ = os.Remove(path)
			return fmt.Errorf("setting launchd log owner %s: %w", path, err)
		}
	}
	return file.Close()
}

type launchRegistration struct {
	domainAvailable bool
	loaded          bool
	detail          string
}

func (l launchd) inspect(ctx context.Context, j job) (launchRegistration, error) {
	result, err := l.run(ctx, "print", l.target(j))
	if err == nil {
		return launchRegistration{domainAvailable: true, loaded: true, detail: result.Stdout}, nil
	}
	if ctx.Err() == nil {
		switch result.ExitCode {
		case launchdNoService:
			return launchRegistration{domainAvailable: true}, nil
		case launchdNoDomain:
			if l.domain != "system" {
				return launchRegistration{}, nil
			}
		}
	}
	return launchRegistration{}, err
}

func (l launchd) checkNew(ctx context.Context, j job) error {
	registration, err := l.inspect(ctx, j)
	if err != nil {
		return err
	}
	if registration.loaded {
		return fmt.Errorf("launchd already has a registration for %s", l.target(j))
	}
	return nil
}

func (l launchd) checkLoaded(ctx context.Context, j job) (launchRegistration, error) {
	registration, err := l.inspect(ctx, j)
	if err == nil && registration.loaded {
		path := launchField(registration.detail, "path")
		if path != j.path && !sameFile(path, j.path) {
			return launchRegistration{}, fmt.Errorf("cannot verify that launchd registration %s comes from %s", l.target(j), j.path)
		}
	}
	return registration, err
}

// The GUI and per-user domains share launchd's persisted enablement for agents.
// The per-user domain also lets SSH invocations configure the next GUI login.
func (l launchd) controlDomain(registration launchRegistration) string {
	if registration.domainAvailable {
		return l.domain
	}
	return "user/" + strconv.Itoa(l.uid)
}

func (l launchd) start(ctx context.Context, j job, installing bool) (bool, error) {
	registration, err := l.checkLoaded(ctx, j)
	if err != nil {
		return false, err
	}
	if !registration.domainAvailable && !installing {
		return false, fmt.Errorf("launchd domain %s is unavailable; start this agent from a graphical login", l.domain)
	}
	if _, err := l.run(ctx, "enable", l.controlDomain(registration)+"/"+j.id); err != nil {
		return false, fmt.Errorf("enabling launchd autostart: %w", err)
	}
	if !registration.domainAvailable {
		return true, nil
	}
	if !registration.loaded {
		// RunAtLoad starts the process as part of bootstrap, including finite workflows.
		_, err := l.run(ctx, "bootstrap", l.domain, j.path)
		return false, err
	}
	if installing {
		return false, nil
	}
	_, err = l.run(ctx, "kickstart", l.target(j))
	return false, err
}

func (l launchd) stop(ctx context.Context, j job) error {
	registration, err := l.checkLoaded(ctx, j)
	if err != nil {
		return err
	}
	if _, err := l.run(ctx, "disable", l.controlDomain(registration)+"/"+j.id); err != nil {
		return fmt.Errorf("disabling launchd autostart: %w", err)
	}
	if registration.loaded {
		_, err = l.run(ctx, "bootout", l.target(j))
		if err != nil && ctx.Err() == nil {
			// A logout can remove the service between inspection and bootout.
			if after, inspectErr := l.inspect(ctx, j); inspectErr == nil && !after.loaded {
				return nil
			}
		}
	}
	return err
}

func (l launchd) status(ctx context.Context, j job) (Status, error) {
	status := Status{Logs: filepath.Join(l.logs, j.id) + "*.log"}
	registration, err := l.checkLoaded(ctx, j)
	if err != nil {
		return status, err
	}
	result, err := l.run(ctx, "print-disabled", l.controlDomain(registration))
	if err != nil {
		return status, err
	}
	autostart := "enabled"
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " => ")
		if ok && key == strconv.Quote(j.id) {
			switch strings.TrimSpace(value) {
			case "disabled", "true":
				autostart = "disabled"
			case "enabled", "false":
			default:
				autostart = "unknown"
			}
			break
		}
	}
	state := "not registered"
	if registration.loaded {
		state = launchField(registration.detail, "state")
		if state == "not running" && autostart == "enabled" && launchField(registration.detail, "runs") == "0" {
			state = "registered, waiting for launchd to start it"
		} else if state == "" {
			state = "registered"
		}
	} else if !registration.domainAvailable && autostart == "enabled" {
		state = "waiting for a graphical login"
	}
	status.Native = "state: " + state + "\nautostart: " + autostart
	if exit := launchField(registration.detail, "last exit code"); exit != "" {
		status.Native += "\nlast exit status: " + exit
	}
	return status, nil
}

func launchField(detail, field string) string {
	for line := range strings.SplitSeq(detail, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), field+" = "); ok {
			return value
		}
	}
	return ""
}

func (launchd) reload(context.Context) error { return nil }
