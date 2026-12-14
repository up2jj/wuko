package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/process/processtest"
)

func TestSystemdServiceLifecycle(t *testing.T) {
	t.Parallel()
	m, d := fixture(t)
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	active := "LoadState=loaded\nFragmentPath=" + j.path + "\nActiveState=active\nSubState=running\nUnitFileState=enabled\n"
	stopped := "LoadState=loaded\nFragmentPath=" + j.path + "\nActiveState=inactive\nUnitFileState=disabled\n"
	native := &processtest.Executor{Strict: true, Replies: []processtest.Reply{
		output("LoadState=not-found\n"), {}, output(stopped), {}, // Install
		output(active),         // Status
		{}, output(active), {}, // Stop
		output(stopped),         // Status after stop and reinstall
		{}, output(stopped), {}, // Start
		{}, output(active), {}, {}, // Uninstall
	}}
	m.native = systemd{runner{"/usr/bin/systemctl", native}, User}
	if result, err := m.Install(t.Context(), "backup", d); err != nil || result.Path != j.path || result.Existing {
		t.Fatalf("install = %+v, %v", result, err)
	}
	assertStatus(t, m, "autostart: enabled")
	if err := m.Stop(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	if result, err := m.Install(t.Context(), "backup", d); err != nil || !result.Existing {
		t.Fatalf("reinstall = %+v, %v", result, err)
	}
	assertStatus(t, m, "autostart: disabled")
	if err := m.Start(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	if err := m.Uninstall(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	if status, err := m.Status(t.Context(), "backup"); err != nil || status.Installed {
		t.Fatalf("removed status = %+v, %v", status, err)
	}
	want := [][]string{
		{"show"}, {"daemon-reload"}, {"show"}, {"enable", "--now", j.id}, {"show"},
		{"daemon-reload"}, {"show"}, {"disable", "--now", j.id}, {"show"},
		{"daemon-reload"}, {"show"}, {"enable", "--now", j.id},
		{"daemon-reload"}, {"show"}, {"disable", "--now", j.id}, {"daemon-reload"},
	}
	calls := native.Calls()
	for i := range calls {
		if diff := cmp.Diff([]string{"--user", "--no-pager", "--no-ask-password"}, calls[i].Args[:3]); diff != "" {
			t.Fatalf("manager scope (-want +got):\n%s", diff)
		}
		calls[i].Args = calls[i].Args[3:]
		if calls[i].Args[0] == "show" {
			calls[i].Args = calls[i].Args[:1]
		}
	}
	assertCalls(t, calls, want)
}

func TestConcurrentIdenticalServiceInstallsActivateOnce(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	native := &processtest.Executor{Strict: true, Replies: []processtest.Reply{
		output("LoadState=not-found\n"), {}, output("LoadState=loaded\nFragmentPath=" + j.path + "\n"), {},
	}}
	m.native = systemd{runner{"/usr/bin/systemctl", native}, User}
	type outcome struct {
		result InstallResult
		err    error
	}
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := m.Install(t.Context(), "backup", options)
			done <- outcome{result, err}
		}()
	}
	first, second := <-done, <-done
	if first.err != nil || second.err != nil || first.result.Existing == second.result.Existing {
		t.Fatalf("concurrent installs = %+v, %+v", first, second)
	}
	if got := len(native.Calls()); got != 4 {
		t.Fatalf("native calls = %d, want four calls for one activation", got)
	}
}

func TestServiceInstallRefusesForeignAndModifiedDefinitions(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"foreign", "modified"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, options := fixture(t)
			j, err := m.job("backup")
			if err != nil {
				t.Fatal(err)
			}
			data := []byte("[Unit]\n")
			if name == "modified" {
				data = append(seal(j, data, unitHeader), []byte("modified\n")...)
			}
			testfs.MkdirAll(t, m.dir, 0o755)
			testfs.WriteFile(t, j.path, data, 0o644)
			if _, err := m.Install(t.Context(), "backup", options); err == nil || !strings.Contains(err.Error(), "foreign or modified") {
				t.Fatalf("install error = %v", err)
			}
			if err := m.Uninstall(t.Context(), "backup"); err == nil || !strings.Contains(err.Error(), "foreign or modified") {
				t.Fatalf("uninstall error = %v", err)
			}
			got, err := os.ReadFile(j.path)
			if err != nil || string(got) != string(data) {
				t.Fatalf("foreign file = %q, %v", got, err)
			}
		})
	}
}

