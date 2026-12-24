package observe

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestSignalSourceValidatesConfiguration(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		config map[string]any
		want   string
	}{
		{"missing", nil, "at least one"},
		{"empty", map[string]any{"signals": []any{}}, "at least one"},
		{"wrong type", map[string]any{"signals": "SIGHUP"}, "decoding"},
		{"unknown field", map[string]any{"signals": []any{"HUP"}, "every": "1s"}, "every"},
		{"duplicate", map[string]any{"signals": []any{"usr1", "SIGUSR1"}}, "duplicate"},
		{"interrupt", map[string]any{"signals": []any{"INT"}}, "reserved"},
		{"terminate", map[string]any{"signals": []any{"SIGTERM"}}, "reserved"},
		{"uncatchable", map[string]any{"signals": []any{"SIGKILL"}}, "unsupported"},
		{"unknown", map[string]any{"signals": []any{"missing"}}, "unsupported"},
		{"blank", map[string]any{"signals": []any{""}}, "unsupported"},
		{"numeric", map[string]any{"signals": []any{10}}, "unsupported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := NewDefaultRegistry().Validate("signal", test.config)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestSignalSourceChecksRenderedNamesBeforeSubscribing(t *testing.T) {
	t.Parallel()
	builder := SignalBuilder{}
	config := map[string]any{"signals": []any{"HUP", "{{ .vars.reload }}"}}
	if err := builder.Validate(config); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"{{ .vars.reload }}", "sighup", "TERM", "BAD"} {
		raw := map[string]any{"signals": []any{"HUP", name}}
		if source, err := builder.Open(t.Context(), OpenRequest{Config: raw}); err == nil {
			source.Close()
			t.Fatalf("accepted rendered name %q", name)
		}
	}
}

func TestSignalBatchPreservesDistinctNotifications(t *testing.T) {
	t.Parallel()
	source := &signalSource{}
	first, next := source.NewBatch(), source.NewBatch()
	first.Add(syscall.SIGHUP)
	first.Add(syscall.SIGUSR1)
	next.Add(syscall.SIGUSR2)
	next.Add(syscall.SIGHUP)
	first.Merge(next)
	first.Merge(source.NewBatch())
	want := map[string]any{"signal": map[string]any{
		"name": "SIGHUP", "number": int(syscall.SIGHUP),
		"names": []any{"SIGHUP", "SIGUSR1", "SIGUSR2"},
	}}
	first.Binding()["signal"].(map[string]any)["names"].([]any)[0] = "changed"
	if diff := cmp.Diff(want, first.Binding()); diff != "" {
		t.Fatalf("signal binding mismatch (-want +got):\n%s", diff)
	}
}

// A subscription belongs to a single observer, even when two observe the same process signal.
func TestSignalSourceCloseLeavesOtherSubscribersActive(t *testing.T) {
	raw := map[string]any{"signals": []any{"winch"}}
	open := func() Source {
		t.Helper()
		source, err := NewDefaultRegistry().Open(t.Context(), "signal", OpenRequest{Config: raw})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { source.Close() })
		return source
	}
	first, second := open(), open()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := first.Next(ctx); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Next after close = %v", err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	if event, err := second.Next(ctx); err != nil || event != syscall.SIGWINCH {
		t.Fatalf("Next = %v, %v", event, err)
	}
}

// signal.Notify drops deliveries that do not fit, so repeats must not displace another signal.
func TestSignalSourceBurstKeepsOtherSignals(t *testing.T) {
	raw := map[string]any{"signals": []any{"WINCH", "USR1"}}
	source, err := SignalBuilder{}.Open(t.Context(), OpenRequest{Config: raw})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	// The probe confirms each delivery before the next, so the kernel cannot coalesce them.
	probe := make(chan os.Signal, 1)
	signal.Notify(probe, syscall.SIGWINCH, syscall.SIGUSR1)
	defer signal.Stop(probe)
	sent := []syscall.Signal{syscall.SIGWINCH, syscall.SIGWINCH, syscall.SIGWINCH, syscall.SIGUSR1}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, sig := range sent {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-probe:
		case <-ctx.Done():
			t.Fatalf("%s was not delivered", sig)
		}
	}
	for i, want := range sent {
		if got, err := source.Next(ctx); err != nil || got != want {
			t.Fatalf("delivery %d = %v, %v; want %v", i, got, err, want)
		}
	}
}
