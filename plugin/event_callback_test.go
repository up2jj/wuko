package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/up2jj/wuko/step"
)

func TestPluginEventHostCallback(t *testing.T) {
	t.Parallel()
	runner := &pluginStep{plugin: &runningPlugin{namespace: "demo"}, declaration: stepDeclaration{HostCallbacks: []string{hostEventEmit}}}
	request := step.Request{StepID: "watch"}
	valid := json.RawMessage(`{"parent_id":"run-1","name":"status.changed","payload":null}`)
	checkCode := func(err error, want string) {
		t.Helper()
		var coded *hostCallError
		if !errors.As(err, &coded) || coded.code != want {
			t.Fatalf("callback error = %v, want %s", err, want)
		}
	}
	_, err := runner.hostCallbacks(request)(t.Context(), hostEventEmit, valid)
	checkCode(err, "event_unavailable")
	request.PublishPluginEvent = func(_ context.Context, event step.PluginEvent) error {
		if event.From != "watch" || event.Plugin != "demo" || event.Name != "status.changed" || string(event.Payload) != "null" {
			t.Errorf("unexpected admitted event: %+v", event)
		}
		return step.ErrEventStreamClosed
	}
	callback := runner.hostCallbacks(request)
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"parent_id":"run-1","name":"status changed","payload":null}`),
		json.RawMessage(`{"parent_id":"run-1","name":"status.changed"}`),
		json.RawMessage(`{"parent_id":"run-1","name":"status.changed","payload":null,"from":"spoofed"}`),
	} {
		_, err := callback(t.Context(), hostEventEmit, raw)
		checkCode(err, "invalid_event")
	}
	_, err = callback(t.Context(), hostEventEmit, valid)
	checkCode(err, "event_stream_closed")
	undeclared := &pluginStep{name: "demo.watch"}
	if _, err := undeclared.hostCallbacks(request)(t.Context(), hostEventEmit, valid); err == nil {
		t.Fatal("an undeclared callback succeeded")
	}
}
