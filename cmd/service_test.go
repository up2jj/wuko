package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/up2jj/wuko/internal/testfs"
)

func TestServiceCommandWiring(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		args []string
		want string
		help bool
	}{
		{"help", []string{"service", "install", "--help"}, "--run-as", true},
		{"install requires a file", []string{"service", "install", "backup"}, "required flag(s) \"file\"", false},
		{"invalid scope", []string{"service", "status", "backup", "--scope", "other"}, "invalid service scope", false},
		{"stop requires a name", []string{"service", "stop"}, "accepts 1 arg(s)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			root := newRootCmd(configTestDependencies(t.TempDir(), &output))
			root.SetArgs(test.args)
			err := root.ExecuteContext(t.Context())
			if test.help {
				if err != nil || !strings.Contains(output.String(), test.want) {
					t.Fatalf("help = %q, %v", &output, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestServiceScopeCannotBeSetByProjectConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testfs.WriteTree(t, dir, map[string]string{
		"wuko.yml": "commands: {service: {commands: {install: {flags: {scope: system}}}}}",
	})
	var output bytes.Buffer
	root := newRootCmd(configTestDependencies(dir, &output))
	root.SetArgs([]string{"service", "install", "backup", "--file", "workflow.yml"})
	if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "scope: must be passed on the command line") {
		t.Fatalf("error = %v", err)
	}
}

func TestServiceBackendFlag(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"install", "start", "stop", "status", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			var out bytes.Buffer
			root := newRootCmd(configTestDependencies(dir, &out))
			args := []string{"service", action, "backup"}
			if action == "install" {
				args = append(args, "--file", "workflow.yaml")
			}
			root.SetArgs(append(args, "--backend", "invalid"))
			if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid service backend") {
				t.Fatalf("backend error = %v", err)
			}
			testfs.Write(t, dir+"/wuko.yml", "commands: {service: {commands: {"+action+": {flags: {backend: openrc}}}}}")
			root = newRootCmd(configTestDependencies(dir, &out))
			root.SetArgs(args)
			if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "backend: must be passed on the command line") {
				t.Fatalf("config error = %v", err)
			}
		})
	}
}
