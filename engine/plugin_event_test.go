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
	var stream, otherRun pluginEventStream
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	first, err := stream.subscribe([]PluginEventMatch{match, match}, 1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := stream.subscribe([]PluginEventMatch{match}, 2)
	if err != nil {
		t.Fatal(err)
	}
	isolated, err := otherRun.subscribe([]PluginEventMatch{match}, 2)
	if err != nil {
		t.Fatal(err)
	}
	event := step.PluginEvent{From: match.From, Name: match.Name, Payload: []byte(`1`)}
	if err := stream.publish(ctx, event); err != nil {
		t.Fatal(err)
	}
	event.Payload[0] = '2'
	if err := stream.publish(ctx, event); !errors.Is(err, step.ErrEventQueueFull) {
		t.Fatalf("publish to full queue = %v", err)
	}
	got, err := first.Next(ctx)
	if err != nil || string(got.Payload) != "1" {
		t.Fatalf("first event = %s, %v", got.Payload, err)
	}
	if err := stream.publish(ctx, event); err != nil {
		t.Fatalf("retry after draining = %v", err)
	}
	stream.seal()
	otherRun.seal()
	if err := stream.publish(ctx, event); !errors.Is(err, step.ErrEventStreamClosed) {
		t.Fatalf("publish to sealed stream = %v", err)
	}
	for _, tc := range []struct {
		queue *PluginEventSubscription
		want  string
	}{{first, "2"}, {second, "12"}, {isolated, ""}} {
		for i := range len(tc.want) {
			got, err := tc.queue.Next(ctx)
			if err != nil || string(got.Payload) != tc.want[i:i+1] {
				t.Fatalf("drain at %d = %s, %v, want %s", i, got.Payload, err, tc.want[i:i+1])
			}
		}
		if _, err := tc.queue.Next(ctx); err != io.EOF {
			t.Fatalf("drained queue = %v", err)
		}
	}
}

func TestPluginEventQueueBoundsPayloadBytes(t *testing.T) {
	t.Parallel()
	var stream pluginEventStream
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	queue, err := stream.subscribe([]PluginEventMatch{match}, 10)
	if err != nil {
		t.Fatal(err)
	}
	event := step.PluginEvent{From: match.From, Name: match.Name, Payload: bytes.Repeat([]byte("1"), maxPluginEventQueueBytes)}
	if err := stream.publish(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	event.Payload = []byte("null")
	if err := stream.publish(t.Context(), event); !errors.Is(err, step.ErrEventQueueFull) {
		t.Fatalf("publish over byte limit = %v", err)
	}
	event.Payload = bytes.Repeat([]byte("1"), maxPluginEventQueueBytes+1)
	if err := stream.publish(t.Context(), event); !errors.Is(err, step.ErrEventTooLarge) {
		t.Fatalf("publish over the payload limit = %v, want ErrEventTooLarge", err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.publish(t.Context(), event); err != nil {
		t.Fatalf("oversized publish without a matching observer = %v", err)
	}
}

func TestPluginEventQueueConcurrentPublishAndSeal(t *testing.T) {
	t.Parallel()
	var stream pluginEventStream
	match := PluginEventMatch{From: "watch", Name: "status.changed"}
	const publishers = 16
	queue, err := stream.subscribe([]PluginEventMatch{match}, publishers)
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
			results <- stream.publish(t.Context(), event)
		})
	}
	close(start)
	stream.seal()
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
