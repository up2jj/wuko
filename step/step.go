package step

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/up2jj/wuko/helper"
	"github.com/up2jj/wuko/internal/yamlstrict"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/provider"
	"github.com/up2jj/wuko/useroutput"
	"github.com/up2jj/wuko/workflow"
	"go.yaml.in/yaml/v3"
)

// TemplateRenderer validates and renders text with the current workflow or action template set
// and execution data. Steps that consume external template content should use this interface
// rather than constructing an independent renderer, so named templates and strict missing-key
// behavior remain consistent with ordinary step configuration.
type TemplateRenderer interface {
	Validate(string) error
	Render(string) (string, error)
	// ValidateContent and RenderContent handle one-off external content such as a file body.
	// They behave like Validate and Render but do not retain the compiled template, which is
	// cached by its whole text for the length of the run.
	ValidateContent(string) error
	RenderContent(string) (string, error)
}

// DataTemplateRenderer extends TemplateRenderer for long-lived steps that add request-local
// roots while retaining the workflow's named templates and helper functions. Snapshot freezes
// the workflow data before the step starts serving concurrent requests.
type DataTemplateRenderer interface {
	TemplateRenderer
	RenderWith(string, map[string]any) (string, error)
	RenderContentWith(string, map[string]any) (string, error)
	Snapshot() DataTemplateRenderer
	// WithoutSecrets returns an equivalent renderer whose secret helper always fails. A step
	// that renders content supplied by a less-trusted caller -- a plugin that did not declare
	// the callback granting secret access -- must render through it, because every template
	// function including secret is reachable from any content that caller submits.
	WithoutSecrets() DataTemplateRenderer
}

type Request struct {
	Logger logging.Logger
	// UI delivers explicit messages in the reporting stream's order.
	UI func(useroutput.Message)
	// Redact masks known workflow secrets before writing to an external log.
	Redact       func(string) string
	StepID       string
	WorkflowName string
	// WorkflowSource is the stable logical source of the workflow or action definition.
	WorkflowSource string
	WorkflowDir    string
	// WorkflowDirBorrowed reports that WorkflowDir belongs to a calling workflow rather than to
	// the definition running this step: a remote action loaded as a plain YAML manifest carries
	// no files of its own. Steps that read the package tree must refuse such a request instead
	// of reading the caller's files.
	WorkflowDirBorrowed bool
	WorkflowTimezone    string
	RunDir              string
	EnvironmentLoaders  []string
	LocalValueDir       string
	GlobalValueDir      string
	Vars                map[string]any
	// PresetVars holds the variables supplied before the run began -- the workflow's
	// own vars: block plus invocation --var overrides. Unlike Vars it never grows as
	// steps write variables, so a step can tell a pinned value from one it produced.
	PresetVars map[string]any
	Inputs     map[string]any
	Env        map[string]string
	Checks     []CheckFinding
	Steps      map[string]any
	// Dependencies contains outputs from direct prerequisite workflows keyed by alias.
	Dependencies map[string]map[string]any
	// Providers contains registered execution-provider schemas and active read-only values.
	Providers provider.Set
	// Bindings contains active lifecycle and workflow-control roots such as batch, error, finally, foreach, and matrix.
	Bindings    map[string]any
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Interactive bool
	// Prompts carries invocation-wide prompt answers such as --yes and --defaults.
	Prompts     PromptAnswers
	Attempt     int
	MaxAttempts int
	OperationID string
	// TemplateRenderer is bound to the current workflow or action state. It is nil only when a
	// runner is invoked directly instead of through the engine.
	TemplateRenderer TemplateRenderer
	// Executor runs process-backed work. A nil executor means local execution.
	Executor process.Executor
	// ElevatedExecutor runs explicitly elevated host work. ElevationAllowed records trusted
	// local provenance; InsideExecutor prevents host elevation from escaping an executor scope.
	ElevatedExecutor process.Executor
	ElevationAllowed bool
	InsideExecutor   bool
	// Services registers ready, lifecycle-managed background work in the nearest workflow or
	// executor scope. It is nil when a runner is invoked outside the engine.
	Services ServiceLauncher
	// PublishPluginEvent sends an event to the current workflow's active observers.
	PublishPluginEvent func(context.Context, PluginEvent) error
	// Workflows invokes another discovered workflow through the host that owns this engine.
	// It is nil when a runner is invoked directly, and the engine populates it only for
	// runners that implement WorkflowAware. A host that supports no workflow calls still
	// supplies a binding, whose calls report that invocation is unavailable.
	Workflows WorkflowRunner
	// InlineWorkflows validates and executes isolated step sequences against the workflow state
	// captured for this request. It is populated only for runners implementing InlineWorkflowAware.
	InlineWorkflows InlineWorkflowRunner
	// PreviousAttempt is the most recent failed attempt that produced a complete result.
	// It is nil on the first attempt and remains immutable for the duration of Run.
	PreviousAttempt *Result
	// Secret resolves provider references through the current workflow occurrence. Provider
	// session variables remain private and are never added to Env.
	Secret func(string) (string, error)
	// Helpers contains plugin functions scoped to the current workflow.
	Helpers helper.Set
	// HelperContext cancels helper RPCs with the current operation.
	HelperContext context.Context
	// ReplaceProcess asks the host to replace the Wuko process with a resolved program once
	// the run has finished. The engine populates it only for a ProcessReplacer step that is
	// the final step of a directly invoked root workflow; nil means replacement is unavailable.
	ReplaceProcess func(process.Replacement) error
}

