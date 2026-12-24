package logging

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/up2jj/wuko/plugin/sdk"
)

const rpcTimeout = 5 * time.Second

type queuedRecord struct {
	ctx    context.Context
	record sdk.LogRecord
	done   chan error
}

type queuedWriter struct {
	open     func(context.Context) (sdk.LogHandlerSession, error)
	failed   func(error)
	once     sync.Once
	mu       sync.RWMutex // held for reading while sending, so Close never races a send
	closed   bool
	queue    chan queuedRecord
	finished chan error
	stop     context.CancelFunc
}

func (q *queuedWriter) Write(ctx context.Context, r sdk.LogRecord) error {
	if r.Source != Step {
		return q.send(ctx, queuedRecord{record: r})
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	item := queuedRecord{ctx: ctx, record: r, done: make(chan error, 1)}
	if err := q.send(ctx, item); err != nil {
		return err
	}
	select {
	case err := <-item.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// send waits for room only when a caller is waiting for the delivery result.
func (q *queuedWriter) send(ctx context.Context, item queuedRecord) error {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return errors.New("plugin log handler closed")
	}
	q.once.Do(func() {
		q.queue = make(chan queuedRecord, 256)
		q.finished = make(chan error, 1)
		var worker context.Context
		worker, q.stop = context.WithCancel(context.Background())
		go q.run(worker)
	})
	if item.done != nil {
		select {
		case q.queue <- item:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case q.queue <- item:
		return nil
	default:
		return errors.New("plugin log queue full")
	}
}

func (q *queuedWriter) run(ctx context.Context) {
	var session sdk.LogHandlerSession
	for item := range q.queue {
		if ctx.Err() != nil {
			break
		}
		op, cancel := context.WithTimeout(ctx, rpcTimeout)
		var stop func() bool
		if item.ctx != nil {
			stop = context.AfterFunc(item.ctx, cancel)
			if item.ctx.Err() != nil {
				cancel()
			}
		}
		var err error
		if session == nil && op.Err() == nil {
			session, err = q.open(op)
		}
		if err == nil {
			err = op.Err()
		}
		if err == nil {
			err = session.Write(op, item.record)
		}
		cancel()
		if stop != nil {
			stop()
		}
		if err != nil {
			err = deliveryError(err)
		}
		if item.done != nil {
			item.done <- err
		} else if err != nil {
			q.failed(err)
		}
	}
	var closeErr error
	if session != nil {
		op, cancel := context.WithTimeout(ctx, rpcTimeout)
		if err := session.Close(op); err != nil {
			closeErr = deliveryError(err)
		}
		cancel()
	}
	q.finished <- closeErr
}

// Plugin errors may quote configuration, credentials or message contents.
func deliveryError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("plugin log delivery failed")
}

func (q *queuedWriter) Close(ctx context.Context) error {
	q.mu.Lock()
	started := q.queue != nil && !q.closed
	q.closed = true
	if started {
		close(q.queue)
	}
	q.mu.Unlock()
	if !started {
		return nil
	}
	defer q.stop()
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	select {
	case err := <-q.finished:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
