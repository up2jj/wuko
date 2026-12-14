package observe

import (
	"strings"
	"testing"
)

func TestPluginEventConfig(t *testing.T) {
	t.Parallel()
	match := []any{map[string]any{"from": "watch", "name": "status.changed"}}
	for _, tc := range []struct {
		name string
		with map[string]any
		size int
		want string
	}{
		{name: "default", with: map[string]any{"match": match}, size: defaultPluginEventQueueSize},
		{name: "explicit", with: map[string]any{"match": match, "queue_size": 2}, size: 2},
		{name: "empty match", with: map[string]any{}, want: "at least one pair"},
		{name: "missing from", with: map[string]any{"match": []any{map[string]any{"name": "status.changed"}}}, want: "requires from"},
		{name: "invalid name", with: map[string]any{"match": []any{map[string]any{"from": "watch", "name": "status changed"}}}, want: "valid name"},
		{name: "zero capacity", with: map[string]any{"match": match, "queue_size": 0}, want: "positive integer"},
		{name: "fractional capacity", with: map[string]any{"match": match, "queue_size": 2.5}, want: "positive integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config, err := decodePluginEventConfig(tc.with, true)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("config error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil || config.QueueSize != tc.size {
				t.Fatalf("queue_size = %d, %v; want %d", config.QueueSize, err, tc.size)
			}
		})
	}
}