// WorkflowCall identifies one blocking child-workflow invocation. Vars contains only values
// explicitly supplied by the calling step; mutable parent state is deliberately not inherited.
type WorkflowCall struct {
	Workflow string
	Target   string
	Vars     map[string]any
	// DeferredVars names variables the caller supplies whose values depend on runtime
	// expressions. Validation receives the names without values so a child that reads a
	// variable it does not itself declare still validates, rather than reporting it unknown.
	// A run supplies every value in Vars and leaves this empty.
	DeferredVars []string
}

// WorkflowRunner is the deliberately small host capability consumed by workflow-invoking steps.
// Validation resolves static references without executing them; Run blocks until the child and
// all of its lifecycle work have completed.
type WorkflowRunner interface {
	ValidateWorkflow(context.Context, WorkflowCall) error
	RunWorkflow(context.Context, WorkflowCall) (map[string]any, error)
}

// InlineWorkflowCall describes one isolated callback owned by a long-lived step. Bindings add
// callback-local template and expression roots, while declared outputs form the only data that
// crosses back to the caller.
type InlineWorkflowCall struct {
	Name     string
	Steps    []workflow.Step
	Finally  []workflow.Step
	Outputs  map[string]string
	Bindings map[string]any
}

// InlineWorkflowRunner is the engine capability consumed by steps that run embedded callbacks.
// Every call starts from the immutable state visible when the owning step began.
type InlineWorkflowRunner interface {
	ValidateInlineWorkflow(context.Context, InlineWorkflowCall) error
	RunInlineWorkflow(context.Context, InlineWorkflowCall) (map[string]any, error)
}

// ResolveSecret resolves a secret or reports missing engine wiring.
func (request Request) ResolveSecret(reference string) (string, error) {
	if request.Secret == nil {
		return "", fmt.Errorf("secret resolver is unavailable")
	}
	return request.Secret(reference)
}

// ServiceOptions controls how a managed service affects its owning scope.
type ServiceOptions struct {
	// KeepAlive keeps the scope open after its foreground steps have completed.
	KeepAlive bool
	// FailFast cancels foreground and sibling work as soon as the service fails.
	FailFast bool
	// ExitOnEnd ends the scope successfully when the service exits successfully.
	ExitOnEnd bool
}

// ErrServiceAborted reports that a managed service never took ownership of its scope: it
// failed, or was abandoned, before the step that owns it returned. The step reports that
// failure as its own result, so a scope must treat such a job as neither a service that
// failed while running nor one that ran to completion.
var ErrServiceAborted = errors.New("service aborted before it started")

// ServiceLauncher is the deliberately small engine capability used by steps that become ready
// before their underlying work exits. The function must stop all of its own children before it
// returns.
type ServiceLauncher interface {
	StartService(id, kind string, options ServiceOptions, run func(context.Context) error) error
}

// WorkflowValue is the shared, statically typed workflow root exposed to Expr evaluators.
type WorkflowValue struct {
	Name     string `expr:"name"`
	Dir      string `expr:"dir"`
	Timezone string `expr:"timezone"`
}

