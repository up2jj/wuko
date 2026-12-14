package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up2jj/wuko/internal/polltest"
	"github.com/up2jj/wuko/internal/testfs"
)

// Opt-in locally; CI requires this suite with a lingering user manager. It
// drives the real systemctl --user, so it catches what the recording executor
// cannot, such as the child losing the session bus environment.
func TestSystemdUserServiceIntegration(t *testing.T) {
	if os.Getenv("WUKO_SERVICE_INTEGRATION") != "1" {
		t.Skip("set WUKO_SERVICE_INTEGRATION=1 with a running systemd user manager")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "wuko")
	if out, err := exec.Command("go", "build", "-o", binary, "..").CombinedOutput(); err != nil {
		t.Fatalf("building wuko: %v\n%s", err, out)
	}
	marker := filepath.Join(dir, "ran")
	workflow := filepath.Join(dir, "workflow.yaml")
	testfs.WriteFile(t, workflow, fmt.Appendf(nil, `version: 1
name: service-integration
steps:
  - id: mark
    type: shell
    with:
      script: echo ran > %q
`, marker), 0o600)

	m, err := New(User)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("ci-%d", os.Getpid())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if status, err := m.Status(ctx, name); err == nil && status.Installed {
			if err := m.Uninstall(ctx, name); err != nil {
				t.Errorf("cleanup uninstall: %v", err)
			}
		}
	})

	if _, err := m.Install(t.Context(), name, Options{Executable: binary, Workflow: workflow}); err != nil {
		t.Fatal(err)
	}
	polltest.Until(t, 30*time.Second, "service workflow to write its marker", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	wantStatus(t, m, name, "autostart: enabled")
	if err := m.Stop(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, m, name, "autostart: disabled")
	if err := m.Uninstall(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	if status, err := m.Status(t.Context(), name); err != nil || status.Installed {
		t.Fatalf("status after uninstall = %+v, %v", status, err)
	}
}

func wantStatus(t *testing.T, m *Manager, name, contains string) {
	t.Helper()
	status, err := m.Status(t.Context(), name)
	if err != nil || !status.Installed || !strings.Contains(status.Native, contains) {
		t.Fatalf("status = %+v, %v; want %q", status, err, contains)
	}
}
