package service

import "testing"

func TestCommandEnvInheritsSessionBus(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/home/tester/config")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")
	env := commandEnv()
	for key, want := range map[string]string{
		"XDG_CONFIG_HOME":          "/home/tester/config",
		"XDG_RUNTIME_DIR":          "/run/user/1000",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus",
		"LC_ALL":                   "C",
	} {
		if env[key] != want {
			t.Errorf("env[%s] = %q, want %q", key, env[key], want)
		}
	}
}
