package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

const defaultPluginEventQueueSize = 128

type pluginEventConfig struct {
	Match     []engine.PluginEventMatch `yaml:"match"`
	QueueSize int                       `yaml:"queue_size"`
}

func decodePluginEventConfig(raw map[string]any, resolved bool) (pluginEventConfig, error) {
	config := pluginEventConfig{QueueSize: defaultPluginEventQueueSize}
	if size, present := raw["queue_size"]; present && step.ConfigKnown(raw, "queue_size") {
		if err := step.CheckBindingType(config, []string{"queue_size"}, size); err != nil {
			return config, fmt.Errorf("plugin_event queue_size must be a positive integer")
		}
	}
	if step.ConfigKnown(raw, "match") {
		if err := step.CheckBindingType(config, []string{"match"}, raw["match"]); err != nil {
			return config, fmt.Errorf("plugin_event %w", err)
		}
	}
	if err := decodeConfig(raw, &config); err != nil {
		return config, err
	}
	if config.QueueSize < 1 {
		return config, fmt.Errorf("plugin_event queue_size must be a positive integer")
	}
	if len(config.Match) == 0 {
		return config, fmt.Errorf("plugin_event match must contain at least one pair")
	}
	for i, match := range config.Match {
		if strings.TrimSpace(match.From) == "" {
			return config, fmt.Errorf("plugin_event match entry %d requires from", i+1)
		}
		if (resolved || !templated(match.Name)) && !step.ValidPluginEventName(match.Name) {
			return config, fmt.Errorf("plugin_event match entry %d requires a valid name", i+1)
		}
	}
	return config, nil
}

func launchPluginEvents(request engine.BackgroundControlRequest, raw map[string]any) (engine.BackgroundControlProgram, error) {
	config, err := decodePluginEventConfig(raw, true)
	if err != nil {
		return engine.BackgroundControlProgram{}, err
	}
	if request.SubscribePluginEvents == nil {
		return engine.BackgroundControlProgram{}, fmt.Errorf("plugin_event source requires a running workflow")
	}
	queue, err := request.SubscribePluginEvents(config.Match, config.QueueSize)
	if err != nil {
		return engine.BackgroundControlProgram{}, fmt.Errorf("subscribing to plugin events: %w", err)
	}
	group := request.Step.Observe
	return engine.BackgroundControlProgram{
		Result: step.Result{Outputs: map[string]any{
			"status": "observing", "source": map[string]any{"type": workflow.ObservePluginEvent, "queue_size": config.QueueSize},
			"debounce": group.EffectiveDebounce().String(), "on_change": group.EffectiveOnChange(), "on_error": group.EffectiveOnError(),
		}},
		Run: func(ctx context.Context, runtime engine.BackgroundControlRuntime) (engine.BackgroundControlSummary, error) {
			return runPluginEvents(ctx, runtime, queue)
		},
		Close: queue.Close, ObservesEvents: true,
	}, nil
}

func runPluginEvents(ctx context.Context, runtime engine.BackgroundControlRuntime, queue *engine.PluginEventSubscription) (engine.BackgroundControlSummary, error) {
	var summary engine.BackgroundControlSummary
	var firstFailure error
	var failures int
	// Every exit reports the failed reactions, including cancellation and an explicit return.
	finish := func(err error) (engine.BackgroundControlSummary, error) {
		if firstFailure != nil {
			err = errors.Join(fmt.Errorf("%d plugin event reactions failed: %w", failures, firstFailure), err)
		}
		return summary, err
	}
	for {
		event, err := queue.Next(ctx)
		if errors.Is(err, io.EOF) {
			return finish(nil)
		}
		if err != nil {
			return finish(err)
		}
		var payload any
		decoder := json.NewDecoder(bytes.NewReader(event.Payload))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			return finish(fmt.Errorf("decoding plugin event payload: %w", err))
		}
		summary.Iterations++
		started := time.Now()
		iteration := summary.Iterations
		runtime.Report(engine.BackgroundControlEvent{Kind: engine.BackgroundTriggerHandled, Action: workflow.ObserveFIFO})
		runtime.Report(engine.BackgroundControlEvent{Kind: engine.BackgroundIterationStarted, Iteration: iteration, StartedAt: started})
		err = runtime.RunIteration(ctx, map[string]any{
			"initial": false, "iteration": iteration, "source": workflow.ObservePluginEvent,
			workflow.ObservePluginEvent: map[string]any{
				"from": event.From, "plugin": event.Plugin, "name": event.Name, "payload": workflow.RuntimeValue(payload),
			},
		})
		runtime.Report(engine.BackgroundControlEvent{Kind: engine.BackgroundIterationFinished, Iteration: iteration, StartedAt: started, Duration: time.Since(started), Error: err})
		if err != nil {
			failures++
			if firstFailure == nil {
				firstFailure = fmt.Errorf("handling %s from %s: %w", event.Name, event.From, err)
			}
		}
	}
}
