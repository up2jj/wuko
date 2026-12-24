package lua

import (
	"bytes"
	"strings"
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/step"
)

func TestLuaLogLevelsAndIdentity(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	overrides, err := logging.Overrides([]string{"default.level=debug"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := logging.New(t.Context(), logging.Config{}, logging.Options{Overrides: overrides, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}
	req := step.Request{Logger: logging.Logger{Scope: scope, Identity: sdk.LogRecord{StepID: "lua_step"}, Redact: func(s string) string { return strings.ReplaceAll(s, "private-data", "MASK") }}}
	r := steptest.Build(t, New, map[string]any{"source": `
 for _,level in ipairs({"debug","info","notice","warn","error","crit","alert","emerg"}) do
   wuko.log[level]("private-data", {attrs={attempt=3, region="private-data"}})
 end
 wuko.output("ok",true)
 `})
	result, err := r.Run(t.Context(), req)
	if err != nil || result.Outputs["ok"] != true {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	text := buf.String()
	if strings.Contains(text, "private-data") || strings.Count(text, "wuko.step_id=lua_step") != 8 || strings.Count(text, "attrs.attempt=3") != 8 || strings.Count(text, "MASK") != 16 {
		t.Fatal(text)
	}
	for _, level := range []string{"DEBUG", "INFO", "NOTICE", "WARN", "ERROR", "CRIT", "ALERT", "EMERG"} {
		if !strings.Contains(text, "level="+level+" ") {
			t.Errorf("missing %s", level)
		}
	}
	for _, opts := range []string{`{handlers={"unknown"}}`, `{handlers={}}`, `{attrs="invalid"}`, `{source="reporter"}`} {
		r := steptest.Build(t, New, map[string]any{"source": `wuko.log.info("message",` + opts + `)`})
		if _, err := r.Run(t.Context(), req); err == nil {
			t.Errorf("accepted %s", opts)
		}
	}
}
