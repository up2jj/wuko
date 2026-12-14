package plugin

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/up2jj/wuko/step"
)

const hostEventEmit = "host.event.emit"

func (s *pluginStep) emitEvent(ctx context.Context, request step.Request, raw json.RawMessage) (any, error) {
	if request.PublishPluginEvent == nil {
		return nil, &hostCallError{code: "event_unavailable", err: errors.New("plugin events require an active workflow step.run")}
	}
	var params struct {
		ParentID string          `json:"parent_id"`
		Name     string          `json:"name"`
		Payload  json.RawMessage `json:"payload"`
	}
	if decodeFrame(raw, &params) != nil || !step.ValidPluginEventName(params.Name) || len(params.Payload) == 0 {
		return nil, &hostCallError{code: "invalid_event", err: errors.New("plugin event requires a valid name and a JSON payload")}
	}
	err := request.PublishPluginEvent(ctx, step.PluginEvent{From: request.StepID, Plugin: s.plugin.namespace, Name: params.Name, Payload: params.Payload})
	switch {
	case errors.Is(err, step.ErrEventQueueFull):
		return nil, &hostCallError{code: "event_queue_full", err: err}
	case errors.Is(err, step.ErrEventTooLarge):
		return nil, &hostCallError{code: "event_too_large", err: err}
	case errors.Is(err, step.ErrEventStreamClosed):
		return nil, &hostCallError{code: "event_stream_closed", err: err}
	default:
		return struct{}{}, err
	}
}
