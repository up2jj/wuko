package logging

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up2jj/wuko/plugin/sdk"
)

type blockedSession struct{ calls, closed int }

func (s *blockedSession) Write(ctx context.Context, r sdk.LogRecord) error {
	s.calls++
	if s.calls == 1 {
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("private-data")
}

func (s *blockedSession) Close(context.Context) error { s.closed++; return nil }

func TestPluginQueueBackpressure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := new(blockedSession)
		failures := 0
		q := queuedWriter{open: func(context.Context) (sdk.LogHandlerSession, error) { return s, nil }, failed: func(err error) {
			failures++
			if failures == 1 && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("first failure %v", err)
			}
			if err.Error() == "private-data" {
				t.Error("exposed plugin error")
			}
		}}
		event := sdk.LogRecord{Source: Reporter}
		if err := q.Write(t.Context(), event); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for range cap(q.queue) {
			if err := q.Write(t.Context(), event); err != nil {
				t.Fatal(err)
			}
		}
		if err := q.Write(t.Context(), event); err == nil {
			t.Fatal("overflow accepted")
		}
		time.Sleep(rpcTimeout)
		synctest.Wait()
		if err := q.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if failures != 257 || s.calls != 257 || s.closed != 1 {
			t.Fatalf("failures=%d session=%+v", failures, s)
		}
	})
}

func TestExplicitLogCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := new(blockedSession)
		q := queuedWriter{open: func(context.Context) (sdk.LogHandlerSession, error) { return s, nil }}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- q.Write(ctx, sdk.LogRecord{Source: Step}) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := q.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.calls != 1 || s.closed != 1 {
			t.Fatal(s)
		}
	})
}

type discardSession struct{}

func (discardSession) Write(context.Context, sdk.LogRecord) error { return nil }
func (discardSession) Close(context.Context) error                { return nil }

func TestPluginQueueCloseDuringWrites(t *testing.T) {
	t.Parallel()
	q := queuedWriter{open: func(context.Context) (sdk.LogHandlerSession, error) { return discardSession{}, nil }, failed: func(error) {}}
	var wg sync.WaitGroup
	for _, source := range []string{Step, Reporter, Step, Reporter} {
		wg.Go(func() {
			for range 200 {
				_ = q.Write(t.Context(), sdk.LogRecord{Source: source})
			}
		})
	}
	for range 2 {
		if err := q.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	for _, source := range []string{Step, Reporter} {
		if err := q.Write(t.Context(), sdk.LogRecord{Source: source}); err == nil {
			t.Errorf("%s write accepted after close", source)
		}
	}
}
