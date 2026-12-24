package lua

import (
	"github.com/up2jj/wuko/expression"
	glua "github.com/yuin/gopher-lua"
)

func helperStringFunction[T any](name string, run func(string) T) glua.LGFunction {
	return helperTextResult(name, func(value string) (T, error) {
		return run(value), nil
	})
}

func helperTextResult[T any](name string, run func(string) (T, error)) glua.LGFunction {
	return func(state *glua.LState) int {
		checkHelperArity(state, name, 1)
		result, err := run(helperString(state, 1))
		return pushHelperResult(state, name, result, err)
	}
}

func helperStringPair[T any](name string, run func(string, string) (T, error)) glua.LGFunction {
	return func(state *glua.LState) int {
		checkHelperArity(state, name, 2)
		result, err := run(helperString(state, 1), helperString(state, 2))
		return pushHelperResult(state, name, result, err)
	}
}

func checkHelperArity(state *glua.LState, name string, count int) {
	if state.GetTop() != count {
		state.RaiseError("helpers.%s: expected %d arguments, got %d", name, count, state.GetTop())
	}
}

// CheckString alone would silently coerce Lua numbers to strings.
func helperString(state *glua.LState, index int) string {
	state.CheckType(index, glua.LTString)
	return state.CheckString(index)
}

func helperJoinHostPort(state *glua.LState) int {
	checkHelperArity(state, "join_host_port", 2)
	host := helperString(state, 1)
	var port any
	if state.Get(2).Type() == glua.LTString {
		port = state.CheckString(2)
	} else {
		port = float64(state.CheckNumber(2))
	}
	result, err := expression.JoinHostPort(host, port)
	return pushHelperResult(state, "join_host_port", result, err)
}

func helperFormatDuration(state *glua.LState) int {
	checkHelperArity(state, "format_duration", 2)
	state.CheckType(1, glua.LTNumber)
	result, err := expression.FormatDuration(float64(state.CheckNumber(1)), helperString(state, 2))
	return pushHelperResult(state, "format_duration", result, err)
}

func helperParseBytes(state *glua.LState) int {
	checkHelperArity(state, "parse_bytes", 1)
	count, err := expression.ParseBytes(helperString(state, 1))
	// A count that rounds up to 2^63 overflows int64, so check it before converting back.
	if number := float64(count); err == nil && (number >= 1<<63 || int64(number) != count) {
		state.RaiseError("helpers.parse_bytes: byte count cannot be represented exactly in Lua")
		return 0
	}
	return pushHelperResult(state, "parse_bytes", count, err)
}

func helperFormatBytes(state *glua.LState) int {
	checkHelperArity(state, "format_bytes", 1)
	state.CheckType(1, glua.LTNumber)
	result, err := expression.FormatBytes(float64(state.CheckNumber(1)))
	return pushHelperResult(state, "format_bytes", result, err)
}
