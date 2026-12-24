package lua

import (
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/step"
)

func TestLuaPathHelpers(t *testing.T) {
	t.Parallel()
	runner := steptest.Build(t, New, map[string]any{"source": `
local h = wuko.helpers
local path = h.path_join("dist", "", "linux", "app.tar.gz")
assert(path == "dist/linux/app.tar.gz")
assert(h.path_join() == "")
assert(h.path_base(path) == "app.tar.gz")
assert(h.path_dir(path) == "dist/linux")
assert(h.path_ext(path) == ".gz")
assert(h.path_stem(path) == "app.tar")
assert(h.path_stem("dir/.env") == ".env")
assert(h.path_clean("a/../b") == "b")
assert(h.path_rel("dist", path) == "linux/app.tar.gz")
assert(h.path_is_abs(path) == false)
assert(h.path_is_abs("/tmp") == true)
assert(h.path_match("dist/*/*.gz", path) == true)
assert(h.path_match("*.gz", path) == false)
`})
	if _, err := runner.Run(t.Context(), step.Request{StepID: "paths"}); err != nil {
		t.Fatal(err)
	}
}

func TestLuaPathHelpersRejectInvalidArguments(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`path_match("[", "file")`, `path_rel("src", "/tmp")`, `path_rel("src")`,
		`path_join("src", 42)`, `path_base(42)`, `path_is_abs("a", "b")`,
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			runner := steptest.Build(t, New, map[string]any{"source": "wuko.helpers." + source})
			if _, err := runner.Run(t.Context(), step.Request{StepID: "paths"}); err == nil {
				t.Fatalf("Lua accepted %s", source)
			}
		})
	}
}
