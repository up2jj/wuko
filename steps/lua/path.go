package lua

import (
	"path/filepath"

	glua "github.com/yuin/gopher-lua"
)

func helperPathJoin(state *glua.LState) int {
	parts := make([]string, state.GetTop())
	for i := range parts {
		parts[i] = helperString(state, i+1)
	}
	state.Push(glua.LString(filepath.Join(parts...)))
	return 1
}
