package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/up2jj/wuko/step"
)

func TestPluginEventQueueRejectsWholePublicationAndDrainsInOrder(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, otherRun := newPluginEventStream(ctx), newPluginEventStream(ctx)
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	first, err := stream.subscribe("run", []PluginEventMatch{match, match}, 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := stream.subscribe("run", []PluginEventMatch{match}, 2)
	if err != nil {
		t.Fatal(err)
	}
	isolated, err := otherRun.subscribe("run", []PluginEventMatch{match}, 2)
	if err != nil {
		t.Fatal(err)
	}
	event := step.PluginEvent{From: match.From, Name: match.Name, Payload: []byte(`1`)}
	if err := stream.publish("run", event); err != nil {
		t.Fatal(err)
	}
	event.Payload[0] = '2'
	if err := stream.publish("run", event); !errors.Is(err, step.ErrEventQueueFull) {
		t.Fatalf("publish to full queue = %v", err)
	}
	got, err := first.Next(ctx)
	if err != nil || string(got.Payload) != "1" {
		t.Fatalf("first event = %s, %v", got.Payload, err)
	}
	if err := stream.publish("run", event); err != nil {
		t.Fatalf("retry after draining = %v", err)
	}
	stream.release()
	otherRun.release()
	for _, tc := range []struct {
		queue *PluginEventSubscription
		want  string
	}{{first, "2"}, {second, "12"}} {
		for i := range len(tc.want) {
			got, err := tc.queue.Next(ctx)
			if err != nil || string(got.Payload) != tc.want[i:i+1] {
				t.Fatalf("drain at %d = %s, %v, want %s", i, got.Payload, err, tc.want[i:i+1])
			}
		}
	}
	// Both queues are empty, but their last reactions still run and may publish.
	if err := stream.publish("run", event); err != nil {
		t.Fatalf("publish from a running reaction = %v", err)
	}
	for _, queue := range []*PluginEventSubscription{first, second} {
		if _, err := queue.Next(ctx); err != nil {
			t.Fatalf("event published by a reaction = %v", err)
		}
	}
	var group sync.WaitGroup
	for _, queue := range []*PluginEventSubscription{first, second, isolated} {
		group.Go(func() {
			if _, err := queue.Next(ctx); err != io.EOF {
				t.Errorf("drained queue = %v", err)
			}
		})
	}
	group.Wait()
	if err := stream.publish("run", event); !errors.Is(err, step.ErrEventStreamClosed) {
		t.Fatalf("publish to sealed stream = %v", err)
	}
}

func TestPluginEventStreamDropsEventsAfterCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	stream := newPluginEventStream(ctx)
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	queue, err := stream.subscribe("run", []PluginEventMatch{match}, 1)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for range 2 {
		if err := stream.publish("run", step.PluginEvent{From: match.From, Name: match.Name, Payload: []byte("null")}); err != nil {
			t.Fatalf("publish after cancellation = %v", err)
		}
	}
	if len(queue.pending) != 0 {
		t.Fatalf("queued %d events after cancellation", len(queue.pending))
	}
}

func TestPluginEventQueueBoundsPayloadBytes(t *testing.T) {
	t.Parallel()
	stream := newPluginEventStream(t.Context())
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	queue, err := stream.subscribe("run", []PluginEventMatch{match}, 10)
	if err != nil {
		t.Fatal(err)
	}
	event := step.PluginEvent{From: match.From, Name: match.Name, Payload: bytes.Repeat([]byte("1"), maxPluginEventQueueBytes)}
	if err := stream.publish("run", event); err != nil {
		t.Fatal(err)
	}
	event.Payload = []byte("null")
	if err := stream.publish("run", event); !errors.Is(err, step.ErrEventQueueFull) {
		t.Fatalf("publish over byte limit = %v", err)
	}
	event.Payload = bytes.Repeat([]byte("1"), maxPluginEventQueueBytes+1)
	if err := stream.publish("run", event); !errors.Is(err, step.ErrEventTooLarge) {
		t.Fatalf("publish over the payload limit = %v, want ErrEventTooLarge", err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.publish("run", event); err != nil {
		t.Fatalf("oversized publish without a matching observer = %v", err)
	}
}

func TestPluginEventQueueConcurrentPublishAndSeal(t *testing.T) {
	t.Parallel()
	stream := newPluginEventStream(t.Context())
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	const publishers = 16
	queue, err := stream.subscribe("run", []PluginEventMatch{match}, publishers)
	if err != nil {
		t.Fatal(err)
	}
	event := step.PluginEvent{From: match.From, Name: match.Name, Payload: []byte("null")}
	start := make(chan struct{})
	results := make(chan error, publishers)
	var group sync.WaitGroup
	for range publishers {
		group.Go(func() {
			<-start
			results <- stream.publish("run", event)
		})
	}
	close(start)
	stream.release()
	group.Wait()
	close(results)
	for err := range results {
		switch {
		case err == nil:
			if _, err := queue.Next(t.Context()); err != nil {
				t.Fatalf("admitted publication missing after seal: %v", err)
			}
		case !errors.Is(err, step.ErrEventStreamClosed):
			t.Fatalf("publish racing seal = %v", err)
		}
	}
	if _, err := queue.Next(t.Context()); err != io.EOF {
		t.Fatalf("drained queue = %v", err)
	}
}
