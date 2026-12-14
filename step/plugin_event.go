package step

import (
	"encoding/json"
	"errors"
	"regexp"
)

var (
	// ErrEventQueueFull means at least one matching observer could not accept the event.
	ErrEventQueueFull = errors.New("plugin event queue is full")
	// ErrEventTooLarge means the payload exceeds what any observer queue can hold.
	ErrEventTooLarge = errors.New("plugin event payload is too large")
	// ErrEventStreamClosed means the workflow has stopped accepting events.
	ErrEventStreamClosed = errors.New("plugin event stream is closed")
)

var pluginEventName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// ValidPluginEventName reports whether a name can be published or matched.
func ValidPluginEventName(name string) bool { return pluginEventName.MatchString(name) }

// PluginEvent carries host-assigned sender information and a JSON payload.
type PluginEvent struct {
	From    string
	Plugin  string
	Name    string
	Payload json.RawMessage
}
