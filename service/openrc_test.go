package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/process/processtest"
)

func testLinux(t *testing.T, commands *processtest.Executor) *linuxManagers {
	t.Helper()
	dir := t.TempDir()
	return &linuxManagers{
		systemd:      systemd{runner{"/bin/systemctl", commands}, User},
		systemdDir:   filepath.Join(dir, "units"),
		systemdState: filepath.Join(dir, "systemd"),
		openrc: openrc{
			scope: User, exec: commands,
			config:  filepath.Join(dir, "rc"),
			state:   filepath.Join(dir, "openrc"),
			session: filepath.Join(dir, "session"),
			logs:    filepath.Join(dir, "logs"),
			service: "/sbin/rc-service", statusCmd: "/bin/rc-status", update: "/sbin/rc-update",
		},
	}
}

func TestLinuxManagerSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		sd, rc     bool
		replies    []processtest.Reply
		backend    string
	}{
		{"container with both tools", "auto", false, false, nil, ""},
		{"systemd degraded", "auto", true, false, []processtest.Reply{output("SystemState=degraded")}, "systemd"},
		{"openrc", "auto", false, true, []processtest.Reply{output("default")}, "openrc"},
		{"ambiguous", "auto", true, true, []processtest.Reply{output("SystemState=running"), output("default")}, ""},
		{"stale systemd marker", "auto", true, true, []processtest.Reply{assertionExit(1), output("default")}, "openrc"},
		{"stale OpenRC marker", "auto", true, true, []processtest.Reply{output("SystemState=running"), assertionExit(1)}, "systemd"},
		{"offline", "auto", true, false, []processtest.Reply{output("SystemState=offline")}, ""},
		{"explicit", "openrc", true, true, []processtest.Reply{output("default")}, "openrc"},
		{"unavailable override", "systemd", false, true, nil, ""},
		{"no runlevel", "auto", false, true, []processtest.Reply{output("\n")}, ""},
		{"inaccessible", "auto", false, true, []processtest.Reply{assertionExit(1)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmds := &processtest.Executor{Strict: true, Replies: tc.replies}
			l := testLinux(t, cmds)
			if tc.sd {
				testfs.MkdirAll(t, l.systemdState, 0755)
			}
			if tc.rc {
				testfs.Write(t, filepath.Join(l.openrc.state, "softlevel"), "default")
			}
			got, err := l.active(t.Context(), tc.want)
			if got != tc.backend || (err != nil) != (tc.backend == "") || len(cmds.Calls()) != len(tc.replies) {
				t.Fatalf("active = %q, %v, calls = %v", got, err, cmds.Calls())
			}
		})
	}
}

func TestExistingDefinitionDeterminesBackend(t *testing.T) {
	t.Parallel()
	l := testLinux(t, &processtest.Executor{Strict: true})
	testfs.Write(t, filepath.Join(l.systemdDir, "wuko-backup.service"), "unit")
	if got, err := l.installed("backup", "auto"); err != nil || got != "systemd" {
		t.Fatalf("existing service = %q, %v", got, err)
	}
	if _, err := l.installed("backup", "openrc"); err == nil {
		t.Fatal("accepted a conflicting override")
	}
	testfs.Write(t, filepath.Join(l.openrc.config, "init.d/wuko-backup"), "script")
	if _, err := l.installed("backup", "auto"); err == nil || !strings.Contains(err.Error(), "--backend") {
		t.Fatalf("ambiguous service = %v", err)
	}
	if got, err := l.installed("backup", "openrc"); err != nil || got != "openrc" {
		t.Fatalf("explicit choice = %q, %v", got, err)
	}
}

