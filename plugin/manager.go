package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/helper"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/step"
	luastep "github.com/up2jj/wuko/steps/lua"
	"github.com/up2jj/wuko/workflow"
)

type Config struct {
	CWD         func() (string, error)
	HomeDir     func() (string, error)
	ConfigDir   func() (string, error)
	CacheDir    func() (string, error)
	Stderr      io.Writer
	HostVersion string
	HTTPClient  *http.Client
}

type Manager struct {
	config       Config
	mu           sync.Mutex
	declarations map[string]workflow.ResolvedPluginSource
	store        *releaseStore
	plugins      map[string]*runningPlugin
	failures     map[string]error
	loading      map[string]*loadState
	temporary    []string
	// attached holds the namespaces registered by Attach, which no workflow declares.
	attached   map[string]bool
	generation uint64
	closed     bool
}

// loadState is the in-flight gate for one namespace. Loading a plugin downloads a
// release, launches a process, and - for v3 - fetches every advertised action, none
// of which may run under m.mu: that lock guards the maps for every namespace, so
// holding it would serialize unrelated plugins behind one plugin's network I/O.
// A caller that finds a namespace already in flight waits here instead of launching
// the same plugin a second time.
type loadState struct {
	done chan struct{}
}

type initializeResult struct {
	LogHandlers []struct {
		Type string `json:"type"`
	} `json:"log_handlers,omitempty"`
	Protocol  string                `json:"protocol"`
	Namespace string                `json:"namespace"`
	Lifecycle bool                  `json:"lifecycle,omitempty"`
	Steps     []stepDeclaration     `json:"steps"`
	Executors []executorDeclaration `json:"executors"`
	Helpers   []helperDeclaration   `json:"helpers,omitempty"`
	Actions   []string              `json:"actions,omitempty"`
}
type helperDeclaration struct {
	Name string `json:"name"`
}
type stepDeclaration struct {
	Type          string                   `json:"type"`
	Cleanup       bool                     `json:"cleanup,omitempty"`
	Service       bool                     `json:"service,omitempty"`
	HostCallbacks []string                 `json:"host_callbacks,omitempty"`
	Outputs       *outputSchemaDeclaration `json:"outputs,omitempty"`
	// Executor (v4) lets the step run inside executor blocks; see pluginStep.executorSession.
	Executor bool `json:"executor,omitempty"`
}

// outputSchemaDeclaration is the language-neutral plugin wire representation.
// An omitted declaration is open for compatibility; a nil Fields value is a
// scalar unless Open is set, while an object (including an empty one) has
// non-nil Fields. `{"open": true}` alone is an open object with no known keys.
type outputSchemaDeclaration struct {
	Open   bool                               `json:"open,omitempty"`
	Fields map[string]outputSchemaDeclaration `json:"fields"`
	Items  *outputSchemaDeclaration           `json:"items,omitempty"`
}

func (schema outputSchemaDeclaration) stepSchema() step.OutputSchema {
	if schema.Items != nil {
		return step.Array(schema.Items.stepSchema())
	}
	if schema.Fields == nil && !schema.Open {
		return step.Scalar()
	}
	fields := make(map[string]step.OutputSchema, len(schema.Fields))
	for name, child := range schema.Fields {
		fields[name] = child.stepSchema()
	}
	if schema.Open {
		return step.OpenObject(fields)
	}
	return step.ClosedObject(fields)
}

type executorDeclaration struct {
	Type               string `json:"type"`
	CancelStopsProcess bool   `json:"cancel_stops_process"`
	// FileSystem, Stdin, and TTY (v4) advertise optional session capabilities: the
	// executor.fs.* methods, stdin streamed through host.input.read, and TTY runs.
	FileSystem bool `json:"filesystem,omitempty"`
	Stdin      bool `json:"stdin,omitempty"`
	TTY        bool `json:"tty,omitempty"`
}