// RunValue is the shared run metadata exposed to Expr evaluators.
type RunValue struct {
	Dir                string   `expr:"dir"`
	EnvironmentLoaders []string `expr:"environment_loaders"`
	OS                 string   `expr:"os"`
	Arch               string   `expr:"arch"`
	// Interactive reports whether prompts can read from a terminal at this point of the run.
	Interactive bool `expr:"interactive"`
}

// RunValue returns the request's run metadata in evaluator form.
func (request Request) RunValue() RunValue {
	return RunValue{
		Dir:                request.RunDir,
		EnvironmentLoaders: slices.Clone(request.EnvironmentLoaders),
		OS:                 runtime.GOOS,
		Arch:               runtime.GOARCH,
		Interactive:        request.Interactive,
	}
}

// WorkflowValue returns the request's workflow metadata in evaluator form.
func (request Request) WorkflowValue() WorkflowValue {
	return WorkflowValue{Name: request.WorkflowName, Dir: request.WorkflowDir, Timezone: request.WorkflowTimezone}
}

// ExpressionEnvironment returns the common Expr roots for this request. Extra values add
// step-local roots such as item or current. Provider roots are inserted dynamically so adding a
// provider does not require changing every expression-bearing step.
func (request Request) ExpressionEnvironment(extra map[string]any) map[string]any {
	environment := map[string]any{
		"inputs": request.Inputs, "vars": request.Vars, "env": request.Env,
		"steps": request.Steps, "dependencies": request.Dependencies, "checks": CheckValues(request.Checks),
		"batch": map[string]any{}, "foreach": map[string]any{}, "matrix": map[string]any{},
		"observe": map[string]any{}, "finally": map[string]any{}, "error": map[string]any{},
		"workflow": request.WorkflowValue(), "run": request.RunValue(),
		"secret": request.ResolveSecret,
	}
	for name, value := range request.Bindings {
		environment[name] = value
	}
	// Providers is already a per-request clone made by the engine, and expression evaluation
	// never writes to its roots, so this hands over the same values every other root uses.
	// Cloning here would deep-copy the whole provider context on every expression evaluation,
	// which a choice step repeats six times per source item.
	for name, value := range request.Providers.Values {
		environment[name] = value
	}
	helperContext := request.HelperContext
	if helperContext == nil {
		helperContext = context.Background()
	}
	for name, function := range request.Helpers.Functions(helperContext) {
		environment[name] = function
	}
	for name, value := range extra {
		environment[name] = value
	}
	return environment
}

// ExpressionEnvironmentShape returns the statically typed standard roots used while compiling a
// step expression. Provider identifiers are admitted by expr.AllowUndefinedVariables and checked
// against provider schemas by the engine's reference validator.
func ExpressionEnvironmentShape(extra map[string]any) map[string]any {
	shape := map[string]any{
		"inputs": map[string]any{}, "vars": map[string]any{}, "env": map[string]string{},
		"steps": map[string]any{}, "dependencies": map[string]map[string]any{}, "checks": []map[string]string{},
		"batch": map[string]any{}, "foreach": map[string]any{}, "matrix": map[string]any{},
		"observe": map[string]any{}, "finally": map[string]any{}, "error": map[string]any{},
		"workflow": WorkflowValue{}, "run": RunValue{},
		"secret": func(string) (string, error) { return "", fmt.Errorf("secret resolver is unavailable") },
	}
	for name, value := range extra {
		shape[name] = value
	}
	return shape
}

// Result carries a step's outputs and the workflow variables it writes. Both are cloned
// before they reach workflow state, so a step may keep using the values it returned.
//
// Prefer the YAML/JSON shapes -- map[string]any, []any, and scalars -- for everything
// nested inside. Templates and expressions are written against those, and they are the
// shapes the cloner copies without reflection. A []map[string]any still works, but
// convert it: every other step does, and it keeps the hot path free of reflect.
type Result struct {
	// Checks publishes findings only when the owning step or group commits successfully.
	Checks    []CheckFinding
	Outputs   map[string]any
	Variables map[string]any
	// Sensitive lists values the step returned that the host must redact wherever it reports
	// workflow values, such as an entered password. It does not change workflow state.
	Sensitive []string
}

// Runner executes one step. Run must stop spawned work and return promptly when ctx is canceled;
// it must not continue producing output or external side effects after returning.
type Runner interface {
	Run(context.Context, Request) (Result, error)
}

