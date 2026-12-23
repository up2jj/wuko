package engine

import (
	"bytes"
	"context"
	"io"
	"sync"

	"github.com/up2jj/wuko/correlation"
	"github.com/up2jj/wuko/step"
)

const maxPluginEventQueueBytes = 1 << 20

// PluginEventMatch selects an exact sender and event name. A subscription matches any of its pairs.
type PluginEventMatch struct {
	From string `yaml:"from"`
	Name string `yaml:"name"`
}

// pluginEventStream delivers one workflow run's events to its observers. Everything that may
// still publish holds the stream: the foreground, each background job that is not an observer,
// and each accepted event until its reaction finishes. Releasing the last hold seals the stream,
// so observers end only once no further event can arrive.
type pluginEventStream struct {
	// ctx ends when observers are canceled. Events published after that are dropped.
	ctx context.Context

	mu     sync.Mutex
	queues map[*PluginEventSubscription]struct{}
	holds  int
	sealed bool
}

// newPluginEventStream returns a stream already held once, by the foreground.
func newPluginEventStream(ctx context.Context) *pluginEventStream {
	return &pluginEventStream{ctx: ctx, queues: make(map[*PluginEventSubscription]struct{}), holds: 1}
}

// PluginEventSubscription reads one workflow's events in acceptance order.
type PluginEventSubscription struct {
	stream   *pluginEventStream
	scope    correlation.RunID
	matches  map[PluginEventMatch]struct{}
	capacity int
	ready    chan struct{}

	// Protected by stream.mu, which also makes admission to multiple subscriptions atomic.
	pending  []step.PluginEvent
	bytes    int
	reacting bool
	closed   bool
}

// subscribe registers an observer for events sent by steps of the scope run. Actions share the
// stream but run under their own ID, so their private step IDs never match.
func (stream *pluginEventStream) subscribe(scope correlation.RunID, matches []PluginEventMatch, capacity int) (*PluginEventSubscription, error) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.sealed {
		return nil, step.ErrEventStreamClosed
	}
	queue := &PluginEventSubscription{
		stream: stream, scope: scope, matches: make(map[PluginEventMatch]struct{}, len(matches)),
		capacity: capacity, ready: make(chan struct{}, 1),
	}
	for _, match := range matches {
		queue.matches[match] = struct{}{}
	}
	stream.queues[queue] = struct{}{}
	return queue, nil
}

// publish never blocks. It ignores the publisher's own cancellation, because a service that is
// being stopped may still emit while it shuts down.
func (stream *pluginEventStream) publish(scope correlation.RunID, event step.PluginEvent) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.ctx.Err() != nil {
		return nil
	}
	match := PluginEventMatch{From: event.From, Name: event.Name}
	var recipients []*PluginEventSubscription
	for queue := range stream.queues {
		if _, ok := queue.matches[match]; ok && queue.scope == scope {
			recipients = append(recipients, queue)
		}
	}
	if len(recipients) == 0 {
		return nil
	}
	if stream.sealed {
		return step.ErrEventStreamClosed
	}
	if len(event.Payload) > maxPluginEventQueueBytes {
		return step.ErrEventTooLarge
	}
	for _, queue := range recipients {
		if len(queue.pending) >= queue.capacity || len(event.Payload) > maxPluginEventQueueBytes-queue.bytes {
			return step.ErrEventQueueFull
		}
	}
	event.Payload = bytes.Clone(event.Payload)
	for _, queue := range recipients {
		queue.pending = append(queue.pending, event)
		queue.bytes += len(event.Payload)
		queue.signal()
	}
	stream.holds += len(recipients)
	return nil
}

func (stream *pluginEventStream) hold() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	stream.holds++
}

func (stream *pluginEventStream) release() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	stream.releaseLocked(1)
}

func (stream *pluginEventStream) releaseLocked(count int) {
	stream.holds -= count
	if stream.holds > 0 || stream.sealed {
		return
	}
	stream.sealed = true
	for queue := range stream.queues {
		queue.signal()
	}
}

// Next finishes the reaction to the previous event and waits for another. It returns io.EOF once
// the stream is sealed, when every accepted event has been handled and no publisher is left.
// Callers treat the returned payload as read-only.
func (queue *PluginEventSubscription) Next(ctx context.Context) (step.PluginEvent, error) {
	queue.stream.mu.Lock()
	queue.finishReactionLocked()
	queue.stream.mu.Unlock()
	for {
		queue.stream.mu.Lock()
		if err := ctx.Err(); err != nil {
			queue.stream.mu.Unlock()
			return step.PluginEvent{}, err
		}
		if len(queue.pending) > 0 {
			event := queue.pending[0]
			queue.pending[0] = step.PluginEvent{}
			if len(queue.pending) == 1 {
				queue.pending = queue.pending[:0]
			} else {
				queue.pending = queue.pending[1:]
			}
			queue.bytes -= len(event.Payload)
			queue.reacting = true
			queue.stream.mu.Unlock()
			return event, nil
		}
		sealed := queue.stream.sealed || queue.closed
		queue.stream.mu.Unlock()
		if sealed {
			return step.PluginEvent{}, io.EOF
		}
		select {
		case <-queue.ready:
		case <-ctx.Done():
			return step.PluginEvent{}, ctx.Err()
		}
	}
}

// Close unregisters the observer and releases its queued payloads.
func (queue *PluginEventSubscription) Close() error {
	queue.stream.mu.Lock()
	defer queue.stream.mu.Unlock()
	delete(queue.stream.queues, queue)
	queue.finishReactionLocked()
	queue.stream.releaseLocked(len(queue.pending))
	queue.pending = nil
	queue.bytes = 0
	queue.closed = true
	queue.signal()
	return nil
}

func (queue *PluginEventSubscription) finishReactionLocked() {
	if queue.reacting {
		queue.reacting = false
		queue.stream.releaseLocked(1)
	}
}

func (queue *PluginEventSubscription) signal() {
	select {
	case queue.ready <- struct{}{}:
	default:
	}
}
