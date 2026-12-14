package engine

import (
	"bytes"
	"context"
	"io"
	"sync"

	"github.com/up2jj/wuko/step"
)

const maxPluginEventQueueBytes = 1 << 20

// PluginEventMatch selects an exact sender and event name. A subscription matches any of its pairs.
type PluginEventMatch struct {
	From string `yaml:"from"`
	Name string `yaml:"name"`
}

type pluginEventStream struct {
	mu     sync.Mutex
	queues map[*PluginEventSubscription]struct{}
	sealed bool
}

// PluginEventSubscription reads one workflow's events in acceptance order.
type PluginEventSubscription struct {
	stream   *pluginEventStream
	matches  map[PluginEventMatch]struct{}
	capacity int
	ready    chan struct{}

	// Protected by stream.mu, which also makes admission to multiple subscriptions atomic.
	pending []step.PluginEvent
	bytes   int
	closed  bool
}

func (stream *pluginEventStream) subscribe(matches []PluginEventMatch, capacity int) (*PluginEventSubscription, error) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.sealed {
		return nil, step.ErrEventStreamClosed
	}
	queue := &PluginEventSubscription{
		stream: stream, matches: make(map[PluginEventMatch]struct{}, len(matches)),
		capacity: capacity, ready: make(chan struct{}, 1),
	}
	for _, match := range matches {
		queue.matches[match] = struct{}{}
	}
	if stream.queues == nil {
		stream.queues = make(map[*PluginEventSubscription]struct{})
	}
	stream.queues[queue] = struct{}{}
	return queue, nil
}

func (stream *pluginEventStream) publish(ctx context.Context, event step.PluginEvent) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.sealed {
		return step.ErrEventStreamClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	match := PluginEventMatch{From: event.From, Name: event.Name}
	var recipients []*PluginEventSubscription
	for queue := range stream.queues {
		if _, ok := queue.matches[match]; !ok {
			continue
		}
		recipients = append(recipients, queue)
	}
	if len(recipients) == 0 {
		return nil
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
	return nil
}

func (stream *pluginEventStream) seal() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	stream.sealed = true
	for queue := range stream.queues {
		queue.signal()
	}
}

// Next returns io.EOF after the stream has been sealed and all accepted events read.
// Callers treat the returned payload as read-only.
func (queue *PluginEventSubscription) Next(ctx context.Context) (step.PluginEvent, error) {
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
	queue.pending = nil
	queue.bytes = 0
	queue.closed = true
	queue.signal()
	return nil
}

func (queue *PluginEventSubscription) signal() {
	select {
	case queue.ready <- struct{}{}:
	default:
	}
}
