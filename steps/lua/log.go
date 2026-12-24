package lua

import (
	"github.com/up2jj/wuko/logging"
	glua "github.com/yuin/gopher-lua"
)

func (r *runtime) logModule(state *glua.LState) *glua.LTable {
	module := state.NewTable()
	for _, level := range []string{"debug", "info", "notice", "warn", "error", "crit", "alert", "emerg"} {
		module.RawSetString(level, state.NewFunction(func(l *glua.LState) int {
			entry := logging.Entry{Level: level, Message: l.CheckString(1)}
			if l.GetTop() > 1 {
				opts := l.CheckTable(2)
				opts.ForEach(func(key, v glua.LValue) {
					value, err := fromLua(v, map[*glua.LTable]bool{})
					if err != nil {
						l.RaiseError("wuko.log: %v", err)
					}
					switch key.String() {
					case "attrs":
						var ok bool
						entry.Attrs, ok = value.(map[string]any)
						if !ok {
							l.RaiseError("wuko.log: attrs must be an object")
						}
					case "handlers":
						names, ok := value.([]any)
						if !ok || len(names) == 0 {
							l.RaiseError("wuko.log: handlers must be a non-empty list")
						}
						for _, item := range names {
							name, ok := item.(string)
							if !ok {
								l.RaiseError("wuko.log: handler names must be strings")
							}
							entry.Handlers = append(entry.Handlers, name)
						}
					default:
						l.RaiseError("wuko.log: unknown option %s", key.String())
					}
				})
			}
			if err := r.request.Logger.Write(l.Context(), entry); err != nil {
				l.RaiseError("wuko.log: %v", err)
			}
			return 0
		}))
	}
	return module
}
