package testhome

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupIsolatesHomeAndGitButKeepsGoCaches(t *testing.T) {
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	wantGoCache := os.Getenv("GOCACHE")
	if wantGoCache == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		wantGoCache = filepath.Join(cache, "go-build")
	}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GIT_CONFIG_NOSYSTEM", "GOPATH", "GOMODCACHE", "GOCACHE", "GOENV"} {
		t.Setenv(key, os.Getenv(key))
	}
	// Git sets these for a hook that runs in a linked worktree.
	outer := t.TempDir()
	inherited := map[string]string{
		"GIT_DIR": outer, "GIT_WORK_TREE": outer, "GIT_INDEX_FILE": filepath.Join(outer, "index"),
		"GIT_CONFIG_GLOBAL": filepath.Join(outer, "config"),
	}
	for key, value := range inherited {
		t.Setenv(key, value)
	}

	root, err := Setup()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if home == realHome || !strings.HasPrefix(home, root) {
		t.Fatalf("HOME = %q, want a directory under %q", home, root)
	}
	if got := os.Getenv("GOCACHE"); got != wantGoCache {
		t.Fatalf("GOCACHE = %q, want the developer's %q", got, wantGoCache)
	}
	for key := range inherited {
		if value, set := os.LookupEnv(key); set {
			t.Errorf("%s = %q, want it cleared", key, value)
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	output, err := exec.Command("git", "config", "--global", "user.email").Output()
	if err != nil || strings.TrimSpace(string(output)) != "wuko@example.test" {
		t.Fatalf("global git user.email = %q, %v", output, err)
	}
}