// Cleaner is an optional runner lifecycle implemented by steps that create managed resources.
// Cleanup is called once for each successful Run, in reverse completion order, after the root
// workflow and its finally steps finish. Implementations must derive the resource to remove from
// result rather than mutable runner state because one runner may produce multiple results.
//
// The context is detached from the run's cancellation -- cleanup still runs after Ctrl-C -- but
// carries its values, so implementations must not treat it as cancellable and must not substitute
// context.Background(). It has no deadline of its own: bound the work per resource, because a
// shared budget across an unknown number of resources would starve the last ones into leaking.
type Cleaner interface {
	Cleanup(context.Context, Result) error
}

// Validator performs request-dependent validation without executing the step.
// Static configuration validation belongs in Builder.
type Validator interface {
	Validate(context.Context, Request) error
}

// ExecutorAware marks a runner that can execute through Request.Executor.
// Executor scopes reject runners without this capability rather than silently running them locally.
type ExecutorAware interface {
	ExecutorAware()
}

// ExecutorFileSystem marks an executor-aware runner that also requires the selected
// executor provider to expose its target filesystem.
type ExecutorFileSystem interface {
	ExecutorFileSystem()
}

// WorkflowAware marks a runner that invokes child workflows through Request.Workflows.
// The engine binds the host to a request only for runners that declare the need, so the
// overwhelming majority of steps - which never call a workflow - do not pay for the binding.
type WorkflowAware interface {
	WorkflowAware()
}

// ProcessReplacer marks a runner whose configuration may end the run by replacing the Wuko
// process. Validation restricts such a step to the final step of a directly invoked root
// workflow with nothing left to clean up, because nothing in Wuko runs after the replacement.
type ProcessReplacer interface {
	ReplacesProcess() bool
}

// InlineWorkflowAware asks the engine to bind isolated inline execution to this runner's request.
type InlineWorkflowAware interface {
	InlineWorkflowAware()
}

// ObservationError reports that a failed runner still produced a complete, usable observation.
// Control steps such as wait may evaluate the accompanying Result instead of failing immediately.
type ObservationError interface {
	error
	ObservationAvailable() bool
}

const (
	AttemptEnv     = "WUKO_STEP_ATTEMPT"
	MaxAttemptsEnv = "WUKO_STEP_MAX_ATTEMPTS"
	OperationIDEnv = "WUKO_STEP_OPERATION_ID"
)

// ApplyAttemptEnvironment adds reserved execution metadata after step-specific environment
// overlays have been applied.
func ApplyAttemptEnvironment(environment map[string]string, request Request) map[string]string {
	if environment == nil {
		environment = make(map[string]string, 3)
	}
	attempt := max(request.Attempt, 1)
	maximum := max(request.MaxAttempts, attempt)
	environment[AttemptEnv] = strconv.Itoa(attempt)
	environment[MaxAttemptsEnv] = strconv.Itoa(maximum)
	environment[OperationIDEnv] = request.OperationID
	return environment
}

// Builder strictly decodes and validates one step configuration.
type Builder func(raw map[string]any) (Runner, error)

// Resolver lazily resolves an otherwise unknown step type. Registries always prefer
// explicitly registered builders, which keeps built-in behavior authoritative.
type Resolver func(context.Context, string, map[string]any) (Runner, error)

// OutputKind describes the statically visible shape of a step result.
type OutputKind uint8

const (
	OutputUnknown OutputKind = iota
	OutputScalar
	OutputObject
	OutputArray
)

// OutputSchema describes a step's result recursively. Open objects allow keys
// not present in Fields; closed objects reject them during reference validation.
// Scalar values have no addressable child fields.
type OutputSchema struct {
	Kind   OutputKind
	Open   bool
	Fields map[string]OutputSchema
	Items  *OutputSchema
}

// Scalar declares a leaf output value.
func Scalar() OutputSchema { return OutputSchema{Kind: OutputScalar} }

// Array declares a list whose statically visible elements share one schema.
func Array(items OutputSchema) OutputSchema { return OutputSchema{Kind: OutputArray, Items: &items} }

// OpenObject declares an object whose keys are not known statically.
func OpenObject(fields ...map[string]OutputSchema) OutputSchema {
	return objectSchema(true, fields...)
}

