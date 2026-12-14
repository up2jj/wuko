package service

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/process/processtest"
)

func TestLaunchdServiceLifecycle(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	native := &processtest.Executor{Strict: true}
	m.native = launchd{runner{"/bin/launchctl", native}, "gui/501", filepath.Join(m.dir, "logs"), os.Geteuid()}
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	missing := assertionExit(launchdNoService)
	loaded := output("state = running\npath = " + j.path + "\nlast exit code = 0\nenvironment = { PRIVATE = avoid-printing-this }\n")
	native.Replies = []processtest.Reply{
		missing, missing, {}, {}, // Install
		loaded, output("disabled services = {}"), // Status
		loaded, {}, {}, // Stop
		missing, output("\"" + j.id + "\" => disabled\n"), // Status
		missing, {}, {}, // Start
		loaded, {}, {}, // Uninstall
	}
	if result, err := m.Install(t.Context(), "backup", options); err != nil || result.Pending {
		t.Fatalf("install = %+v, %v", result, err)
	}
	status, err := m.Status(t.Context(), "backup")
	if err != nil || !strings.Contains(status.Native, "state: running") || strings.Contains(status.Native, "PRIVATE") {
		t.Fatalf("running status = %+v, %v", status, err)
	}
	if err := m.Stop(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, m, "autostart: disabled")
	if err := m.Start(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	if err := m.Uninstall(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	domain := "gui/501"
	target := domain + "/" + j.id
	assertCalls(t, native.Calls(), [][]string{
		{"print", target}, {"print", target}, {"enable", target}, {"bootstrap", domain, j.path},
		{"print", target}, {"print-disabled", domain},
		{"print", target}, {"disable", target}, {"bootout", target},
		{"print", target}, {"print-disabled", domain},
		{"print", target}, {"enable", target}, {"bootstrap", domain, j.path},
		{"print", target}, {"disable", target}, {"bootout", target},
	})
}

func TestLaunchdInstallWaitsForGraphicalLogin(t *testing.T) {
	t.Parallel()
	m, options := fixture(t)
	missing := assertionExit(launchdNoDomain)
	native := &processtest.Executor{Strict: true, Replies: []processtest.Reply{
		missing, missing, {}, // Install
		missing, output("disabled services = {}"), // Status
		missing, {}, // Stop
	}}
	manager := launchd{runner{"/bin/launchctl", native}, "gui/501", filepath.Join(m.dir, "logs"), os.Geteuid()}
	m.native = manager
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := m.Install(t.Context(), "backup", options)
	if err != nil || !installed.Pending {
		t.Fatalf("install = %+v, %v", installed, err)
	}
	assertStatus(t, m, "waiting for a graphical login")
	if err := m.Stop(t.Context(), "backup"); err != nil {
		t.Fatal(err)
	}
	userDomain := manager.controlDomain(launchRegistration{})
	target := "gui/501/" + j.id
	assertCalls(t, native.Calls(), [][]string{
		{"print", target}, {"print", target}, {"enable", userDomain + "/" + j.id},
		{"print", target}, {"print-disabled", userDomain},
		{"print", target}, {"disable", userDomain + "/" + j.id},
	})
}

func TestLaunchdStartsAnAlreadyRegisteredService(t *testing.T) {
	t.Parallel()
	m, _ := fixture(t)
	native := &processtest.Executor{Strict: true}
	manager := launchd{runner{"/bin/launchctl", native}, "gui/501", m.dir, os.Geteuid()}
	m.native = manager
	j, err := m.job("backup")
	if err != nil {
		t.Fatal(err)
	}
	registered := output("state = not running\nruns = 0\npath = " + j.path + "\n")
	native.Replies = []processtest.Reply{registered, output("disabled services = {}"), registered, {}, {}}
	status, err := manager.status(t.Context(), j)
	if err != nil || !strings.Contains(status.Native, "waiting for launchd to start it") {
		t.Fatalf("registered status = %+v, %v", status, err)
	}
	if _, err := manager.start(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	target := manager.target(j)
	assertCalls(t, native.Calls(), [][]string{
		{"print", target}, {"print-disabled", manager.domain},
		{"print", target}, {"enable", target}, {"kickstart", target},
	})
}

func TestServiceDefinitionsPreserveArgumentsAndRuntimeAccount(t *testing.T) {
	t.Parallel()
	d := definition{
		Options: Options{
			Executable: "/installed/wuko & \"tools\"",
			Workflow:   "/flow/files/workflow $d-%H<'&.yaml",
			WorkingDir: "/flow/%H & \"folder\" ",
			Target:     "--$example",
		},
		account: &user.User{Uid: "502", Username: "workflow", HomeDir: "/var/workflow"},
	}
	unit := systemd{scope: System}
	contents := string(unit.render(job{id: "wuko-backup.service"}, d))
	for _, part := range []string{
		"User=502", "WantedBy=multi-user.target", "Environment=\"HOME=/var/workflow\"",
		"WorkingDirectory=/flow/%%H & \"folder\" /.",
		`ExecStart=:"/installed/wuko & \"tools\"" "run" "--file" "/flow/files/workflow $d-%%H<'&.yaml"`,
		`"--" "--$example"`,
		"Restart=on-failure", "KillMode=mixed", "TimeoutStopSec=60s",
	} {
		if !strings.Contains(contents, part) {
			t.Errorf("unit missing %q in %s", part, contents)
		}
	}
	l := launchd{domain: "system", logs: "/var/log/wuko"}
	parser := xml.NewDecoder(strings.NewReader(string(l.render(job{id: "com.wuko.workflow.backup"}, d))))
	var values []string
	for {
		token, err := parser.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if start, ok := token.(xml.StartElement); ok && start.Name.Local == "string" {
			var value string
			if err := parser.DecodeElement(&value, &start); err != nil {
				t.Fatal(err)
			}
			values = append(values, value)
		}
	}
	want := append([]string{"com.wuko.workflow.backup"}, d.args()...)
	want = append(want, d.WorkingDir, "workflow", "/var/workflow", "/dev/null",
		"/var/log/wuko/com.wuko.workflow.backup.502.stdout.log", "/var/log/wuko/com.wuko.workflow.backup.502.stderr.log")
	if diff := cmp.Diff(want, values); diff != "" {
		t.Errorf("plist values (-want +got):\n%s", diff)
	}
}
