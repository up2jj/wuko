package shell

import (
	"bytes"
	"strings"
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/step"
)

func TestNodeSDKLog(t *testing.T) {
	t.Parallel()
	node := sdkNode(t)
	var out, stderr bytes.Buffer
	scope, err := logging.New(t.Context(), logging.Config{Handlers: map[string]map[string]any{"audit": {"type": "stdout", "level": "warn"}}}, logging.Options{Stdout: &out})
	if err != nil {
		t.Fatal(err)
	}
	r := steptest.Build(t, New, map[string]any{"sdk": "node", "command": node, "args": []any{"--input-type=module", "-e", `
 await wuko.log.info('filtered')
 await wuko.log.warn('secret',{handlers:['audit'],attrs:{region:'secret'}})
 `}})
	_, err = r.Run(t.Context(), step.Request{RunDir: t.TempDir(), Stderr: &stderr, Logger: logging.Logger{Scope: scope, Identity: sdk.LogRecord{StepID: "node"}, Redact: func(s string) string { return strings.ReplaceAll(s, "secret", "MASK") }}})
	if err != nil || strings.Count(out.String(), "MASK") != 2 || strings.Contains(out.String(), "filtered") || !strings.Contains(out.String(), "wuko.step_id=node") {
		t.Fatalf("out=%s stderr=%s err=%v", out.String(), stderr.String(), err)
	}
}
