package observe_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/observe"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

var errReaction = errors.New("reaction failed")

func emitEvent(ctx context.Context, request step.Request) error {
	return request.PublishPluginEvent(ctx, step.PluginEvent{From: request.StepID, Name: "ready", Payload: []byte("null")})
}

func eventObserver(id, from string, body ...workflow.Step) workflow.Step {
	return workflow.Step{ID: id, Observe: &workflow.ObserveGroup{
		Source: workflow.ObserveSource{Type: workflow.ObservePluginEvent, With: map[string]any{
			"match": []any{map[string]any{"from": from, "name": "ready"}},
		}},
		Steps: body,
	}}
}

// TestPluginEventLifecycle covers when the stream accepts events and which reactions run.
func TestPluginEventLifecycle(t *testing.T) {
	t.Parallel()
	emit := func(id string) workflow.Step { return workflow.Step{ID: id, Type: "emit"} }
	record := workflow.Step{ID: "record", Type: "record"}
	for _, tc := range []struct {
		name    string
		steps   []workflow.Step
		finally []workflow.Step
		handled []string
		want    error
	}{
		{
			name:    "emit in finally without an observer",
			steps:   []workflow.Step{record},
			finally: []workflow.Step{emit("notify")},
			handled: []string{"record"},
		},
		{
			name:    "emit in finally after its observer drained",
			steps:   []workflow.Step{eventObserver("listener", "notify", record)},
			finally: []workflow.Step{emit("notify")},
		},
		{
			name:    "keep-alive service emits after the foreground",
			steps:   []workflow.Step{eventObserver("listener", "watch", record), {ID: "watch", Type: "keep_alive"}},
			handled: []string{"record"},
		},
		{
			name: "chained reaction emits while draining",
			steps: []workflow.Step{
				eventObserver("second", "relay", record),
				eventObserver("first", "watch", workflow.Step{ID: "wait", Type: "wait_joining"}, emit("relay")),
				emit("watch"),
			},
			handled: []string{"record"},
		},
		{
			name:    "service emits while being stopped",
			steps:   []workflow.Step{eventObserver("listener", "watch", record), {ID: "watch", Type: "emit_on_stop"}},
			handled: []string{"record"},
		},
		{
			name: "exit on end drains accepted events",
			steps: []workflow.Step{
				eventObserver("listener", "watch", workflow.Step{ID: "wait", Type: "wait_joining"}, record),
				{ID: "watch", Type: "exit_on_end"},
				{ID: "block", Type: "block"},
			},
			handled: []string{"record"},
		},
		{
			name: "return reports an earlier failed reaction",
			steps: []workflow.Step{
				eventObserver("listener", "watch", workflow.Step{ID: "fail", Type: "fail"}),
				emit("watch"),
				{ID: "failed", Type: "wait_failed"},
				{Return: &workflow.ReturnControl{Outputs: map[string]string{}}},
			},
			want: errReaction,
		},
		{
			name: "action step sharing the sender ID does not match",
			steps: []workflow.Step{
				eventObserver("listener", "watch", record),
				{ID: "action", Uses: workflow.ActionSource{Path: "inner.yaml"}, Action: &workflow.Action{Name: "inner", Steps: []workflow.Step{emit("watch")}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			joining := make(chan struct{})
			failed := make(chan struct{})
			var handled []string
			wait := func(ctx context.Context, signal <-chan struct{}) error {
				select {
				case <-signal:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			run := func(call func(context.Context, step.Request) error) step.Builder {
				return func(map[string]any) (step.Runner, error) {
					return steptest.RunnerFunc(func(ctx context.Context, request step.Request) (step.Result, error) {
						return step.Result{}, call(ctx, request)
					}), nil
				}
			}
			service := func(options step.ServiceOptions, call func(context.Context, step.Request) error) step.Builder {
				return run(func(_ context.Context, request step.Request) error {
					return request.Services.StartService(request.StepID, "service", options, func(ctx context.Context) error {
						return call(ctx, request)
					})
				})
			}
			// A plugin reports a refused emit as an ordinary error, never as a cancellation.
			emitAsPlugin := func(ctx context.Context, request step.Request) error {
				if err := emitEvent(ctx, request); err != nil {
					return fmt.Errorf("plugin error: %s", err.Error())
				}
				return nil
			}
			registry := steptest.Registry(t, map[string]step.Builder{
				"emit": run(emitAsPlugin),
				"record": run(func(_ context.Context, request step.Request) error {
					handled = append(handled, request.StepID)
					return nil
				}),
				"fail":         run(func(context.Context, step.Request) error { return errReaction }),
				"block":        run(func(ctx context.Context, _ step.Request) error { <-ctx.Done(); return ctx.Err() }),
				"wait_joining": run(func(ctx context.Context, _ step.Request) error { return wait(ctx, joining) }),
				"wait_failed":  run(func(ctx context.Context, _ step.Request) error { return wait(ctx, failed) }),
				"keep_alive": service(step.ServiceOptions{KeepAlive: true, FailFast: true}, func(ctx context.Context, request step.Request) error {
					if err := wait(ctx, joining); err != nil {
						return err
					}
					return emitAsPlugin(ctx, request)
				}),
				"emit_on_stop": service(step.ServiceOptions{FailFast: true}, func(ctx context.Context, request step.Request) error {
					<-ctx.Done()
					return emitAsPlugin(ctx, request)
				}),
				"exit_on_end": service(step.ServiceOptions{ExitOnEnd: true}, emitAsPlugin),
			})
			definition := steptest.Definition(t, "events-lifecycle", tc.steps...)
			definition.Finally = tc.finally
			_, err := engine.New(registry, engine.WithBackgroundControl(observe.NewControl(nil))).Run(ctx, definition, engine.Options{
				RunDir: t.TempDir(),
				Progress: func(event engine.ProgressEvent) {
					switch {
					case event.Kind == engine.BackgroundJoining:
						close(joining)
					case event.Kind == engine.IterationFinished && event.Error != nil && strings.Contains(event.Error.Error(), errReaction.Error()):
						close(failed)
					}
				},
			})
			if !errors.Is(err, tc.want) {
				t.Errorf("workflow error = %v, want %v", err, tc.want)
			}
			if diff := cmp.Diff(tc.handled, handled); diff != "" {
				t.Errorf("handled (-want +got):\n%s", diff)
			}
		})
	}
}
