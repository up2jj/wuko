package observe_test

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/observe"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

func TestObserveSignalWaitsForDeliveryAndStopsOnCancellation(t *testing.T) {
	ready := make(chan any, 1)
	bodies := make(chan any, 3)
	registry := steptest.Registry(t, map[string]step.Builder{
		"ready": func(map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(_ context.Context, request step.Request) (step.Result, error) {
				ready <- request.Steps["reload"].(map[string]any)["source"]
				return step.Result{}, nil
			}), nil
		},
		"body": func(map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(_ context.Context, request step.Request) (step.Result, error) {
				bodies <- request.Bindings["observe"]
				return step.Result{}, nil
			}), nil
		},
	})
	control := workflow.Step{ID: "reload", Observe: &workflow.ObserveGroup{
		Source: workflow.ObserveSource{Type: "signal", With: map[string]any{
			"signals": []any{"{{ .vars.reload }}", "SIGUSR2"},
		}},
		Debounce: workflow.Duration(time.Millisecond),
		Steps:    []workflow.Step{{ID: "body", Type: "body", With: map[string]any{}}},
	}}
	definition := steptest.Definition(t, "signal-observe", control, workflow.Step{ID: "ready", Type: "ready", With: map[string]any{}})
	definition.Vars = map[string]any{"reload": "usr1"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	runDir := t.TempDir()
	go func() {
		_, err := engine.New(registry, engine.WithBackgroundControl(observe.NewControl(nil))).Run(ctx, definition, engine.Options{RunDir: runDir})
		done <- err
	}()

	want := map[string]any{"type": "signal", "pid": os.Getpid(), "signals": []any{"SIGUSR1", "SIGUSR2"}}
	select {
	case got := <-ready:
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("metadata mismatch (-want +got):\n%s", diff)
		}
	case err := <-done:
		t.Fatalf("workflow ended before readiness: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("observer did not become ready")
	}
	for i, sig := range []syscall.Signal{syscall.SIGUSR1, syscall.SIGUSR2} {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		name := []string{"SIGUSR1", "SIGUSR2"}[i]
		want := map[string]any{
			"source": "signal", "initial": false, "iteration": i + 1,
			"signal": map[string]any{"name": name, "number": int(sig), "names": []any{name}},
		}
		if diff := cmp.Diff(want, receiveObserveTest(t, bodies)); diff != "" {
			t.Fatalf("binding mismatch (-want +got):\n%s", diff)
		}
	}
	cancel()
	if err := receiveObserveTest(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("workflow cancellation = %v", err)
	}
}
