package observe

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// signalBuffer absorbs bursts while the scheduler is busy. signal.Notify drops what does not
// fit, so a small buffer would let repeats of one signal displace a different one.
const signalBuffer = 64

// SignalBuilder subscribes to notifications sent to the Wuko process.
type SignalBuilder struct{}

func (SignalBuilder) Type() string { return "signal" }

func (SignalBuilder) Validate(raw map[string]any) error {
	_, err := decodeSignals(raw, false)
	return err
}

func decodeSignals(raw map[string]any, resolved bool) ([]os.Signal, error) {
	var config struct {
		Signals []string `yaml:"signals"`
	}
	if err := decodeConfig(raw, &config); err != nil {
		return nil, err
	}
	// Calling signal.Notify with an empty list would subscribe to every signal.
	if len(config.Signals) == 0 {
		return nil, fmt.Errorf("signals must contain at least one signal name")
	}
	var signals []os.Signal
	for _, value := range config.Signals {
		if !resolved && templated(value) {
			continue
		}
		name := strings.ToUpper(strings.TrimSpace(value))
		name = "SIG" + strings.TrimPrefix(name, "SIG")
		switch name {
		case "SIGHUP", "SIGUSR1", "SIGUSR2", "SIGWINCH":
		case "SIGINT", "SIGTERM":
			return nil, fmt.Errorf("%s is reserved for workflow shutdown", name)
		default:
			return nil, fmt.Errorf("unsupported signal %q (expected SIGHUP, SIGUSR1, SIGUSR2, or SIGWINCH)", value)
		}
		number := unix.SignalNum(name)
		if slices.Contains(signals, os.Signal(number)) {
			return nil, fmt.Errorf("duplicate signal %s", name)
		}
		signals = append(signals, number)
	}
	return signals, nil
}

func (SignalBuilder) Open(ctx context.Context, request OpenRequest) (Source, error) {
	signals, err := decodeSignals(request.Config, true)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Subscribe before publishing readiness. Each observer owns its channel, so
	// closing one observer leaves other subscribers to the same signal intact.
	events := make(chan os.Signal, signalBuffer)
	signal.Notify(events, signals...)
	return &signalSource{
		signals: signals,
		events:  events,
		stop: sync.OnceFunc(func() {
			signal.Stop(events)
			close(events)
		}),
	}, nil
}

type signalSource struct {
	signals []os.Signal
	events  <-chan os.Signal
	stop    func()
}

func (*signalSource) Initial() any { return WaitForEvent{} }

func (source *signalSource) Next(ctx context.Context) (any, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case event, open := <-source.events:
		if !open {
			return nil, os.ErrClosed
		}
		return event, nil
	}
}

func (*signalSource) NewBatch() Batch { return &signalBatch{} }

func (source *signalSource) Metadata() map[string]any {
	names := make([]any, len(source.signals))
	for i, sig := range source.signals {
		names[i] = unix.SignalName(sig.(syscall.Signal))
	}
	return map[string]any{"pid": os.Getpid(), "signals": names}
}

func (source *signalSource) Close() error {
	source.stop()
	return nil
}

// Keep each signal kind once, even when debounce or queue combines different
// notifications. A single-signal handler can use the latest name directly.
type signalBatch struct {
	latest syscall.Signal
	names  []any
}

func (batch *signalBatch) Add(event any) {
	batch.latest = event.(syscall.Signal)
	name := unix.SignalName(batch.latest)
	if !slices.Contains(batch.names, any(name)) {
		batch.names = append(batch.names, name)
	}
}

func (batch *signalBatch) Merge(other Batch) {
	newer := other.(*signalBatch)
	if newer.Empty() {
		return
	}
	batch.latest = newer.latest
	for _, name := range newer.names {
		if !slices.Contains(batch.names, name) {
			batch.names = append(batch.names, name)
		}
	}
}

func (batch *signalBatch) Empty() bool { return batch.latest == 0 }

func (batch *signalBatch) Binding() map[string]any {
	return map[string]any{"signal": map[string]any{
		"name":   unix.SignalName(batch.latest),
		"number": int(batch.latest),
		"names":  slices.Clone(batch.names),
	}}
}