// ClosedObject declares an object containing only the provided fields.
func ClosedObject(fields map[string]OutputSchema) OutputSchema {
	return objectSchema(false, fields)
}

// ClosedOutputs is a concise helper for steps returning scalar top-level keys.
func ClosedOutputs(names ...string) OutputSchema {
	fields := make(map[string]OutputSchema, len(names))
	for _, name := range names {
		fields[name] = Scalar()
	}
	return ClosedObject(fields)
}

func objectSchema(open bool, fieldSets ...map[string]OutputSchema) OutputSchema {
	fields := make(map[string]OutputSchema)
	for _, fieldSet := range fieldSets {
		for name, schema := range fieldSet {
			fields[name] = schema
		}
	}
	return OutputSchema{Kind: OutputObject, Open: open, Fields: fields}
}

// Registration keeps a builder and its output contract together.
type Registration struct {
	Builder Builder
	Outputs OutputSchema
	// Config opts a native step into host-owned typed bindings and describes its configuration.
	// Leave nil for plugins and registrations that own their configuration grammar.
	Config any
	// ConfigOutputs narrows Outputs for a step whose emitted keys depend on statically
	// visible configuration, such as a mode selected by the presence of one field. It is
	// consulted with that step's own raw configuration; Outputs stands for callers that
	// have none, and must remain the union of everything ConfigOutputs can return.
	ConfigOutputs func(raw map[string]any) OutputSchema
	// References reports what a configuration reads from workflow state, so validation can
	// reject a reference to an unknown step, variable or input before anything runs. Steps
	// whose fields are only ordinary templates need none; the engine checks those itself.
	References func(raw map[string]any) (References, error)
}

// LookupFrom reports a configuration's "from" field as a lookup, the common shape for steps
// that read one value out of workflow state.
func LookupFrom(raw map[string]any) (References, error) {
	from, _ := raw["from"].(string)
	return References{Lookups: []LookupReference{{Label: "from", Path: from}}}, nil
}

// ExpressionField reports a string field as an Expr source labelled with its field name.
func ExpressionField(raw map[string]any, field string) ExpressionReference {
	source, _ := raw[field].(string)
	return ExpressionReference{Label: field, Source: source}
}

// References lists the workflow state a step configuration reads outside its templates.
type References struct {
	// Lookups are dotted paths into the workflow state, such as "steps.fetch.body".
	Lookups []LookupReference
	// Expressions are Expr sources evaluated against the workflow state.
	Expressions []ExpressionReference
}

// LookupReference is one dotted state path and the field it was configured in.
type LookupReference struct {
	Label string
	Path  string
}

// ExpressionReference is one Expr source and the names the step binds around it, which are
// local to the expression rather than workflow state.
type ExpressionReference struct {
	Label  string
	Source string
	Locals []string
}

// OutputSchemaResolver resolves optional schemas for dynamically provided step
// types such as plugins. The bool is false when the provider has no schema,
// which deliberately leaves that step open for compatibility.
type OutputSchemaResolver func(context.Context, string) (OutputSchema, bool, error)

type Registry struct {
	definitions    map[string]Registration
	resolver       Resolver
	schemaResolver OutputSchemaResolver
}

type RegistryOption func(*Registry)

// WithResolver adds a context-aware fallback for unknown types.
func WithResolver(resolver Resolver) RegistryOption {
	return func(registry *Registry) { registry.resolver = resolver }
}

// WithOutputSchemaResolver adds schema lookup for dynamically provided steps.
func WithOutputSchemaResolver(resolver OutputSchemaResolver) RegistryOption {
	return func(registry *Registry) { registry.schemaResolver = resolver }
}

func NewRegistry(options ...RegistryOption) *Registry {
	registry := &Registry{definitions: make(map[string]Registration)}
	for _, option := range options {
		option(registry)
	}
	return registry
}

// SetResolver replaces the unknown-type fallback.
func (r *Registry) SetResolver(resolver Resolver) { r.resolver = resolver }

// SetOutputSchemaResolver replaces the dynamic output-schema resolver.
func (r *Registry) SetOutputSchemaResolver(resolver OutputSchemaResolver) {
	r.schemaResolver = resolver
}

