package observe_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/observe"
	"github.com/up2jj/wuko/plugin/plugintest"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

func TestPluginEventsFromTwoPluginsDrainBeforeFinally(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstStarted := make(chan struct{})
	draining := make(chan struct{})
	primaryHandled := make(chan struct{})
	firstFailure := errors.New("first reaction failed")
	const largeID int64 = 9007199254740993

	watcher := eventFixture(t, "watchfixture", func(ctx context.Context, request sdk.RunRequest[struct{}]) (sdk.Result, error) {
		if err := request.Emit(ctx, "status.changed", map[string]any{"index": 1, "id": largeID}); err != nil {
			return sdk.Result{}, err
		}
		select {
		case <-firstStarted:
		case <-ctx.Done():
			return sdk.Result{}, ctx.Err()
		}
		// The name matches a different sender. It must not reach either observer.
		if err := request.Emit(ctx, "artifact.ready", nil); err != nil {
			return sdk.Result{}, err
		}
		return sdk.Result{}, request.Emit(ctx, "status.changed", map[string]any{"index": 2})
	})
	uploader := eventFixture(t, "uploadfixture", func(ctx context.Context, request sdk.RunRequest[struct{}]) (sdk.Result, error) {
		if err := request.Emit(ctx, "artifact.ready", map[string]any{"index": 3}); err != nil {
			return sdk.Result{}, err
		}
		err := request.Emit(ctx, "artifact.ready", map[string]any{"index": 4})
		var remote *sdk.Error
		if !errors.As(err, &remote) || remote.Code != "event_queue_full" {
			return sdk.Result{}, fmt.Errorf("emitting to a full queue: got %v, want event_queue_full", err)
		}
		return sdk.Result{}, nil
	})
	watchHost := plugintest.Connect(t, watcher)
	uploadHost := plugintest.Connect(t, uploader)

	var primary, secondary []string
	var finallyStatus string
	registry := steptest.Registry(t, map[string]step.Builder{
		"handle_primary": func(raw map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(ctx context.Context, request step.Request) (step.Result, error) {
				binding := request.Bindings["observe"].(map[string]any)
				event := binding["plugin_event"].(map[string]any)
				payload := event["payload"].(map[string]any)
				primary = append(primary, raw["label"].(string))
				if binding["initial"] != false || binding["iteration"] != len(primary) {
					return step.Result{}, fmt.Errorf("unexpected observe iteration: %#v", binding)
				}
				if len(primary) != 1 {
					return step.Result{}, nil
				}
				close(firstStarted)
				select {
				case <-draining:
				case <-ctx.Done():
					return step.Result{}, ctx.Err()
				}
				if payload["id"] != largeID {
					return step.Result{}, fmt.Errorf("integer payload = %v, want %d", payload["id"], largeID)
				}
				return step.Result{}, firstFailure
			}), nil
		},
		"handle_secondary": func(raw map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(ctx context.Context, _ step.Request) (step.Result, error) {
				select {
				case <-primaryHandled:
				case <-ctx.Done():
					return step.Result{}, ctx.Err()
				}
				if err := ctx.Err(); err != nil {
					return step.Result{}, err
				}
				secondary = append(secondary, raw["label"].(string))
				return step.Result{}, nil
			}), nil
		},
		"capture_finally": func(raw map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(context.Context, step.Request) (step.Result, error) {
				finallyStatus = raw["status"].(string)
				if len(primary) != 3 || len(secondary) != 1 {
					return step.Result{}, fmt.Errorf("finally ran before observers drained: %v, %v", primary, secondary)
				}
				return step.Result{}, nil
			}), nil
		},
	})
	registry.SetResolver(func(ctx context.Context, kind string, raw map[string]any) (step.Runner, error) {
		if strings.HasPrefix(kind, "watchfixture.") {
			return watchHost.ResolveStep(ctx, kind, raw)
		}
		return uploadHost.ResolveStep(ctx, kind, raw)
	})
	root := t.TempDir()
	path := filepath.Join(root, "events.yaml")
	testfs.Write(t, path, `version: 1
name: events
steps:
  - id: primary
    observe:
      source:
        type: plugin_event
        with:
          queue_size: 2
          match:
            - {from: watch, name: status.changed}
            - {from: upload, name: artifact.ready}
      steps:
        - id: handle
          type: handle_primary
          with:
            label: '{{ .observe.plugin_event.from }}:{{ .observe.plugin_event.plugin }}:{{ .observe.plugin_event.name }}:{{ .observe.plugin_event.payload.index }}'
  - id: secondary
    observe:
      source:
        type: plugin_event
        with:
          match: [{from: upload, name: artifact.ready}]
      steps:
        - id: handle
          type: handle_secondary
          with:
            label: '{{ .observe.plugin_event.payload.index }}'
  - id: watch
    type: watchfixture.emit
  - id: upload
    type: uploadfixture.emit
finally:
  - id: cleanup
    type: capture_finally
    with:
      status: '{{ .finally.status }}'
`)
	definition, err := workflow.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.New(registry, engine.WithBackgroundControl(observe.NewControl(nil))).Run(ctx, definition, engine.Options{
		RunDir: root,
		Progress: func(event engine.ProgressEvent) {
			switch {
			case event.Kind == engine.BackgroundJoining:
				close(draining)
			case event.Kind == engine.IterationFinished && event.StepID == "primary" && event.Iteration == 2:
				close(primaryHandled)
			}
		},
	})
	if !errors.Is(err, firstFailure) {
		t.Fatalf("workflow error = %v, want failed reaction", err)
	}
	want := []string{"watch:watchfixture:status.changed:1", "watch:watchfixture:status.changed:2", "upload:uploadfixture:artifact.ready:3"}
	if diff := cmp.Diff(want, primary); diff != "" {
		t.Errorf("primary reactions (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"3"}, secondary); diff != "" {
		t.Errorf("secondary reactions (-want +got):\n%s", diff)
	}
	if finallyStatus != "failed" {
		t.Errorf("finally status = %q, want failed", finallyStatus)
	}
}

