package engine

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

// Direct callers have no command-level lock, so handlers must share the engine's.
func TestLogHandlersShareStreamLock(t *testing.T) {
	t.Parallel()
	registry := steptest.Registry(t, map[string]step.Builder{
		"noisy": func(map[string]any) (step.Runner, error) {
			return steptest.RunnerFunc(func(ctx context.Context, req step.Request) (step.Result, error) {
				var wg sync.WaitGroup
				wg.Go(func() {
					for range 100 {
						fmt.Fprintln(req.Stderr, "streamed")
					}
				})
				for range 100 {
					if err := req.Logger.Write(ctx, logging.Entry{Message: "logged"}); err != nil {
						t.Error(err)
					}
				}
				wg.Wait()
				return step.Result{}, nil
			}), nil
		},
	})
	var stderr bytes.Buffer
	definition := steptest.Definition(t, "demo", workflow.Step{ID: "noisy", Type: "noisy"})
	if _, err := New(registry).Run(t.Context(), definition, Options{Stderr: &stderr}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(stderr.String(), "streamed\n") != 100 || strings.Count(stderr.String(), "msg=logged") != 100 {
		t.Fatalf("corrupted output:\n%s", stderr.String())
	}
}