func TestServiceRetainsDefinitionAfterNativeFailure(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	loaded := output("LoadState=loaded\nFragmentPath=" + j.path + "\n")
	fail := processtest.Reply{Err: errors.New("manager failed")}
	native := &processtest.Executor{Strict: true, Replies: []processtest.Reply{
		output("LoadState=not-found\n"), {}, loaded, fail,
		{}, loaded, fail,
		{}, loaded, {}, fail,
		{}, loaded, {}, {},
	}}
	m.native = systemd{runner{"/usr/bin/systemctl", native}, User}
	for _, attempt := range []struct {
		run  func() error
		want string
	}{
		{func() error { _, err := m.Install(t.Context(), "backup", options); return err }, "definition saved"},
		{func() error { return m.Uninstall(t.Context(), "backup") }, "definition retained"},
		{func() error { return m.Uninstall(t.Context(), "backup") }, "removal could not be reloaded"},
	} {
		if err := attempt.run(); err == nil || !strings.Contains(err.Error(), attempt.want) {
			t.Fatalf("error = %v, want %q", err, attempt.want)
		}
		if _, err := readDefinition(j, m.owner()); err != nil {
			t.Fatalf("recognizing recoverable definition: %v", err)
		}
	}
	if err := m.Uninstall(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
}

func TestServiceInstallRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	for _, name := range []string{"../backup", "Backup", "-backup", "backup\nservice"} {
		if _, err := m.Install(t.Context(), name, options); err == nil || !strings.Contains(err.Error(), "invalid service name") {
			t.Errorf("name %q: error = %v", name, err)
		}
	}
	if _, err := New("other"); err == nil || !strings.Contains(err.Error(), "invalid service scope") {
		t.Errorf("scope error = %v", err)
	}
	m.scope = System
	if _, err := m.definition(options); err == nil || !strings.Contains(err.Error(), "require --run-as") {
		t.Errorf("no system runtime account: %v", err)
	}
}

func fixture(t *testing.T) (*Manager, Options) {
	t.Helper()
	dir := t.TempDir()
	options := Options{
		Executable: filepath.Join(dir, "installed wuko"),
		Workflow:   filepath.Join(dir, "workflow.yml"),
	}
	testfs.WriteFile(t, options.Executable, nil, 0o755)
	testfs.WriteFile(t, options.Workflow, nil, 0o600)
	return &Manager{
		scope: User, uid: os.Geteuid(), dir: filepath.Join(dir, "units"),
		exec:   process.LocalExecutor{},
		native: systemd{runner{"/usr/bin/systemctl", &processtest.Executor{Strict: true}}, User},
	}, options
}

func assertStatus(t *testing.T, m *Manager, contains string) {
	t.Helper()
	status, err := m.Status(t.Context(), "backup")
	if err != nil || !status.Installed || !strings.Contains(status.Native, contains) {
		t.Fatalf("status = %+v, %v; want %q", status, err, contains)
	}
}

func output(text string) processtest.Reply {
	return processtest.Reply{Result: process.Result{Stdout: text}}
}

func assertionExit(code int) processtest.Reply {
	return processtest.Reply{Result: process.Result{ExitCode: code}, Err: &process.ExitError{Code: code}}
}

func assertCalls(t *testing.T, calls []process.Options, want [][]string) {
	t.Helper()
	var got [][]string
	for _, call := range calls {
		got = append(got, call.Args)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("native commands (-want +got):\n%s", diff)
	}
}