func TestOpenRCDeferredSession(t *testing.T) {
	t.Parallel()
	cmds := &processtest.Executor{Reply: output("default")}
	l := testLinux(t, cmds)
	m := &Manager{linux: l, kind: "auto", scope: User, uid: os.Geteuid()}
	r := l.openrc
	testfs.Write(t, filepath.Join(r.config, "rc.conf"), "rc_default_runlevel=\"work\"\n")
	testfs.Write(t, filepath.Join(r.state, "softlevel"), "default")
	j := job{id: "wuko-backup", path: filepath.Join(r.config, "init.d/wuko-backup"), openrc: true}
	testfs.MkdirAll(t, filepath.Dir(j.path), 0755)
	if err := createDefinition(j, r.render(j, definition{})); err != nil {
		t.Fatal(err)
	}
	if pending, err := r.start(t.Context(), j, true); err != nil || !pending {
		t.Fatalf("deferred = %v, %v", pending, err)
	}
	link := filepath.Join(r.config, "runlevels/work", j.id)
	if target, err := os.Readlink(link); err != nil || target != j.path {
		t.Fatalf("autostart = %q, %v", target, err)
	}
	assertStatus(t, m, "autostart: enabled")
	assertStatus(t, m, "unknown")
	if err := m.Uninstall(t.Context(), "backup"); err == nil || !strings.Contains(err.Error(), "definition retained") {
		t.Fatalf("uninstall without a session = %v", err)
	}
	assertStatus(t, m, "autostart: disabled")
	if err := os.Symlink("/another/service", link); err != nil {
		t.Fatal(err)
	}
	if _, err := r.start(t.Context(), j, true); err == nil {
		t.Fatal("accepted a foreign link")
	}
	if target, err := os.Readlink(link); err != nil || target != "/another/service" {
		t.Fatalf("foreign link changed: %q, %v", target, err)
	}
	for _, call := range cmds.Calls() {
		if call.Command != r.statusCmd {
			t.Errorf("unexpected command without session: %s", call.Command)
		}
	}
}

func TestOpenRCStartAfterCompletion(t *testing.T) {
	t.Parallel()
	cmds := &processtest.Executor{Strict: true}
	r := testLinux(t, cmds).openrc
	j := job{id: "wuko-backup", path: filepath.Join(r.config, "init.d/wuko-backup"), openrc: true}
	testfs.Write(t, filepath.Join(r.state, "softlevel"), "default")
	testfs.Write(t, filepath.Join(r.session, "softlevel"), "default")
	testfs.Write(t, filepath.Join(r.config, "rc.conf"), "rc_default_runlevel=default")
	if err := r.enable(t.Context(), j, false, true); err != nil {
		t.Fatal(err)
	}
	completed := assertionExit(3)
	completed.Result.Stdout = " * status: completed"
	cmds.Replies = []processtest.Reply{output("default"), output("default"), output(j.path), completed, {}, {}, output("default"), output("default"), output("/foreign/script")}
	if pending, err := r.start(t.Context(), j, false); err != nil || pending {
		t.Fatalf("start = %v, %v", pending, err)
	}
	assertCalls(t, cmds.Calls(), [][]string{{"-r"}, {"--user", "-r"}, {"--user", "--resolve", j.id}, {"--user", j.id, "status"}, {"--user", j.id, "stop"}, {"--user", j.id, "start"}})
	if err := r.stop(t.Context(), j); err == nil || !strings.Contains(err.Error(), "instead of") {
		t.Fatalf("stop foreign = %v", err)
	}
}

