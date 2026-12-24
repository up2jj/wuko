package lua

import (
	"path/filepath"

	glua "github.com/yuin/gopher-lua"
)

func helperPathText(name string, run func(string) string) glua.LGFunction {
	return func(state *glua.LState) int {
		checkPathArgs(state, name, 1)
		state.Push(glua.LString(run(state.CheckString(1))))
		return 1
	}
}

func helperPathJoin(state *glua.LState) int {
	parts := make([]string, state.GetTop())
	for i := range parts {
		state.CheckType(i+1, glua.LTString)
		parts[i] = state.CheckString(i + 1)
	}
	state.Push(glua.LString(filepath.Join(parts...)))
	return 1
}

func helperPathRel(state *glua.LState) int {
	checkPathArgs(state, "path_rel", 2)
	result, err := filepath.Rel(state.CheckString(1), state.CheckString(2))
	return pushHelperResult(state, "path_rel", result, err)
}

func helperPathIsAbs(state *glua.LState) int {
	checkPathArgs(state, "path_is_abs", 1)
	state.Push(glua.LBool(filepath.IsAbs(state.CheckString(1))))
	return 1
}

func helperPathMatch(state *glua.LState) int {
	checkPathArgs(state, "path_match", 2)
	result, err := filepath.Match(state.CheckString(1), state.CheckString(2))
	return pushHelperResult(state, "path_match", result, err)
}

// CheckString alone would silently coerce Lua numbers to paths.
func checkPathArgs(state *glua.LState, name string, count int) {
	if state.GetTop() != count {
		state.RaiseError("helpers.%s: expected %d string argument(s)", name, count)
	}
	for i := 1; i <= count; i++ {
		state.CheckType(i, glua.LTString)
	}
}