// executorRunResult defines the language-neutral wire format in snake_case.
type executorRunResult struct {
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	ExitCode        int    `json:"exit_code"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
}

func (result executorRunResult) processResult() process.Result {
	return process.Result{
		Stdout:          result.Stdout,
		Stderr:          result.Stderr,
		ExitCode:        result.ExitCode,
		StdoutTruncated: result.StdoutTruncated,
		StderrTruncated: result.StderrTruncated,
	}
}

type runningPlugin struct {
	namespace   string
	protocol    string
	client      *client
	initialized initializeResult
	startWith   map[string]any
	lifecycleMu sync.Mutex
	started     bool
	startErr    error
	actionMu    sync.Mutex
	actions     map[string]json.RawMessage
}

func NewManager(config Config) *Manager {
	if config.CWD == nil {
		config.CWD = os.Getwd
	}
	if config.HomeDir == nil {
		config.HomeDir = os.UserHomeDir
	}
	if config.ConfigDir == nil {
		config.ConfigDir = os.UserConfigDir
	}
	if config.Stderr == nil {
		config.Stderr = io.Discard
	}
	return &Manager{config: config, store: &releaseStore{config: config}, declarations: make(map[string]workflow.ResolvedPluginSource), plugins: make(map[string]*runningPlugin), failures: make(map[string]error), loading: make(map[string]*loadState), attached: make(map[string]bool)}
}

func (m *Manager) ResolveStep(ctx context.Context, name string, raw map[string]any) (step.Runner, error) {
	if err := m.configureSources(workflow.ResolvedPluginsFromContext(ctx)); err != nil {
		return nil, err
	}
	namespace, err := namespaceForType(name)
	if err != nil {
		return nil, fmt.Errorf("unknown step type %q", name)
	}
	if err := m.requireDeclaration(ctx, namespace); err != nil {
		return nil, err
	}
	plugin, err := m.load(ctx, namespace)
	if err != nil {
		return nil, err
	}
	var declaration *stepDeclaration
	for index := range plugin.initialized.Steps {
		if plugin.initialized.Steps[index].Type == name {
			declaration = &plugin.initialized.Steps[index]
			break
		}
	}
	if declaration == nil {
		return nil, fmt.Errorf("plugin %q does not declare step type %q", namespace, name)
	}
	base := &pluginStep{plugin: plugin, declaration: *declaration, name: name, raw: raw}
	switch {
	case declaration.Cleanup && declaration.Executor:
		return &cleaningExecutorPluginStep{cleaningPluginStep: &cleaningPluginStep{pluginStep: base}}, nil
	case declaration.Cleanup:
		return &cleaningPluginStep{pluginStep: base}, nil
	case declaration.Executor:
		return &executorPluginStep{pluginStep: base}, nil
	}
	return base, nil
}

// ResolveOutputSchema implements step.OutputSchemaResolver for plugin steps.
// Schema-less plugins remain open and therefore preserve the v1/v2 contract.
func (m *Manager) ResolveOutputSchema(ctx context.Context, name string) (step.OutputSchema, bool, error) {
	if err := m.configureSources(workflow.ResolvedPluginsFromContext(ctx)); err != nil {
		return step.OutputSchema{}, false, err
	}
	namespace, err := namespaceForType(name)
	if err != nil {
		return step.OutputSchema{}, false, nil
	}
	if err := m.requireDeclaration(ctx, namespace); err != nil {
		return step.OutputSchema{}, false, err
	}
	plugin, err := m.load(ctx, namespace)
	if err != nil {
		return step.OutputSchema{}, false, err
	}
	for _, declaration := range plugin.initialized.Steps {
		if declaration.Type == name {
			if declaration.Outputs == nil {
				return step.OutputSchema{}, false, nil
			}
			return declaration.Outputs.stepSchema(), true, nil
		}
	}
	return step.OutputSchema{}, false, nil
}

func (m *Manager) ResolveExecutor(ctx context.Context, name string, raw map[string]any) (executor.Provider, error) {
	if err := m.configureSources(workflow.ResolvedPluginsFromContext(ctx)); err != nil {
		return nil, err
	}
	namespace, err := namespaceForType(name)
	if err != nil {
		return nil, fmt.Errorf("unknown executor type %q", name)
	}
	if err := m.requireDeclaration(ctx, namespace); err != nil {
		return nil, err
	}
	plugin, err := m.load(ctx, namespace)
	if err != nil {
		return nil, err
	}
	for _, declaration := range plugin.initialized.Executors {
		if declaration.Type == name {
			return &pluginExecutor{plugin: plugin, name: name, raw: raw, declaration: declaration}, nil
		}
	}
	return nil, fmt.Errorf("plugin %q does not declare executor type %q", namespace, name)
}

// hostTerminalAcquire is the v4 host callback a step declares to take over the user's
// terminal; declaring it also permits host.terminal.release.
const hostTerminalAcquire = "host.terminal.acquire"

var helperNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
var actionNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// LoadHelpers initializes every explicitly declared plugin and returns its immutable helper set.
func (m *Manager) LoadHelpers(ctx context.Context, sources map[string]workflow.ResolvedPluginSource) (helper.Set, error) {
	if err := m.configureSources(sources); err != nil {
		return nil, err
	}
	result := make(helper.Set)
	for _, namespace := range slices.Sorted(maps.Keys(sources)) {
		loaded, err := m.load(ctx, namespace)
		if err != nil {
			return nil, err
		}
		for _, declaration := range loaded.initialized.Helpers {
			exposed := exposedHelperName(namespace, declaration.Name)
			if !helperNamePattern.MatchString(declaration.Name) {
				return nil, fmt.Errorf("plugin %q has invalid helper declaration %q", namespace, declaration.Name)
			}
			if _, exists := result[exposed]; exists {
				return nil, fmt.Errorf("plugin helper name %q is declared more than once", exposed)
			}
			plugin, localName := loaded, declaration.Name
			result[exposed] = func(callCtx context.Context, args []any) (any, error) {
				if err := plugin.start(callCtx); err != nil {
					return nil, err
				}
				var response struct {
					Value any `json:"value"`
				}
				if err := plugin.client.call(callCtx, "helper.call", map[string]any{"name": localName, "args": args}, &response, nil); err != nil {
					return nil, err
				}
				return workflow.RuntimeValue(response.Value), nil
			}
		}
	}
	return result, nil
}

// LoadAction returns the cached immutable JSON object advertised by a v3 plugin.
// Retrieval deliberately does not start the plugin lifecycle.
func (m *Manager) LoadAction(ctx context.Context, namespace, name string) (json.RawMessage, error) {
	if err := m.configureSources(workflow.ResolvedPluginsFromContext(ctx)); err != nil {
		return nil, err
	}
	if !validNamespace(namespace) || !actionNamePattern.MatchString(name) {
		return nil, fmt.Errorf("invalid plugin action %q", namespace+"/"+name)
	}
	if err := m.requireDeclaration(ctx, namespace); err != nil {
		return nil, err
	}
	loaded, err := m.load(ctx, namespace)
	if err != nil {
		return nil, err
	}
	if !supportsActions(loaded.protocol) {
		return nil, fmt.Errorf("plugin %q uses %s and cannot expose actions", namespace, loaded.protocol)
	}
	if !slices.Contains(loaded.initialized.Actions, name) {
		return nil, fmt.Errorf("plugin %q does not declare action %q", namespace, name)
	}
	return loaded.loadAction(ctx, name)
}

func (plugin *runningPlugin) loadAction(ctx context.Context, name string) (json.RawMessage, error) {
	plugin.actionMu.Lock()
	defer plugin.actionMu.Unlock()
	if cached := plugin.actions[name]; cached != nil {
		return bytes.Clone(cached), nil
	}
	var response struct {
		Action json.RawMessage `json:"action"`
	}
	if err := plugin.client.call(ctx, "action.get", map[string]any{"name": name}, &response, nil); err != nil {
		return nil, fmt.Errorf("loading plugin action %q: %w", plugin.namespace+"/"+name, err)
	}
	if len(response.Action) == 0 {
		return nil, fmt.Errorf("plugin action %q returned no action object", plugin.namespace+"/"+name)
	}
	if err := workflow.ValidatePluginAction(response.Action, "plugin:"+plugin.namespace+"/"+name, initializedHelperNames(plugin.initialized, plugin.namespace)...); err != nil {
		return nil, fmt.Errorf("plugin action %q is invalid: %w", plugin.namespace+"/"+name, err)
	}
	if plugin.actions == nil {
		plugin.actions = make(map[string]json.RawMessage)
	}
	plugin.actions[name] = bytes.Clone(response.Action)
	return bytes.Clone(response.Action), nil
}

func initializedHelperNames(initialized initializeResult, namespace string) []string {
	names := make([]string, 0, len(initialized.Helpers))
	for _, declaration := range initialized.Helpers {
		names = append(names, exposedHelperName(namespace, declaration.Name))
	}
	return names
}

func exposedHelperName(namespace, name string) string {
	return strings.ReplaceAll(namespace, "-", "_") + "_" + name
}

func (m *Manager) configureSources(sources map[string]workflow.ResolvedPluginSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for namespace, source := range sources {
		if m.attached[namespace] {
			continue
		}
		canonical, err := source.CanonicalSource()
		if err != nil {
			return err
		}
		source.Source = canonical
		if previous, ok := m.declarations[namespace]; ok {
			if previous.SourceIdentity() != source.SourceIdentity() || previous.SHA256 != source.SHA256 {
				return fmt.Errorf("plugin %q has conflicting workflow declarations: %s (%s) and %s (%s)", namespace, diagnosticPluginSource(previous.Source), shortDigest(previous.SHA256), diagnosticPluginSource(source.Source), shortDigest(source.SHA256))
			}
			if !reflect.DeepEqual(previous.With, source.With) {
				return fmt.Errorf("plugin %q has conflicting workflow configuration for %s (%s)", namespace, diagnosticPluginSource(source.Source), shortDigest(source.SHA256))
			}
			continue
		}
		if m.plugins[namespace] != nil {
			return fmt.Errorf("plugin %q was loaded before its authoritative declaration", namespace)
		}
		m.declarations[namespace] = source
	}
	return nil
}

// Attach registers a plugin that is already running and speaks the protocol over the given
// streams, as though namespace had been declared and loaded from a pinned release. It lets a
// plugin implementation be exercised in process against the real host; the steps, executors,
// and helpers of an attached namespace need no plugins: declaration. The manager owns the
// connection afterwards and shuts it down on Close.
func (m *Manager) Attach(ctx context.Context, namespace string, toPlugin io.WriteCloser, fromPlugin io.Reader) error {
	if !validNamespace(namespace) {
		return fmt.Errorf("invalid plugin namespace %q", namespace)
	}
	c := newClient(nil, toPlugin)
	go c.read(fromPlugin)
	var initialized initializeResult
	err := c.call(ctx, "initialize", map[string]any{"protocol": Protocol, "host_version": m.config.HostVersion}, &initialized, nil)
	if err == nil && (initialized.Protocol != Protocol || initialized.Namespace != namespace) {
		err = fmt.Errorf("handshake namespace or protocol mismatch")
	}
	if err == nil {
		err = validateInitializeDeclarations(namespace, Protocol, initialized)
	}
	if err != nil {
		closeClient(c)
		return fmt.Errorf("attaching plugin %q: %w", namespace, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.plugins[namespace] != nil || m.loading[namespace] != nil {
		go closeClient(c)
		return fmt.Errorf("attaching plugin %q: the namespace is already in use", namespace)
	}
	m.plugins[namespace] = &runningPlugin{namespace: namespace, protocol: Protocol, client: c, initialized: initialized}
	m.attached[namespace] = true
	return nil
}

func diagnosticPluginSource(source string) string {
	if !strings.HasPrefix(source, "https://") {
		return source
	}
	parsed, err := url.Parse(source)
	if err != nil {
		return "HTTPS source"
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	return parsed.String()
}

func shortDigest(value string) string {
	if len(value) <= 12 {
		return value
	}
	return value[:12]
}

func namespaceForType(name string) (string, error) {
	parts := strings.Split(name, ".")
	if len(parts) != 2 || !validNamespace(parts[0]) || parts[1] == "" {
		return "", fmt.Errorf("not a plugin type")
	}
	return parts[0], nil
}

func (m *Manager) load(ctx context.Context, namespace string) (*runningPlugin, error) {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, fmt.Errorf("plugin manager is closed")
		}
		if existing := m.plugins[namespace]; existing != nil {
			m.mu.Unlock()
			return existing, nil
		}
		if failure := m.failures[namespace]; failure != nil {
			m.mu.Unlock()
			return nil, failure
		}
		if inflight := m.loading[namespace]; inflight != nil {
			m.mu.Unlock()
			select {
			case <-inflight.done:
				// The leader recorded its outcome in plugins or failures, so the next turn of
				// the loop reads it. A leader that stopped on a transient context error
				// recorded neither, and the loop takes the load over instead.
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		state := &loadState{done: make(chan struct{})}
		m.loading[namespace] = state
		declaration, declared := m.declarations[namespace]
		generation := m.generation
		m.mu.Unlock()

		plugin, directory, err := m.bring(ctx, namespace, declaration, declared)

		var discard *runningPlugin
		m.mu.Lock()
		switch {
		case err != nil:
			// Context and transport errors are transient: a run canceled mid-download must not
			// poison the namespace for the cleanup scope, which runs with cancellation stripped,
			// and a dropped connection must not defeat a retry. A load overtaken by Reset
			// belongs to a scope that is already gone.
			var transient transientError
			if !m.closed && m.generation == generation && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.As(err, &transient) {
				m.failures[namespace] = err
			}
		case m.closed || m.generation != generation:
			// Close or Reset overtook this load, so the plugin belongs to a scope that is
			// already gone: tear it down here rather than register it into the next one.
			discard, plugin = plugin, nil
			err = fmt.Errorf("plugin manager was reset while loading plugin %q", namespace)
		default:
			m.plugins[namespace] = plugin
		}
		// An extracted directory outlives a failed load: teardown owns its removal exactly as
		// it does for a plugin that started, unless this load's scope is already gone.
		if directory != "" && discard == nil && !m.closed && m.generation == generation {
			m.temporary = append(m.temporary, directory)
			directory = ""
		}
		delete(m.loading, namespace)
		close(state.done)
		m.mu.Unlock()

		if discard != nil {
			closeClient(discard.client)
		}
		if directory != "" {
			_ = os.RemoveAll(directory)
		}
		if err != nil {
			return nil, err
		}
		return plugin, nil
	}
}

// bring performs the expensive half of a load - fetching and extracting a release,
// launching the process, validating its declarations, and prefetching the actions a
// v3 plugin advertises - with no manager lock held. Any directory it extracted into
// is returned even on failure, so the caller can hand it to teardown.
func (m *Manager) bring(ctx context.Context, namespace string, declaration workflow.ResolvedPluginSource, declared bool) (*runningPlugin, string, error) {
	if !declared || !validDigest(declaration.SHA256) {
		return nil, "", fmt.Errorf("plugin %q requires a declared, resolved plugins.%s entry", namespace, namespace)
	}
	release, err := m.store.pinned(ctx, namespace, declaration.Source, declaration.SHA256)
	if err != nil {
		return nil, "", fmt.Errorf("fetching plugin %q: %w", namespace, err)
	}
	protocol := release.Manifest.Protocol
	directory, err := os.MkdirTemp("", "wuko-plugin-"+namespace+"-")
	if err != nil {
		return nil, "", err
	}
	path, err := Extract(release, directory)
	if err != nil {
		_ = os.RemoveAll(directory)
		return nil, "", err
	}
	startWith, err := cloneWith(declaration.With)
	if err != nil {
		return nil, directory, err
	}
	c, initialized, protocol, err := launchInitialized(ctx, path, namespace, protocol, m.config.HostVersion, m.config.Stderr)
	if err != nil {
		return nil, directory, err
	}
	if err := validateInitializeDeclarations(namespace, protocol, initialized); err != nil {
		closeClient(c)
		return nil, directory, err
	}
	plugin := &runningPlugin{namespace: namespace, protocol: protocol, client: c, initialized: initialized, startWith: startWith}
	if supportsActions(protocol) {
		for _, name := range initialized.Actions {
			if _, err := plugin.loadAction(ctx, name); err != nil {
				closeClient(c)
				return nil, directory, err
			}
		}
	}
	return plugin, directory, nil
}

func launchInitialized(ctx context.Context, path, namespace, protocol, hostVersion string, stderr io.Writer) (*client, initializeResult, string, error) {
	protocols := []string{protocol}
	// An installed release pins its protocol; only a bare development or PATH executable leaves
	// Wuko to negotiate, and only then may the plugin answer with a protocol other than the one
	// offered.
	negotiating := protocol == ""
	if negotiating {
		protocols = []string{ProtocolV5, ProtocolV4, ProtocolV3, ProtocolV2, ProtocolV1}
	}
	var attempts []error
	for _, candidate := range protocols {
		client, err := launch(ctx, path, stderr)
		if err != nil {
			attempts = append(attempts, fmt.Errorf("%s launch: %w", candidate, err))
			continue
		}
		var initialized initializeResult
		err = client.call(ctx, "initialize", map[string]any{"protocol": candidate, "host_version": hostVersion}, &initialized, nil)
		if err == nil && initialized.Namespace == namespace {
			if initialized.Protocol == candidate {
				return client, initialized, candidate, nil
			}
			// The plugin named a protocol Wuko was going to offer anyway, so take it at its
			// word rather than shutting the process down and relaunching it to be told the
			// same thing. Declarations are validated against the accepted protocol next.
			if negotiating && slices.Contains(protocols, initialized.Protocol) {
				return client, initialized, initialized.Protocol, nil
			}
		}
		if err == nil {
			err = fmt.Errorf("handshake namespace or protocol mismatch")
		}
		attempts = append(attempts, fmt.Errorf("%s: %w", candidate, err))
		closeClient(client)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, initializeResult{}, "", fmt.Errorf("initializing plugin %q: %w", namespace, errors.Join(attempts...))
}

func validateInitializeDeclarations(namespace, protocol string, initialized initializeResult) error {
	seen := make(map[string]bool)
	for _, item := range initialized.Steps {
		if seen[item.Type] || !validDeclarationType(namespace, item.Type) {
			return fmt.Errorf("plugin %q has invalid or duplicate declaration %q", namespace, item.Type)
		}
		if protocol == ProtocolV1 && (item.Service || len(item.HostCallbacks) != 0) {
			return fmt.Errorf("plugin %q declares v2 step capabilities with protocol v1", namespace)
		}
		if !supportsV4(protocol) && item.Executor {
			return fmt.Errorf("plugin %q declares v4 step capabilities with protocol %s", namespace, protocol)
		}
		seenCallbacks := make(map[string]bool)
		for _, callback := range item.HostCallbacks {
			known := callback == "host.template.validate" || callback == "host.template.render" || callback == "host.function.call" || callback == hostEventEmit || (callback == hostTerminalAcquire && supportsV4(protocol))
			if seenCallbacks[callback] || !known {
				return fmt.Errorf("plugin %q has invalid or duplicate host callback %q", namespace, callback)
			}
			seenCallbacks[callback] = true
		}
		seen[item.Type] = true
		if item.Outputs != nil {
			if err := validateOutputSchema(*item.Outputs); err != nil {
				return fmt.Errorf("plugin %q step %q has invalid output schema: %w", namespace, item.Type, err)
			}
		}
	}
	for _, item := range initialized.Executors {
		if seen[item.Type] || !validDeclarationType(namespace, item.Type) {
			return fmt.Errorf("plugin %q has invalid or duplicate declaration %q", namespace, item.Type)
		}
		if !supportsV4(protocol) && (item.FileSystem || item.Stdin || item.TTY) {
			return fmt.Errorf("plugin %q declares v4 executor capabilities with protocol %s", namespace, protocol)
		}
		seen[item.Type] = true
	}
	for _, h := range initialized.LogHandlers {
		if protocol != ProtocolV5 || !validDeclarationType(namespace, h.Type) || seen[h.Type] {
			return fmt.Errorf("plugin %q has invalid or duplicate log handler %q for %s", namespace, h.Type, protocol)
		}
		seen[h.Type] = true
	}
	seenHelpers := make(map[string]bool)
	reservedHelpers := luastep.BuiltinHelperNames()
	for _, item := range initialized.Helpers {
		if seenHelpers[item.Name] || !helperNamePattern.MatchString(item.Name) {
			return fmt.Errorf("plugin %q has invalid or duplicate helper declaration %q", namespace, item.Name)
		}
		exposed := exposedHelperName(namespace, item.Name)
		if _, reserved := reservedHelpers[exposed]; reserved {
			return fmt.Errorf("plugin %q helper %q conflicts with built-in helper %q", namespace, item.Name, exposed)
		}
		seenHelpers[item.Name] = true
	}
	if !supportsActions(protocol) && len(initialized.Actions) != 0 {
		return fmt.Errorf("plugin %q declares actions with protocol %s", namespace, protocol)
	}
	seenActions := make(map[string]bool, len(initialized.Actions))
	for _, name := range initialized.Actions {
		if seenActions[name] || !actionNamePattern.MatchString(name) {
			return fmt.Errorf("plugin %q has invalid or duplicate action declaration %q", namespace, name)
		}
		seenActions[name] = true
	}
	return nil
}

func validDeclarationType(namespace, typeName string) bool {
	prefix := namespace + "."
	return strings.HasPrefix(typeName, prefix) && len(typeName) > len(prefix) && strings.Count(typeName, ".") == 1
}

func validateOutputSchema(schema outputSchemaDeclaration) error {
	if schema.Items != nil {
		if schema.Fields != nil || schema.Open {
			return fmt.Errorf("array schema cannot also declare fields or open")
		}
		return validateOutputSchema(*schema.Items)
	}
	if schema.Fields == nil {
		// A scalar, or `{"open": true}` alone, which is an open object with no known keys.
		return nil
	}
	for name, child := range schema.Fields {
		if name == "" {
			return fmt.Errorf("object schema contains an empty field name")
		}
		if err := validateOutputSchema(child); err != nil {
			return fmt.Errorf("field %q: %w", name, err)
		}
	}
	return nil
}

func (plugin *runningPlugin) start(ctx context.Context) error {
	plugin.lifecycleMu.Lock()
	defer plugin.lifecycleMu.Unlock()
	if plugin.started {
		return nil
	}
	if plugin.startErr != nil {
		return plugin.startErr
	}
	if !plugin.initialized.Lifecycle {
		plugin.started = true
		return nil
	}
	err := plugin.client.call(ctx, "plugin.start", map[string]any{"with": plugin.startWith}, &struct{}{}, nil)
	if err == nil {
		plugin.started = true
		return nil
	}
	// Context errors are transient, exactly as in Manager.load: a run canceled while the plugin
	// was starting must not poison it for the cleanup scope, which runs with cancellation
	// stripped and still has to stop what the run left behind.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	plugin.startErr = err
	return err
}

func (plugin *runningPlugin) lifecycleStarted() bool {
	plugin.lifecycleMu.Lock()
	defer plugin.lifecycleMu.Unlock()
	return plugin.started && plugin.initialized.Lifecycle
}

// closeClient tears down a client that never became a managed plugin. The bounded
// context stops a plugin that ignores shutdown from hanging the manager lock.
func closeClient(c *client) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.close(ctx)
}

// Close stops every started plugin, shuts down processes, and joins teardown errors.
func (m *Manager) Close(ctx context.Context, reason string) error {
	return m.teardown(ctx, reason, true)
}

// Reset stops every started plugin and drops the declarations, loaded plugins, and extracted
// installations left by the run that just finished, leaving the manager usable. A host that runs
// several workflows in one process - the picker reopened by a return destination - owes each run
// its own plugin declarations and lifecycle bracket, exactly as a separate invocation gets.
func (m *Manager) Reset(ctx context.Context, reason string) error {
	m.store.reset()
	return m.teardown(ctx, reason, false)
}

func (m *Manager) teardown(ctx context.Context, reason string, permanent bool) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = permanent
	plugins := make([]*runningPlugin, 0, len(m.plugins))
	for _, p := range m.plugins {
		plugins = append(plugins, p)
	}
	temporary := append([]string(nil), m.temporary...)
	if !permanent {
		clear(m.declarations)
		clear(m.plugins)
		clear(m.attached)
		clear(m.failures)
		m.temporary = nil
		// Loads that started before this reset belong to the scope being dropped; the bump
		// makes each of them discard its plugin instead of registering it into the new one.
		m.generation++
	}
	m.mu.Unlock()
	var result error
	for _, p := range plugins {
		// ctx already has cancellation stripped by the caller; deriving from it keeps the
		// whole teardown inside the caller's budget instead of five seconds per plugin.
		if p.lifecycleStarted() {
			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := p.client.call(stopCtx, "plugin.stop", map[string]any{"reason": reason}, &struct{}{}, nil)
			cancel()
			result = errors.Join(result, err)
		}
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		result = errors.Join(result, p.client.close(closeCtx))
		cancel()
	}
	for _, directory := range temporary {
		result = errors.Join(result, os.RemoveAll(directory))
	}
	return result
}

type pluginStep struct {
	plugin      *runningPlugin
	declaration stepDeclaration
	name        string
	raw         map[string]any
}

func (s *pluginStep) Validate(ctx context.Context, request step.Request) error {
	// Validation precedes the executor's session, so it is checked again when the step runs.
	params, _ := s.params(request)
	if params == nil {
		params = map[string]any{"type": s.name, "with": s.raw, "context": stepContext(request, s.plugin.protocol)}
	}
	if s.plugin.protocol != ProtocolV1 {
		request.PublishPluginEvent = nil
		return s.plugin.client.callWithOptions(ctx, "step.validate", params, &struct{}{}, callOptions{host: s.hostCallbacks(request)})
	}
	return s.plugin.client.call(ctx, "step.validate", params, &struct{}{}, nil)
}
func (s *pluginStep) Run(ctx context.Context, request step.Request) (_ step.Result, err error) {
	if err := s.plugin.start(ctx); err != nil {
		return step.Result{}, err
	}
	if s.plugin.protocol != ProtocolV1 && s.declaration.Service {
		return s.runService(ctx, request)
	}
	var result step.Result
	params, err := s.params(request)
	if err != nil {
		return step.Result{}, err
	}
	if s.plugin.protocol != ProtocolV1 {
		options := callOptions{event: streamEvents(request.Stdout, request.Stderr, nil), host: s.hostCallbacks(request)}
		if slices.Contains(s.declaration.HostCallbacks, hostTerminalAcquire) {
			terminal := &stepTerminal{client: s.plugin.client, id: s.plugin.client.nextID(), request: request}
			options.id = terminal.id
			options.host = terminal.callbacks(options.host)
			defer func() { err = errors.Join(err, terminal.release()) }()
		}
		err = s.plugin.client.callWithOptions(ctx, "step.run", params, &result, options)
		if err != nil {
			return failedResult(err), err
		}
		return runtimeResult(result), nil
	}
	err = s.plugin.client.call(ctx, "step.run", params, &result, streamEvents(request.Stdout, request.Stderr, nil))
	return runtimeResult(result), err
}

// failedResult recovers the result a v4 plugin attached to a step's failure.
func failedResult(err error) step.Result {
	var remote *remoteError
	var result step.Result
	if errors.As(err, &remote) && len(remote.result) != 0 && decodeNumber(remote.result, &result) == nil {
		return runtimeResult(result)
	}
	return step.Result{}
}

// runtimeResult turns the numbers a plugin returned into the ones workflow state carries. The
// result is decoded with UseNumber so no integer rounds through float64, and json.Number itself
// would compare as a string in conditions.
func runtimeResult(result step.Result) step.Result {
	if result.Outputs != nil {
		result.Outputs, _ = workflow.RuntimeValue(result.Outputs).(map[string]any)
	}
	if result.Variables != nil {
		result.Variables, _ = workflow.RuntimeValue(result.Variables).(map[string]any)
	}
	return result
}

type serviceOptionsResult struct {
	Kind      string `json:"kind"`
	KeepAlive bool   `json:"keep_alive"`
	FailFast  bool   `json:"fail_fast"`
	ExitOnEnd bool   `json:"exit_on_end"`
}

type serviceStartup struct {
	result step.Result
	err    error
}

func (s *pluginStep) runService(ctx context.Context, request step.Request) (step.Result, error) {
	if request.Services == nil {
		return step.Result{}, fmt.Errorf("plugin service %q requires the workflow service supervisor", s.name)
	}
	var service serviceOptionsResult
	params := map[string]any{"type": s.name, "with": s.raw, "context": stepContext(request, ProtocolV2)}
	if err := s.plugin.client.call(ctx, "step.service", params, &service, nil); err != nil {
		return step.Result{}, err
	}
	if strings.TrimSpace(service.Kind) == "" {
		return step.Result{}, fmt.Errorf("plugin service %q returned an empty kind", s.name)
	}
	frozen := freezeStepRequest(request)
	params["context"] = stepContext(frozen, ProtocolV2)
	startup := make(chan serviceStartup, 1)
	if err := request.Services.StartService(request.StepID, service.Kind, step.ServiceOptions{KeepAlive: service.KeepAlive, FailFast: service.FailFast, ExitOnEnd: service.ExitOnEnd}, func(serviceCtx context.Context) error {
		callCtx, cancel := context.WithCancel(serviceCtx)
		defer cancel()
		var ready atomic.Bool
		var readyEvents atomic.Uint32
		protocolFailure := make(chan error, 1)
		var startupOnce sync.Once
		reportStartup := func(value serviceStartup) { startupOnce.Do(func() { startup <- value }) }
		events := streamEvents(request.Stdout, request.Stderr, nil)
		event := func(frame eventFrame) error {
			if frame.Event != "ready" {
				return events(frame)
			}
			if readyEvents.Add(1) != 1 {
				failure := fmt.Errorf("plugin service %q sent more than one readiness event", s.name)
				select {
				case protocolFailure <- failure:
				default:
				}
				cancel()
				return nil
			}
			var result step.Result
			if len(frame.Result) == 0 || decodeNumber(frame.Result, &result) != nil {
				reportStartup(serviceStartup{err: fmt.Errorf("plugin service %q sent malformed readiness result", s.name)})
				cancel()
				return nil
			}
			ready.Store(true)
			reportStartup(serviceStartup{result: runtimeResult(result)})
			return nil
		}
		var final step.Result
		err := s.plugin.client.callWithOptions(callCtx, "step.run", params, &final, callOptions{event: event, host: s.hostCallbacks(frozen), drainCancel: 10 * time.Second})
		select {
		case failure := <-protocolFailure:
			err = errors.Join(failure, err)
		default:
		}
		if !ready.Load() {
			if err == nil {
				err = fmt.Errorf("plugin service %q exited before readiness", s.name)
			}
			reportStartup(serviceStartup{err: err})
			return errors.Join(step.ErrServiceAborted, err)
		}
		return err
	}); err != nil {
		return step.Result{}, err
	}
	select {
	case started := <-startup:
		return started.result, started.err
	default:
	}
	select {
	case started := <-startup:
		return started.result, started.err
	case <-ctx.Done():
		select {
		case started := <-startup:
			return started.result, started.err
		default:
			return step.Result{}, ctx.Err()
		}
	}
}

func decodeNumber(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(target)
}

// params builds a step request, naming the executor session the step runs in when it declared
// executor access.
func (s *pluginStep) params(request step.Request) (map[string]any, error) {
	context := stepContext(request, s.plugin.protocol)
	if s.declaration.Executor && request.InsideExecutor {
		session, err := s.executorSession(request.Executor)
		if err != nil {
			return nil, err
		}
		context["executor_session"] = session
	}
	return map[string]any{"type": s.name, "with": s.raw, "context": context}, nil
}

// executorSession resolves the session an executor-aware step runs in. The step reaches it inside
// its own plugin, where the session is a native object; a session from another executor would be
// an id the plugin cannot resolve, so that is refused rather than run on the host instead.
func (s *pluginStep) executorSession(target process.Executor) (string, error) {
	var session *pluginSession
	switch target := target.(type) {
	case *pluginSession:
		session = target
	case *fileSystemPluginSession:
		session = target.pluginSession
	}
	if session == nil || session.plugin != s.plugin {
		return "", fmt.Errorf("step type %q runs only inside executors of plugin %q", s.name, s.plugin.namespace)
	}
	return session.id, nil
}

// executorPluginStep is a step whose plugin declared that it runs inside its own executors.
type executorPluginStep struct{ *pluginStep }

func (*executorPluginStep) ExecutorAware() {}

type cleaningExecutorPluginStep struct{ *cleaningPluginStep }

func (*cleaningExecutorPluginStep) ExecutorAware() {}

type cleaningPluginStep struct{ *pluginStep }

func (s *cleaningPluginStep) Cleanup(ctx context.Context, result step.Result) error {
	wireResult := map[string]any{"outputs": result.Outputs, "variables": result.Variables}
	return s.plugin.client.call(ctx, "step.cleanup", map[string]any{"type": s.name, "with": s.raw, "result": wireResult}, &struct{}{}, nil)
}

func stepContext(r step.Request, protocol string) map[string]any {
	result := map[string]any{"step_id": r.StepID, "workflow_name": r.WorkflowName, "workflow_dir": r.WorkflowDir, "run_dir": r.RunDir, "vars": r.Vars, "inputs": r.Inputs, "env": r.Env, "steps": r.Steps, "dependencies": r.Dependencies, "attempt": r.Attempt, "max_attempts": r.MaxAttempts, "operation_id": r.OperationID}
	if protocol != ProtocolV1 {
		result["workflow_source"] = r.WorkflowSource
		result["workflow_dir_borrowed"] = r.WorkflowDirBorrowed
		result["workflow_timezone"] = r.WorkflowTimezone
		result["environment_loaders"] = r.EnvironmentLoaders
		result["local_value_dir"] = r.LocalValueDir
		result["global_value_dir"] = r.GlobalValueDir
		result["preset_vars"] = r.PresetVars
		result["bindings"] = r.Bindings
		result["providers"] = r.Providers.Values
		result["helpers"] = r.Helpers.Names()
		if supportsV4(protocol) {
			result["interactive"] = r.Interactive
		}
		if r.PreviousAttempt != nil {
			result["previous_attempt"] = map[string]any{"outputs": r.PreviousAttempt.Outputs, "variables": r.PreviousAttempt.Variables}
		}
	}
	return result
}

func freezeStepRequest(request step.Request) step.Request {
	request.EnvironmentLoaders = slices.Clone(request.EnvironmentLoaders)
	request.Vars = workflow.CloneMap(request.Vars)
	request.PresetVars = workflow.CloneMap(request.PresetVars)
	request.Inputs = workflow.CloneMap(request.Inputs)
	request.Env = maps.Clone(request.Env)
	request.Steps = workflow.CloneMap(request.Steps)
	request.Dependencies = workflow.CloneDependencies(request.Dependencies)
	request.Bindings = workflow.CloneMap(request.Bindings)
	request.Providers = request.Providers.Clone()
	request.Helpers = request.Helpers.Clone()
	if request.PreviousAttempt != nil {
		request.PreviousAttempt = &step.Result{Outputs: workflow.CloneMap(request.PreviousAttempt.Outputs), Variables: workflow.CloneMap(request.PreviousAttempt.Variables)}
	}
	if renderer, ok := request.TemplateRenderer.(step.DataTemplateRenderer); ok {
		request.TemplateRenderer = renderer.Snapshot()
	}
	return request
}

func (s *pluginStep) hostCallbacks(request step.Request) hostCall {
	allowed := make(map[string]bool, len(s.declaration.HostCallbacks))
	for _, method := range s.declaration.HostCallbacks {
		allowed[method] = true
	}
	// Rendering runs the workflow function map, so host.template.render would otherwise reach
	// secret as well and make the declared-callback list meaningless as a boundary: a plugin
	// that asked only to render templates could read every secret the run can resolve. A step
	// that declared host.function.call may already resolve secrets directly and keeps the
	// unrestricted renderer; every other step renders through one whose secret helper fails.
	// The variant is built once per step run because it clones the compiled template set.
	renderer := sync.OnceValue(func() step.DataTemplateRenderer {
		data, ok := request.TemplateRenderer.(step.DataTemplateRenderer)
		if !ok {
			return nil
		}
		if allowed["host.function.call"] {
			return data
		}
		return data.WithoutSecrets()
	})
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if !allowed[method] {
			return nil, fmt.Errorf("plugin step %q did not declare host callback %q", s.name, method)
		}
		switch method {
		case hostEventEmit:
			return s.emitEvent(ctx, request, raw)
		case "host.template.validate":
			var params struct {
				ParentID string `json:"parent_id"`
				Content  string `json:"content"`
			}
			if err := decodeFrame(raw, &params); err != nil {
				return nil, fmt.Errorf("decoding template validation request: %w", err)
			}
			if request.TemplateRenderer == nil {
				return nil, fmt.Errorf("template renderer is unavailable")
			}
			if err := request.TemplateRenderer.ValidateContent(params.Content); err != nil {
				return nil, err
			}
			return struct{}{}, nil
		case "host.template.render":
			var params struct {
				ParentID string         `json:"parent_id"`
				Content  string         `json:"content"`
				Extra    map[string]any `json:"extra,omitempty"`
			}
			if err := decodeFrame(raw, &params); err != nil {
				return nil, fmt.Errorf("decoding template render request: %w", err)
			}
			data := renderer()
			if data == nil {
				return nil, fmt.Errorf("data template renderer is unavailable")
			}
			value, err := data.RenderContentWith(params.Content, params.Extra)
			if err != nil {
				return nil, err
			}
			return map[string]any{"value": value}, nil
		case "host.function.call":
			var params struct {
				ParentID string `json:"parent_id"`
				Name     string `json:"name"`
				Args     []any  `json:"args"`
			}
			if err := decodeFrame(raw, &params); err != nil {
				return nil, fmt.Errorf("decoding function call: %w", err)
			}
			if params.Name == "secret" {
				if len(params.Args) != 1 {
					return nil, fmt.Errorf("secret requires one string argument")
				}
				reference, ok := params.Args[0].(string)
				if !ok {
					return nil, fmt.Errorf("secret requires one string argument")
				}
				value, err := request.ResolveSecret(reference)
				if err != nil {
					return nil, err
				}
				return map[string]any{"value": value}, nil
			}
			call := request.Helpers[params.Name]
			if call == nil {
				return nil, fmt.Errorf("workflow helper %q is unavailable", params.Name)
			}
			value, err := call(ctx, params.Args)
			if err != nil {
				return nil, err
			}
			return map[string]any{"value": value}, nil
		default:
			return nil, fmt.Errorf("unsupported host callback %q", method)
		}
	}
}
func streamEvents(stdout, stderr io.Writer, started func()) func(eventFrame) error {
	return func(event eventFrame) error {
		switch event.Event {
		case "stdout":
			return writeStreamEvent("stdout", stdout, event.decoded)
		case "stderr":
			return writeStreamEvent("stderr", stderr, event.decoded)
		case "started":
			if started != nil {
				started()
			}
		}
		return nil
	}
}

// writeStreamEvent forwards one decoded stream chunk to the writer that owns that stream. A nil
// writer means the caller is not collecting that stream, which discards the chunk rather than
// diverting it onto the other stream.
func writeStreamEvent(name string, writer io.Writer, data []byte) error {
	if writer == nil {
		return nil
	}
	written, err := writer.Write(data)
	if err != nil {
		return fmt.Errorf("writing plugin %s: %w", name, err)
	}
	if written != len(data) {
		return fmt.Errorf("writing plugin %s: %w", name, io.ErrShortWrite)
	}
	return nil
}

type pluginExecutor struct {
	plugin      *runningPlugin
	name        string
	raw         map[string]any
	declaration executorDeclaration
}

// SupportsFileSystem reports whether the plugin declared the executor.fs.* methods, which the
// engine requires before it lets file steps into the executor's scope.
func (p *pluginExecutor) SupportsFileSystem() bool { return p.declaration.FileSystem }

// ValidateStep rejects file inspection up front: the executor.fs.* methods cannot express it,
// so the step would otherwise fail only after earlier steps had run.
func (p *pluginExecutor) ValidateStep(stepType string, raw map[string]any) error {
	if stepType == "file" && (raw["operation"] == "checksum" || raw["operation"] == "type") {
		return fmt.Errorf("file operation %q is not supported by plugin executors", raw["operation"])
	}
	return nil
}

func (p *pluginExecutor) Validate(ctx context.Context, r executor.Request) error {
	return p.plugin.client.call(ctx, "executor.validate", map[string]any{"type": p.name, "with": p.raw, "context": executorContext(r, p.plugin.protocol)}, &struct{}{}, nil)
}
func (p *pluginExecutor) Open(ctx context.Context, r executor.Request) (executor.Session, error) {
	if err := p.plugin.start(ctx); err != nil {
		return nil, err
	}
	var result struct {
		Session string `json:"session"`
		// CancelStopsProcess (v4) lets one session refine its executor's declaration, for an
		// executor whose answer depends on its configuration.
		CancelStopsProcess *bool `json:"cancel_stops_process"`
	}
	// Opening can take a while, such as building an environment, and its progress belongs on
	// the workflow's output.
	if err := p.plugin.client.call(ctx, "executor.open", map[string]any{"type": p.name, "with": p.raw, "context": executorContext(r, p.plugin.protocol)}, &result, streamEvents(r.Stdout, r.Stderr, nil)); err != nil {
		return nil, err
	}
	if result.Session == "" {
		return nil, fmt.Errorf("plugin returned an empty executor session")
	}
	session := &pluginSession{plugin: p.plugin, id: result.Session, declaration: p.declaration}
	if result.CancelStopsProcess != nil {
		session.declaration.CancelStopsProcess = *result.CancelStopsProcess
	}
	if p.declaration.FileSystem {
		return &fileSystemPluginSession{pluginSession: session}, nil
	}
	return session, nil
}
func executorContext(r executor.Request, protocol string) map[string]any {
	context := map[string]any{"workflow_name": r.WorkflowName, "run_dir": r.RunDir, "env": r.Env}
	if supportsV4(protocol) {
		context["workflow_dir"] = r.WorkflowDir
	}
	return context
}

type pluginSession struct {
	plugin      *runningPlugin
	id          string
	declaration executorDeclaration
}

func (s *pluginSession) CancelStopsProcess() bool { return s.declaration.CancelStopsProcess }
func (s *pluginSession) Close(ctx context.Context) error {
	return s.plugin.client.call(ctx, "executor.close", map[string]any{"session": s.id}, &struct{}{}, nil)
}

var _ executor.Provider = (*pluginExecutor)(nil)
var _ executor.StepValidator = (*pluginExecutor)(nil)
var _ process.CancelPolicy = (*pluginSession)(nil)

func cloneWith(value map[string]any) (map[string]any, error) {
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encoding plugin start parameters: %w", err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decoding plugin start parameters: %w", err)
	}
	return result, nil
}

func (m *Manager) requireDeclaration(ctx context.Context, namespace string) error {
	m.mu.Lock()
	attached := m.attached[namespace]
	m.mu.Unlock()
	if attached {
		return nil
	}
	if _, exists := workflow.ResolvedPluginsFromContext(ctx)[namespace]; !exists {
		return fmt.Errorf("plugin %q must be declared in plugins.%s", namespace, namespace)
	}
	return nil
}

// fileSystemPluginSession is a session whose plugin declared filesystem access. It is a type of
// its own because executor.FileSystemFor detects the capability by interface, and a session
// that only failed every call would still be mistaken for one that has a filesystem.
type fileSystemPluginSession struct{ *pluginSession }

// maxFileFrameData bounds the file bytes one frame carries once base64-encoded, leaving room
// for the rest of the frame.
const maxFileFrameData = (maxFrameSize - 64<<10) / 4 * 3

type fileInfoResult struct {
	Size    int64  `json:"size"`
	Mode    uint32 `json:"mode"`
	ModTime string `json:"mod_time"`
}

func (s *fileSystemPluginSession) Stat(ctx context.Context, path string) (executor.FileInfo, error) {
	var result fileInfoResult
	if err := s.plugin.client.call(ctx, "executor.fs.stat", map[string]any{"session": s.id, "path": path}, &result, nil); err != nil {
		return executor.FileInfo{}, err
	}
	info := executor.FileInfo{Size: result.Size, Mode: fs.FileMode(result.Mode)}
	if result.ModTime != "" {
		modified, err := time.Parse(time.RFC3339Nano, result.ModTime)
		if err != nil {
			return executor.FileInfo{}, fmt.Errorf("plugin returned an invalid modification time for %s: %w", path, err)
		}
		info.ModTime = modified
	}
	return info, nil
}

func (s *fileSystemPluginSession) ReadFile(ctx context.Context, path string, maximum int64) ([]byte, error) {
	var result struct {
		Data string `json:"data"`
	}
	if err := s.plugin.client.call(ctx, "executor.fs.read", map[string]any{"session": s.id, "path": path, "maximum": maximum}, &result, nil); err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		return nil, fmt.Errorf("plugin returned malformed contents for %s: %w", path, err)
	}
	// The bound is the caller's protection against an oversized file, so it holds even when
	// the plugin ignored it.
	if maximum > 0 && maximum < math.MaxInt64 && int64(len(data)) > maximum+1 {
		data = data[:maximum+1]
	}
	return data, nil
}

func (s *fileSystemPluginSession) WriteFile(ctx context.Context, path string, data []byte, options executor.WriteOptions) error {
	if len(data) > maxFileFrameData {
		return fmt.Errorf("writing %s: %d bytes exceed the %d a plugin executor accepts in one write", path, len(data), maxFileFrameData)
	}
	params := map[string]any{"session": s.id, "path": path, "data": base64.StdEncoding.EncodeToString(data), "mode": uint32(options.Mode), "replace": options.Replace}
	return s.plugin.client.call(ctx, "executor.fs.write", params, &struct{}{}, nil)
}

func (s *fileSystemPluginSession) MkdirAll(ctx context.Context, path string, mode fs.FileMode) error {
	return s.plugin.client.call(ctx, "executor.fs.mkdir", map[string]any{"session": s.id, "path": path, "mode": uint32(mode)}, &struct{}{}, nil)
}

var _ executor.FileSystem = (*fileSystemPluginSession)(nil)