func TestOpenRCScriptPreservesArguments(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	options.Target = "a ' $HOME $(echo invalid) * ; end"
	d, err := m.definition(options)
	if err != nil {
		t.Fatal(err)
	}
	r := openrc{scope: User, logs: filepath.Dir(options.Workflow)}
	j := job{id: "wuko-backup", path: filepath.Join(t.TempDir(), "wuko-backup"), openrc: true}
	data := r.render(j, d)
	if err := createDefinition(j, data); err != nil {
		t.Fatal(err)
	}
	if _, err := readDefinition(j, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	// Use a recording executable so the test cannot call a real manager.
	dir := t.TempDir()
	testfs.WriteFile(t, filepath.Join(dir, "start-stop-daemon"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0755)
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `. "$1"; start`, "sh", j.path)
	cmd.Env = []string{"PATH=" + dir}
	args, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	_, tail, ok := strings.Cut(string(args), "__openrc-supervise\n")
	if !ok {
		t.Fatalf("supervisor missing: %s", args)
	}
	want := append([]string{r.logBase(j, d) + ".success"}, d.args()[1:]...)
	if diff := cmp.Diff(want, strings.Split(strings.TrimSuffix(tail, "\n"), "\n")); diff != "" {
		t.Fatalf("arguments (-want +got):\n%s", diff)
	}
	testfs.WriteFile(t, j.path, append(data, 'x'), 0755)
	if _, err := readDefinition(j, os.Geteuid()); err == nil {
		t.Fatal("accepted edited script")
	}
}

func TestSupervisorRestartsOnlyFailures(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		success := supervise(t.Context(), func(context.Context) error {
			calls++
			if calls == 1 {
				return errors.New("failed")
			}
			return nil
		})
		if !success || calls != 2 || time.Since(start) != 5*time.Second {
			t.Fatalf("completed=%t runs=%d elapsed=%v", success, calls, time.Since(start))
		}
	})
}

func TestSupervisorStopDuringRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		calls := 0
		if supervise(ctx, func(context.Context) error { calls++; return errors.New("failed") }) || calls != 1 {
			t.Fatalf("stopped with %d attempts", calls)
		}
	})
}

func TestMissingServiceNeedsNoActiveManager(t *testing.T) {
	t.Parallel()
	l := testLinux(t, &processtest.Executor{Strict: true})
	m := &Manager{linux: l, kind: "auto", scope: User, uid: os.Geteuid()}
	if status, err := m.Status(t.Context(), "backup"); err != nil || status.Installed {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := m.Stop(t.Context(), "backup"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("stop = %v", err)
	}
	if _, err := m.Install(t.Context(), "backup", Options{}); err == nil || !strings.Contains(err.Error(), "no active service manager") {
		t.Fatalf("install = %v", err)
	}
}

func TestOpenRCDisableAfterRunlevelChange(t *testing.T) {
	t.Parallel()
	r := testLinux(t, &processtest.Executor{Strict: true}).openrc
	j := job{id: "wuko-backup", path: filepath.Join(r.config, "init.d/wuko-backup"), openrc: true}
	for _, level := range []string{"first", "second"} {
		testfs.Write(t, filepath.Join(r.config, "rc.conf"), "rc_default_runlevel="+level)
		if err := r.enable(t.Context(), j, false, true); err != nil {
			t.Fatal(err)
		}
	}
	levels, err := r.autostartLevels(j)
	if diff := cmp.Diff([]string{"first", "second"}, levels); err != nil || diff != "" {
		t.Fatalf("levels, err = %v (-want +got):\n%s", err, diff)
	}
	if err := r.enable(t.Context(), j, false, false); err != nil {
		t.Fatal(err)
	}
	if levels, err := r.autostartLevels(j); err != nil || len(levels) != 0 {
		t.Fatalf("levels after disable = %v, %v", levels, err)
	}
}

func TestOpenRCSystemDefaultRunlevel(t *testing.T) {
	t.Parallel()
	r := openrc{scope: System, config: t.TempDir()}
	testfs.Write(t, filepath.Join(r.config, "rc.conf"), "rc_default_runlevel=main")
	testfs.Write(t, filepath.Join(r.config, "rc.conf.d/10-a.conf"), "rc_default_runlevel=first")
	testfs.Write(t, filepath.Join(r.config, "rc.conf.d/20-b.conf"), "rc_default_runlevel=\"server\"")
	testfs.Write(t, filepath.Join(r.config, "rc.conf.d/30-c.bak"), "rc_default_runlevel=ignored")
	for init, want := range map[bool]string{false: "default", true: "server"} {
		r.openrcInit = init
		if got, err := r.defaultLevel(); err != nil || got != want {
			t.Errorf("openrc-init %t: level = %q, %v, want %q", init, got, err, want)
		}
	}
}