// Register is the compatibility shorthand for a step with an open output
// object. Existing external steps therefore remain valid until they opt into a
// stricter contract.
func (r *Registry) Register(name string, builder Builder) error {
	return r.RegisterDefinition(name, Registration{Builder: builder, Outputs: OpenObject()})
}

// Names returns the statically registered step types in sorted order. Types a resolver
// supplies on demand, such as plugin steps, are not included.
func (r *Registry) Names() []string {
	return slices.Sorted(maps.Keys(r.definitions))
}

// RegisterDefinition registers a builder and its co-located output contract.
func (r *Registry) RegisterDefinition(name string, definition Registration) error {
	if name == "" || definition.Builder == nil {
		return fmt.Errorf("step registration requires a name and builder")
	}
	if _, exists := r.definitions[name]; exists {
		return fmt.Errorf("step type %q is already registered", name)
	}
	if definition.Outputs.Kind == OutputUnknown {
		definition.Outputs = OpenObject()
	}
	r.definitions[name] = definition
	return nil
}

// OutputSchema returns the registered or dynamically resolved output contract.
// Unknown and schema-less dynamic steps return an open object.
func (r *Registry) OutputSchema(ctx context.Context, name string) (OutputSchema, error) {
	if r == nil {
		return OpenObject(), nil
	}
	if definition, ok := r.definitions[name]; ok {
		return definition.Outputs, nil
	}
	if r.schemaResolver != nil {
		schema, found, err := r.schemaResolver(ctx, name)
		if err != nil {
			return OutputSchema{}, err
		}
		if found {
			return schema, nil
		}
	}
	return OpenObject(), nil
}

// OutputSchemaForConfig returns the contract for one step's own configuration. A step that
// emits different keys per mode narrows its declared contract here, so reference validation
// rejects an output the step provably never produces for that configuration.
func (r *Registry) OutputSchemaForConfig(ctx context.Context, name string, raw map[string]any) (OutputSchema, error) {
	if r != nil {
		if definition, ok := r.definitions[name]; ok && definition.ConfigOutputs != nil {
			return definition.ConfigOutputs(raw), nil
		}
	}
	return r.OutputSchema(ctx, name)
}

// References reports what one registered step's configuration reads from workflow state. The
// bool is false for a step that declares nothing beyond its templates.
func (r *Registry) References(name string, raw map[string]any) (References, bool, error) {
	if r == nil {
		return References{}, false, nil
	}
	definition, ok := r.definitions[name]
	if !ok || definition.References == nil {
		return References{}, false, nil
	}
	references, err := definition.References(raw)
	return references, true, err
}

// Definitions returns a copy for contract tests and documentation tooling.
func (r *Registry) Definitions() map[string]Registration {
	definitions := make(map[string]Registration, len(r.definitions))
	for name, definition := range r.definitions {
		definitions[name] = definition
	}
	return definitions
}

// ConfigShape returns the configuration of a step that accepts host-owned bindings.
func (r *Registry) ConfigShape(name string) any {
	if r == nil {
		return nil
	}
	return r.definitions[name].Config
}

// Len reports the number of explicitly registered step definitions.
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.definitions)
}

// ValidateOutputKeys checks that a produced result conforms to a declared
// closed schema. It is intentionally small so registration contract tests can
// execute runners without duplicating expected key maps elsewhere.
func ValidateOutputKeys(schema OutputSchema, outputs map[string]any) error {
	return validateOutputValue(schema, outputs, "outputs")
}

func validateOutputValue(schema OutputSchema, value any, path string) error {
	if schema.Kind == OutputUnknown || schema.Open {
		return nil
	}
	if schema.Kind == OutputScalar {
		return nil
	}
	if schema.Kind == OutputArray {
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", path)
		}
		if schema.Items == nil {
			return nil
		}
		for index, item := range items {
			if err := validateOutputValue(*schema.Items, item, fmt.Sprintf("%s[%d]", path, index)); err != nil {
				return err
			}
		}
		return nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object", path)
	}
	for name, childValue := range object {
		child, exists := schema.Fields[name]
		if !exists {
			return fmt.Errorf("%s contains undeclared output %q", path, name)
		}
		if err := validateOutputValue(child, childValue, path+"."+name); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) Build(name string, raw map[string]any) (Runner, error) {
	return r.BuildContext(context.Background(), name, raw)
}

