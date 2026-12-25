package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// defaultLevel returns the runlevel entered at boot or at session start.
//
// rc.conf is shell. Only handle literal runlevels here; do not source a
// user's configuration from a privileged process or guess a dynamic value.
func (r openrc) defaultLevel() (string, error) {
	level := "default"
	var configs []string
	switch {
	case r.scope == User:
		// openrc-user does not read rc.conf.d.
		configs = []string{"/etc/rc.conf", "/etc/user/rc.conf", filepath.Join(r.config, "rc.conf")}
	case r.openrcInit:
		dropIns, err := filepath.Glob(filepath.Join(r.config, "rc.conf.d", "*.conf"))
		if err != nil {
			return "", err
		}
		configs = append([]string{filepath.Join(r.config, "rc.conf")}, dropIns...)
	default:
		// Other init programs name the runlevel themselves.
		return level, nil
	}
	for _, path := range configs {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			v, ok := strings.CutPrefix(strings.TrimSpace(line), "rc_default_runlevel=")
			if !ok {
				continue
			}
			v, _, _ = strings.Cut(v, "#")
			v = strings.Trim(strings.TrimSpace(v), "' \"")
			if !validName.MatchString(v) {
				return "", fmt.Errorf("cannot determine rc_default_runlevel in %s", path)
			}
			level = v
		}
	}
	return level, nil
}

func (r openrc) autostartLink(j job, level string) string {
	return filepath.Join(r.config, "runlevels", level, j.id)
}

// autostartLevels returns every runlevel that starts j. The default runlevel
// may have changed since installation, so looking only there is not enough.
func (r openrc) autostartLevels(j job) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(r.config, "runlevels"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("listing OpenRC runlevels: %w", err)
	}
	var levels []string
	for _, entry := range entries {
		link := r.autostartLink(j, entry.Name())
		target, err := os.Readlink(link)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking OpenRC autostart %s: %w", link, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(link), target)
		}
		if filepath.Clean(target) != j.path {
			return nil, fmt.Errorf("refusing to change existing OpenRC link %s to %s", link, target)
		}
		levels = append(levels, entry.Name())
	}
	return levels, nil
}

// enable adds j to the default runlevel, or removes it from all runlevels.
func (r openrc) enable(ctx context.Context, j job, active, enable bool) error {
	levels, err := r.autostartLevels(j)
	if err != nil {
		return err
	}
	if enable {
		level, err := r.defaultLevel()
		if err != nil || slices.Contains(levels, level) {
			return err
		}
		levels = []string{level}
	}
	for _, level := range levels {
		if err := r.setAutostart(ctx, j, level, active, enable); err != nil {
			return err
		}
	}
	after, err := r.autostartLevels(j)
	if err != nil {
		return err
	}
	for _, level := range levels {
		if slices.Contains(after, level) != enable {
			return fmt.Errorf("OpenRC did not update %s", r.autostartLink(j, level))
		}
	}
	return nil
}

func (r openrc) setAutostart(ctx context.Context, j job, level string, active, enable bool) error {
	link := r.autostartLink(j, level)
	owner := os.Geteuid()
	for _, dir := range []string{r.config, filepath.Join(r.config, "runlevels"), filepath.Dir(link)} {
		var err error
		if !active && enable {
			err = ensureDirectory(dir, owner, 0755)
		} else {
			err = checkDirectory(dir, owner)
		}
		if err != nil {
			return err
		}
	}
	if active {
		action := "del"
		if enable {
			action = "add"
		}
		_, err := r.command(ctx, r.update, action, j.id, level)
		return err
	}
	// rc-update --user exits before it can touch the runlevel without
	// XDG_RUNTIME_DIR. OpenRC loads these same links at session startup.
	if enable {
		return os.Symlink(j.path, link)
	}
	return os.Remove(link)
}