func eventFixture(t *testing.T, name string, run func(context.Context, sdk.RunRequest[struct{}]) (sdk.Result, error)) *sdk.Plugin {
	t.Helper()
	served, err := sdk.New(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk.RegisterStep(served, "emit", sdk.StepHandler[struct{}]{Run: run}, sdk.WithHostCallbacks(sdk.HostEventEmit)); err != nil {
		t.Fatal(err)
	}
	return served
}

func TestPluginEventsExplicitReturnCancelsPendingReactions(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	var reactions int
	registry := steptest.Registry(t, map[string]step.Builder{
		"emit": func(map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(ctx context.Context, request step.Request) (step.Result, error) {
				event := step.PluginEvent{From: request.StepID, Name: "ready", Payload: []byte("null")}
				if err := request.PublishPluginEvent(ctx, event); err != nil {
					return step.Result{}, err
				}
				select {
				case <-started:
				case <-ctx.Done():
					return step.Result{}, ctx.Err()
				}
				return step.Result{}, request.PublishPluginEvent(ctx, event)
			}), nil
		},
		"hold": func(map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(ctx context.Context, _ step.Request) (step.Result, error) {
				reactions++
				if reactions == 1 {
					close(started)
				}
				<-ctx.Done()
				return step.Result{}, ctx.Err()
			}), nil
		},
	})
	definition := steptest.Definition(t, "events-return",
		workflow.Step{ID: "listener", Observe: &workflow.ObserveGroup{
			Source: workflow.ObserveSource{Type: "plugin_event", With: map[string]any{
				"match": []any{map[string]any{"from": "sender", "name": "ready"}},
			}},
			Steps: []workflow.Step{{ID: "hold", Type: "hold"}},
		}},
		workflow.Step{ID: "sender", Type: "emit"},
		workflow.Step{Return: &workflow.ReturnControl{Outputs: map[string]string{}}},
	)
	if _, err := engine.New(registry, engine.WithBackgroundControl(observe.NewControl(nil))).Run(ctx, definition, engine.Options{}); err != nil {
		t.Fatal(err)
	}
	if reactions != 1 {
		t.Errorf("observed %d reactions, want only the one started before return", reactions)
	}
}