// BuildContext builds a registered step or delegates an unknown type to the resolver.
func (r *Registry) BuildContext(ctx context.Context, name string, raw map[string]any) (Runner, error) {
	if r == nil {
		return nil, fmt.Errorf("unknown step type %q", name)
	}
	definition, ok := r.definitions[name]
	if !ok && name == "syslog" {
		return nil, fmt.Errorf("step syslog was removed; use type log and logging.handlers with type syslog")
	}
	if !ok {
		if r.resolver != nil {
			return r.resolver(ctx, name, raw)
		}
		return nil, fmt.Errorf("unknown step type %q", name)
	}
	runner, err := definition.Builder(raw)
	if err != nil {
		return nil, fmt.Errorf("decoding %s step: %w", name, err)
	}
	return runner, nil
}

// DecodeConfig converts an untyped YAML mapping into a strict typed step configuration.
func DecodeConfig(raw map[string]any, target any) error {
	if !knownValue(raw) {
		raw = validationValues(raw, reflect.TypeOf(target)).(map[string]any)
	}
	return yamlstrict.Convert(Encodable(raw), target)
}

// yamlFloat keeps a float looking like one across the encode/decode round trip
// DecodeConfig uses. yaml.v3 writes a whole float64 as "45", which decodes back as
// an int, so a configured 45.0 reached the step as an integer and an edit of a TOML
// float silently changed the value's type.
type yamlFloat float64

func (value yamlFloat) MarshalYAML() (any, error) {
	number := float64(value)
	var text string
	switch {
	case math.IsNaN(number):
		text = ".nan"
	case math.IsInf(number, 1):
		text = ".inf"
	case math.IsInf(number, -1):
		text = "-.inf"
	default:
		text = strconv.FormatFloat(number, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: text}, nil
}

// yamlText keeps a multi-line string decodable across the same round trip.
// yaml.v3 writes a string whose first line begins with whitespace as a literal
// block scalar carrying an explicit indentation indicator, and then cannot parse
// its own output — so a step argument holding indented captured output failed
// with "did not find expected '-' indicator". Double quoting escapes the
// newlines instead, which every emitter and parser agrees on.
type yamlText string

func (value yamlText) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: string(value)}, nil
}

// Encodable rewrites an untyped configuration tree so that yaml.Marshal emits a
// value every YAML parser reads back unchanged: floats keep their fractional
// part, and multi-line strings stay quoted rather than becoming block scalars.
func Encodable(value any) any {
	switch value := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(value))
		for key, child := range value {
			result[key] = Encodable(child)
		}
		return result
	case []any:
		result := make([]any, len(value))
		for index, child := range value {
			result[index] = Encodable(child)
		}
		return result
	case string:
		if strings.Contains(value, "\n") {
			return yamlText(value)
		}
		return value
	case float64:
		return yamlFloat(value)
	case float32:
		return yamlFloat(value)
	default:
		return value
	}
}

// ValidatePath checks the static shape of a path that Lookup will resolve: a dotted path rooted
// at vars or steps with no empty segment. A path containing a template is checked once rendered.
func ValidatePath(path string) error {
	if strings.Contains(path, "{{") {
		return nil
	}
	parts := strings.Split(path, ".")
	if len(parts) >= 2 && (parts[0] == "vars" || parts[0] == "steps") && !slices.Contains(parts, "") {
		return nil
	}
	return errors.New("must be a dotted path rooted at vars or steps, such as vars.items")
}

// Lookup resolves a dotted path rooted at vars or steps.
func Lookup(request Request, path string) (any, error) {
	parts := strings.Split(path, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("path %q must start with vars. or steps.", path)
	}
	var current any
	switch parts[0] {
	case "vars":
		current = request.Vars
	case "steps":
		current = request.Steps
	default:
		return nil, fmt.Errorf("path %q must start with vars. or steps.", path)
	}
	return lookupParts(current, parts[1:], path)
}

func LookupValue(value any, path string) (any, error) {
	if path == "" {
		return value, nil
	}
	return lookupParts(value, strings.Split(path, "."), path)
}

func lookupParts(current any, parts []string, original string) (any, error) {
	for _, part := range parts {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("path %q reaches non-object at %q", original, part)
		}
		value, exists := mapping[part]
		if !exists {
			return nil, fmt.Errorf("path %q has no field %q", original, part)
		}
		current = value
	}
	return current, nil
}
