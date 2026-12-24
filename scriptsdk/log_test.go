package scriptsdk

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/step"
)

func TestBashLogTransports(t *testing.T) {
	t.Parallel()
	for _, builtin := range []bool{false, true} {
		var out bytes.Buffer
		scope, err := logging.New(t.Context(), logging.Config{Handlers: map[string]map[string]any{"audit": {"type": "stdout", "format": "json"}}}, logging.Options{Stdout: &out})
		if err != nil {
			t.Fatal(err)
		}
		b := openBridge(t, step.Request{Logger: logging.Logger{Scope: scope, Identity: sdk.LogRecord{StepID: "shell"}, Redact: func(s string) string { return strings.ReplaceAll(s, "secret", "MASK") }}})
		if builtin {
			bash, err := exec.LookPath("bash")
			if err != nil {
				t.Skip(err)
			}
			env := map[string]string{}
			if err := b.InjectBash(env, "/unavailable"); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bash, "-c", `wuko_log warn secret --handler audit --attrs '{"k":"secret"}'`)
			cmd.Env = os.Environ()
			for k, v := range env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			if data, err := cmd.CombinedOutput(); err != nil || len(data) > 0 {
				t.Fatalf("%v %q", err, data)
			}
		} else {
			descriptor, err := b.writeDescriptor()
			if err != nil {
				t.Fatal(err)
			}
			var result bytes.Buffer
			if err := RunBashClient(t.Context(), descriptor, []string{"log", "warn", "secret", "--handler", "audit", "--attrs", `{"k":"secret"}`}, &result); err != nil || result.Len() != 0 {
				t.Fatalf("%v %q", err, result.String())
			}
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), "MASK") != 2 || !strings.Contains(out.String(), `"step_id":"shell"`) || strings.Contains(out.String(), "secret") {
			t.Fatal(out.String())
		}
	}
}
