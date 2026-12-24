package workflow

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/helper"
	"github.com/up2jj/wuko/internal/logconfig"
	"github.com/up2jj/wuko/internal/yamlstrict"
	workflowschedule "github.com/up2jj/wuko/schedule"
	"github.com/up2jj/wuko/secret"
	"github.com/up2jj/wuko/shim"
	"github.com/up2jj/wuko/validation"
	"go.yaml.in/yaml/v3"
)

var (
	identifierPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	environmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	httpMethodPattern  = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Z]+$")
)

// Definition is a fully loaded workflow document.
type Definition struct {
	Logging  logconfig.Config `yaml:"logging,omitempty"`
	Version  int              `yaml:"version"`
	Reporter ReporterConfig   `yaml:"reporter,omitempty"`
	// PackageVersion is publisher metadata and is independent of the workflow schema Version.
	PackageVersion string                    `yaml:"package_version,omitempty"`
	Name           string                    `yaml:"name"`
	Description    string                    `yaml:"description,omitempty"`
	Invokable      *bool                     `yaml:"invokable,omitempty"`
	DependsOn      map[string]string         `yaml:"depends_on,omitempty"`
	Plugins        map[string]PluginSource   `yaml:"plugins,omitempty"`
	Outputs        map[string]WorkflowOutput `yaml:"outputs,omitempty"`
	// Form is intentionally opaque to core workflow execution. The optional browser UI decodes it.
	Form      yaml.Node                     `yaml:"form,omitempty"`
	Cron      string                        `yaml:"cron,omitempty"`
	Timezone  string                        `yaml:"timezone,omitempty"`
	Templates map[string]TemplateDefinition `yaml:"templates,omitempty"`
	Vars      map[string]any                `yaml:"vars,omitempty"`
	Env       Environment                   `yaml:"env,omitempty"`
	Steps     []Step                        `yaml:"steps"`
	Finally   []Step                        `yaml:"finally,omitempty"`
	Targets   map[string]TargetDefinition   `yaml:"targets,omitempty"`
	Install   []Step                        `yaml:"install,omitempty"`
	Uninstall []Step                        `yaml:"uninstall,omitempty"`
	Path      string                        `yaml:"-"`
	Dir       string                        `yaml:"-"`
	// DirBorrowed reports that Dir belongs to a calling workflow rather than to this
	// definition. It is set for the inner definition of a remote action loaded as a plain
	// manifest, which carries no files of its own. See Action.DirBorrowed.
	DirBorrowed     bool                `yaml:"-"`
	Location        diagnostic.Location `yaml:"-"`
	Secrets         secret.Config       `yaml:"secrets,omitempty"`
	secretSession   *secret.Session
	helperContext   context.Context
	helpers         helper.Set
	resolvedPlugins map[string]ResolvedPluginSource
	pluginRemote    bool
	sourceRoot      string
	sourceLabel     string
	validationIndex *validation.SourceIndex
}

// Helpers returns the helper set bound while this workflow was loaded.
func (definition *Definition) Helpers() helper.Set {
	if definition == nil {
		return nil
	}
	return definition.helpers.Clone()
}

// HelperContext returns the context used by workflow preparation helpers.
func (definition *Definition) HelperContext() context.Context {
	if definition == nil || definition.helperContext == nil {
		return context.Background()
	}
	return definition.helperContext
}

func (definition *Definition) setHelpers(ctx context.Context, helpers helper.Set) {
	definition.helperContext = ctx
	definition.helpers = helpers.Clone()
}

// InheritHelpers binds a composite action definition to its calling workflow's helpers.
func (definition *Definition) InheritHelpers(parent *Definition) {
	if parent != nil {
		definition.setHelpers(parent.HelperContext(), parent.helpers)
	}
}

// SecretSession returns the resolver bound to this loaded workflow occurrence.
func (definition *Definition) SecretSession() *secret.Session {
	if definition == nil {
		return nil
	}
	return definition.secretSession
}

// InheritSecretSession binds a composite action definition to its calling workflow occurrence.
func (definition *Definition) InheritSecretSession(parent *Definition) {
	if definition != nil && parent != nil {
		definition.secretSession = parent.secretSession
	}
}

// IsInvokable reports whether the workflow may be selected as a direct run or UI root.
// Workflows are invokable by default so existing definitions remain compatible.
func (definition *Definition) IsInvokable() bool {
	return definition != nil && (definition.Invokable == nil || *definition.Invokable)
}

// HasForm reports whether the workflow contains a non-null browser form declaration.
func (definition *Definition) HasForm() bool {
	return definition != nil && definition.Form.Kind != 0 && definition.Form.Tag != "!!null"
}

// Environment is a strictly string-valued environment overlay.
type Environment map[string]string

func (e *Environment) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("environment must be an object")
	}
	result := make(Environment, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], node.Content[i+1]
		if keyNode.Tag != "!!str" || valueNode.Tag != "!!str" {
			return fmt.Errorf("environment names and values must be strings")
		}
		result[keyNode.Value] = valueNode.Value
	}
	*e = result
	return nil
}

// Condition is a boolean expression controlling conditional workflow behavior.
type Condition string

func (c *Condition) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || (node.Tag != "!!str" && node.Tag != "!!bool") {
		return fmt.Errorf("if must be a boolean expression")
	}
	if strings.TrimSpace(node.Value) == "" {
		return fmt.Errorf("if must not be empty")
	}
	*c = Condition(node.Value)
	return nil
}

// Step declares a concrete step, a transparent block, a named control, a composite action,
// or a local step-file requirement.
type Step struct {
	Quiet            *bool               `yaml:"quiet,omitempty"`
	ID               string              `yaml:"id"`
	Needs            []string            `yaml:"needs,omitempty"`
	After            []string            `yaml:"after,omitempty"`
	Type             string              `yaml:"type,omitempty"`
	Uses             ActionSource        `yaml:"uses,omitempty"`
	Require          *string             `yaml:"require,omitempty"`
	Env              ScopedEnvironment   `yaml:"env,omitempty"`
	WorkingDirectory string              `yaml:"working_directory,omitempty"`
	Worktree         *WorktreeGroup      `yaml:"worktree,omitempty"`
	Executor         *ExecutorScope      `yaml:"executor,omitempty"`
	Steps            []Step              `yaml:"steps,omitempty"`
	Finally          []Step              `yaml:"finally,omitempty"`
	Defer            []Step              `yaml:"defer,omitempty"`
	Concurrent       *ConcurrentGroup    `yaml:"concurrent,omitempty"`
	Batch            *BatchGroup         `yaml:"batch,omitempty"`
	Foreach          *ForeachGroup       `yaml:"foreach,omitempty"`
	Matrix           *MatrixGroup        `yaml:"matrix,omitempty"`
	Loop             *LoopGroup          `yaml:"loop,omitempty"`
	Once             *OnceGroup          `yaml:"once,omitempty"`
	Attempt          *AttemptControl     `yaml:"attempt,omitempty"`
	CancelOn         *CancelOnGroup      `yaml:"cancel_on,omitempty"`
	Observe          *ObserveGroup       `yaml:"observe,omitempty"`
	Try              *TryBlock           `yaml:"try,omitempty"`
	Catch            *CatchBlock         `yaml:"catch,omitempty"`
	Return           *ReturnControl      `yaml:"return,omitempty"`
	SHA256           string              `yaml:"sha256,omitempty"`
	If               Condition           `yaml:"if,omitempty"`
	With             map[string]any      `yaml:"with,omitempty"`
	Action           *Action             `yaml:"-"`
	Location         diagnostic.Location `yaml:"-"`
	hasWorkingDir    bool
	hasEnv           bool
	hasNeeds         bool
	hasAfter         bool
	sourcePath       string
	validationPath   validation.Path
}

// ValidationPath returns the declaration's stable YAML path.
func (workflowStep Step) ValidationPath() validation.Path { return workflowStep.validationPath }

func (workflowStep *Step) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("step must be an object")
	}
	if err := rejectUnknownFields(node, "step", map[string]bool{
		"id": true, "needs": true, "after": true, "type": true, "uses": true, "require": true, "env": true, "working_directory": true, "worktree": true, "executor": true, "steps": true, "finally": true, "defer": true, "concurrent": true,
		"batch": true, "foreach": true, "matrix": true, "loop": true, "once": true, "attempt": true, "cancel_on": true, "observe": true, "try": true, "catch": true, "return": true, "sha256": true, "if": true,
		"with": true, "quiet": true,
	}); err != nil {
		return err
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == "quiet" && (node.Content[i+1].Kind != yaml.ScalarNode || node.Content[i+1].Tag != "!!bool") {
			return fmt.Errorf("quiet must be a boolean")
		}
		if node.Content[i].Value == "working_directory" && (node.Content[i+1].Kind != yaml.ScalarNode || node.Content[i+1].Tag != "!!str") {
			return fmt.Errorf("working_directory must be a string path")
		}
		if node.Content[i].Value == "needs" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("needs must be a list")
		}
		if node.Content[i].Value == "after" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("after must be a list")
		}
		if node.Content[i].Value == "steps" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("steps must be a list")
		}
		if node.Content[i].Value == "finally" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("finally must be a list")
		}
		if node.Content[i].Value == "defer" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("defer must be a list")
		}
	}
	type plain Step
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*workflowStep = Step(decoded)
	workflowStep.hasWorkingDir = hasMappingField(node, "working_directory")
	workflowStep.hasEnv = hasMappingField(node, "env")
	workflowStep.hasNeeds = hasMappingField(node, "needs")
	workflowStep.hasAfter = hasMappingField(node, "after")
	return nil
}

// IsConditionalBlock reports whether the step is an anonymous multi-step conditional.
func (workflowStep Step) IsConditionalBlock() bool {
	return workflowStep.Steps != nil && workflowStep.Loop == nil && workflowStep.CancelOn == nil && !workflowStep.IsTryCatch() && !workflowStep.IsEnvironmentBlock() && !workflowStep.IsWorkingDirectoryBlock() && !workflowStep.IsExecutorBlock() && workflowStep.Return == nil
}

// IsCancelOn reports whether the step is a named monitored control.
func (workflowStep Step) IsCancelOn() bool { return workflowStep.CancelOn != nil }

// IsObserve reports whether the step launches a supervised background observer.
func (workflowStep Step) IsObserve() bool { return workflowStep.Observe != nil }

// IsBackgroundControl reports whether the declaration requires a pluggable engine handler.
func (workflowStep Step) IsBackgroundControl() bool { return workflowStep.Observe != nil }

// BackgroundControlKind returns the registered handler kind for a background declaration.
func (workflowStep Step) BackgroundControlKind() string {
	if workflowStep.Observe != nil {
		return "observe"
	}
	return ""
}

// BackgroundControlBody returns the nested work owned by a background declaration.
func (workflowStep Step) BackgroundControlBody() []Step {
	if workflowStep.Observe != nil {
		return workflowStep.Observe.Steps
	}
	return nil
}

// BackgroundControlDescription returns declaration-specific display metadata.
func (workflowStep Step) BackgroundControlDescription() string {
	if workflowStep.Observe != nil {
		group := workflowStep.Observe
		description := fmt.Sprintf("%s; debounce %s; on change %s", group.Source.Type, group.EffectiveDebounce(), group.EffectiveOnChange())
		if group.EffectiveOnError() != ObserveFail {
			description += "; on error " + group.EffectiveOnError()
		}
		return description
	}
	return ""
}

// IsTryCatch reports whether the step is a named recovery control.
func (workflowStep Step) IsTryCatch() bool {
	return workflowStep.Try != nil || workflowStep.Catch != nil
}

// IsLoop reports whether the step repeats its child sequence until a condition matches.
func (workflowStep Step) IsLoop() bool { return workflowStep.Loop != nil }

// IsOnce reports whether the step is a persistent idempotency boundary.
func (workflowStep Step) IsOnce() bool { return workflowStep.Once != nil }

// IsAttempt reports whether the step is a bounded, repeating control over an isolated body.
func (workflowStep Step) IsAttempt() bool { return workflowStep.Attempt != nil }

// IsWorkingDirectoryBlock reports whether the step scopes its children to a run directory.
func (workflowStep Step) IsWorkingDirectoryBlock() bool {
	return workflowStep.hasWorkingDir || workflowStep.WorkingDirectory != ""
}

// IsEnvironmentBlock reports whether the step scopes its children to an environment overlay.
func (workflowStep Step) IsEnvironmentBlock() bool {
	return workflowStep.hasEnv || workflowStep.Env != nil
}

// IsWorktreeBlock reports whether the step creates and scopes execution to a Git worktree.
func (workflowStep Step) IsWorktreeBlock() bool { return workflowStep.Worktree != nil }

// IsExecutorBlock reports whether the step temporarily selects an execution provider.
func (workflowStep Step) IsExecutorBlock() bool { return workflowStep.Executor != nil }

// ValidateBlock validates the intrinsic shape of a transparent block.
// Parent-scope restrictions and child declarations are validated by Definition.ValidateStructure.
func (workflowStep Step) ValidateBlock() error {
	return workflowStep.validateBlock()
}

// validateBlock validates the intrinsic shape of a transparent block.
// Parent-scope restrictions and child declarations are validated by the workflow walker.
func (workflowStep Step) validateBlock() error {
	switch {
	case workflowStep.IsWorktreeBlock():
		if err := workflowStep.Worktree.Validate(); err != nil {
			return err
		}
		if workflowStep.Type != "" || !workflowStep.Uses.Empty() || workflowStep.Require != nil || workflowStep.IsEnvironmentBlock() || workflowStep.IsWorkingDirectoryBlock() || workflowStep.Steps != nil || workflowStep.Executor != nil || workflowStep.Finally != nil || workflowStep.Defer != nil || workflowStep.IsConditionalBlock() || workflowStep.Concurrent != nil || workflowStep.Batch != nil || workflowStep.Foreach != nil || workflowStep.Matrix != nil || workflowStep.Loop != nil || workflowStep.Once != nil || workflowStep.Observe != nil || workflowStep.Return != nil || workflowStep.SHA256 != "" || workflowStep.If != "" || workflowStep.Attempt != nil || workflowStep.With != nil {
			return fmt.Errorf("worktree block cannot be combined with other step fields")
		}
		return nil
	case workflowStep.IsEnvironmentBlock():
		if err := workflowStep.Env.Validate(); err != nil {
			return err
		}
		if workflowStep.ID != "" || workflowStep.Type != "" || !workflowStep.Uses.Empty() || workflowStep.Require != nil || workflowStep.Worktree != nil || workflowStep.Executor != nil || workflowStep.Finally != nil || workflowStep.Defer != nil || workflowStep.IsWorkingDirectoryBlock() || workflowStep.Concurrent != nil || workflowStep.Batch != nil || workflowStep.Foreach != nil || workflowStep.Matrix != nil || workflowStep.Loop != nil || workflowStep.Once != nil || workflowStep.Observe != nil || workflowStep.Return != nil || workflowStep.SHA256 != "" || workflowStep.If != "" || workflowStep.Attempt != nil || workflowStep.With != nil {
			return fmt.Errorf("env block cannot be combined with other step fields")
		}
		if len(workflowStep.Steps) == 0 {
			return fmt.Errorf("env block must contain at least one step")
		}
	case workflowStep.IsWorkingDirectoryBlock():
		if strings.TrimSpace(workflowStep.WorkingDirectory) == "" {
			return fmt.Errorf("working_directory must be a non-empty path")
		}
		if len(workflowStep.Steps) == 0 {
			return fmt.Errorf("working_directory block must contain at least one step")
		}
		if workflowStep.ID != "" || workflowStep.Type != "" || !workflowStep.Uses.Empty() || workflowStep.Require != nil || workflowStep.Env != nil || workflowStep.Worktree != nil || workflowStep.Executor != nil || workflowStep.Finally != nil || workflowStep.Defer != nil || workflowStep.Concurrent != nil || workflowStep.Batch != nil || workflowStep.Foreach != nil || workflowStep.Matrix != nil || workflowStep.Loop != nil || workflowStep.Once != nil || workflowStep.Observe != nil || workflowStep.Return != nil || workflowStep.SHA256 != "" || workflowStep.If != "" || workflowStep.Attempt != nil || workflowStep.With != nil {
			return fmt.Errorf("working_directory block cannot be combined with other step fields")
		}
	case workflowStep.IsConditionalBlock():
		if workflowStep.If == "" && workflowStep.Quiet == nil {
			return fmt.Errorf("conditional block must set if")
		}
		if len(workflowStep.Steps) == 0 {
			return fmt.Errorf("conditional block must contain at least one step")
		}
		if workflowStep.ID != "" || workflowStep.Type != "" || !workflowStep.Uses.Empty() || workflowStep.Require != nil || workflowStep.Env != nil || workflowStep.Worktree != nil || workflowStep.Executor != nil || workflowStep.Finally != nil || workflowStep.Defer != nil || workflowStep.IsWorkingDirectoryBlock() || workflowStep.Concurrent != nil || workflowStep.Batch != nil || workflowStep.Foreach != nil || workflowStep.Matrix != nil || workflowStep.Loop != nil || workflowStep.Once != nil || workflowStep.Observe != nil || workflowStep.Return != nil || workflowStep.SHA256 != "" || workflowStep.Attempt != nil || workflowStep.With != nil {
			return fmt.Errorf("conditional block cannot be combined with other step fields")
		}
	}
	return nil
}

// WorktreeGroup creates a detached Git worktree and executes child steps inside it.
type WorktreeGroup struct {
	Revision string           `yaml:"revision"`
	Path     string           `yaml:"path,omitempty"`
	Publish  *WorktreePublish `yaml:"publish,omitempty"`
	Steps    []Step           `yaml:"steps"`
}

// WorktreePublish describes the branch to create from the final worktree commit.
type WorktreePublish struct {
	Branch string `yaml:"branch"`
}

func (group *WorktreeGroup) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("worktree must be an object")
	}
	if err := rejectUnknownFields(node, "worktree", map[string]bool{
		"revision": true, "path": true, "publish": true, "steps": true,
	}); err != nil {
		return err
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == "revision" || node.Content[i].Value == "path" {
			value := node.Content[i+1]
			if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
				return fmt.Errorf("worktree %s must be a string", node.Content[i].Value)
			}
		}
		if node.Content[i].Value == "steps" && node.Content[i+1].Kind != yaml.SequenceNode {
			return fmt.Errorf("worktree steps must be a list")
		}
	}
	type plain WorktreeGroup
	decoded := plain{Path: "auto"}
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if decoded.Publish != nil {
		if err := validateWorktreePublishNode(mappingValue(node, "publish")); err != nil {
			return err
		}
	}
	*group = WorktreeGroup(decoded)
	return nil
}

func validateWorktreePublishNode(node *yaml.Node) error {
	if node == nil || node.Kind != yaml.MappingNode {
		return fmt.Errorf("worktree publish must be an object")
	}
	if err := rejectUnknownFields(node, "worktree publish", map[string]bool{"branch": true}); err != nil {
		return err
	}
	branch := mappingValue(node, "branch")
	if branch != nil && (branch.Kind != yaml.ScalarNode || branch.Tag != "!!str") {
		return fmt.Errorf("worktree publish branch must be a string")
	}
	return nil
}

// Validate checks the worktree declaration independently of runtime Git state.
func (group WorktreeGroup) Validate() error {
	if strings.TrimSpace(group.Revision) == "" {
		return fmt.Errorf("worktree revision must be a non-empty expression string")
	}
	if strings.TrimSpace(group.Path) == "" {
		return fmt.Errorf("worktree path must be auto or a non-empty path")
	}
	if len(group.Steps) == 0 {
		return fmt.Errorf("worktree block must contain at least one step")
	}
	if group.Publish != nil && strings.TrimSpace(group.Publish.Branch) == "" {
		return fmt.Errorf("worktree publish branch must be a non-empty expression string")
	}
	return nil
}

// ExecutorScope selects one registered executor provider for its child steps.
type ExecutorScope struct {
	Type string         `yaml:"type"`
	With map[string]any `yaml:"with,omitempty"`
}

func (scope *ExecutorScope) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("executor must be an object")
	}
	if err := rejectUnknownFields(node, "executor", map[string]bool{"type": true, "with": true}); err != nil {
		return err
	}
	type plain ExecutorScope
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if strings.TrimSpace(decoded.Type) == "" {
		return fmt.Errorf("executor type is required")
	}
	decoded.Type = strings.TrimSpace(decoded.Type)
	if decoded.With == nil {
		decoded.With = make(map[string]any)
	}
	*scope = ExecutorScope(decoded)
	return nil
}

// ConcurrentGroup runs a bounded sibling DAG behind one atomic fork/join boundary.
type ConcurrentGroup struct {
	Steps          []Step    `yaml:"steps"`
	MaxConcurrency int       `yaml:"max_concurrency,omitempty"`
	Timeout        *Duration `yaml:"timeout,omitempty"`
	FailFast       bool      `yaml:"fail_fast"`
}

func (group *ConcurrentGroup) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("concurrent must be an object")
	}
	if err := rejectUnknownFields(node, "concurrent group", map[string]bool{
		"steps": true, "max_concurrency": true, "timeout": true, "fail_fast": true,
	}); err != nil {
		return err
	}
	type plainConcurrentGroup ConcurrentGroup
	decoded := plainConcurrentGroup{MaxConcurrency: 4, FailFast: true}
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*group = ConcurrentGroup(decoded)
	return nil
}

// Duration is a YAML duration written using Go duration syntax, such as 500ms or 2m.
type Duration time.Duration

func (duration *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return fmt.Errorf("duration must be a string such as 500ms or 2m")
	}
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", node.Value, err)
	}
	*duration = Duration(parsed)
	return nil
}

// Value returns the duration as a standard-library time.Duration.
func (duration Duration) Value() time.Duration { return time.Duration(duration) }

// String returns the duration in Go duration syntax.
func (duration Duration) String() string { return duration.Value().String() }

// StatusRange is one inclusive HTTP status-code range used by an HTTP retry policy.
type StatusRange struct {
	From int
	To   int
}

func (status *StatusRange) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("retry status must be an integer or range")
	}
	value := strings.TrimSpace(node.Value)
	parts := strings.Split(value, "-")
	if len(parts) > 2 || value == "" {
		return fmt.Errorf("retry status %q must be an integer or inclusive range", value)
	}
	from, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return fmt.Errorf("retry status %q must be an integer or inclusive range", value)
	}
	to := from
	if len(parts) == 2 {
		to, err = strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			return fmt.Errorf("retry status %q must be an integer or inclusive range", value)
		}
	}
	if from < 100 || from > 599 || to < 100 || to > 599 {
		return fmt.Errorf("retry status %q must be between 100 and 599", value)
	}
	if from > to {
		return fmt.Errorf("retry status range %q must be ascending", value)
	}
	*status = StatusRange{From: from, To: to}
	return nil
}

// Load reads and validates the workflow-level schema. Step-specific validation is performed by
// the step registry.
func Load(path string) (*Definition, error) {
	runDir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("finding run directory: %w", err)
	}
	return NewLoader(nil).Load(context.Background(), path, LoadOptions{RunDir: runDir})
}

func loadLocal(path string) (*Definition, error) {
	return loadLocalWithDiagnostics(path, nil, "", "")
}

func loadLocalWithDiagnostics(path string, reporter diagnostic.Reporter, sourceRoot, sourceLabel string) (*Definition, error) {
	return loadLocalWithDiagnosticsAndHelpers(context.Background(), path, reporter, sourceRoot, sourceLabel, nil, nil, false)
}

func loadLocalWithDiagnosticsAndHelpers(ctx context.Context, path string, reporter diagnostic.Reporter, sourceRoot, sourceLabel string, pluginHelpers PluginHelperLoader, resolver PluginSourceResolver, remote bool) (*Definition, error) {
	displaySource := path
	if sourceLabel != "" {
		displaySource = remapSource(path, sourceRoot, sourceLabel)
	}
	loadStarted := traceStart(reporter, diagnostic.PhaseDecode, diagnostic.Location{Source: displaySource}, "", "", "", "decoding workflow")
	data, err := os.ReadFile(path)
	if err != nil {
		traceFinish(reporter, loadStarted, diagnostic.PhaseDecode, diagnostic.StatusFailed, diagnostic.Location{Source: displaySource}, "", "", "", "", err)
		return nil, fmt.Errorf("reading workflow %s: %w", path, err)
	}
	// Inline shims are executable workflow files. Decode their comment block while
	// retaining the script's path, resolved through a symlink on PATH, as the base for
	// workflow-relative resources.
	if bytes.HasPrefix(data, []byte("#!")) {
		content, inline, err := shim.InlineWorkflow(data)
		if err != nil {
			return nil, fmt.Errorf("reading inline workflow %s: %w", path, err)
		}
		if inline {
			data = content
			if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
				if path, err = filepath.EvalSymlinks(path); err != nil {
					return nil, fmt.Errorf("resolving inline workflow %s: %w", displaySource, err)
				}
			}
		}
	}
	return decodeWorkflowData(data, workflowDecodeSource{
		path: path, display: displaySource, sourceRoot: sourceRoot, sourceLabel: sourceLabel,
		allowedRoot: sourceRoot, remote: remote,
	}, reporter, loadStarted, ctx, pluginHelpers, resolver)
}

type workflowDecodeSource struct {
	path        string
	display     string
	sourceRoot  string
	sourceLabel string
	allowedRoot string
	virtual     bool
	remote      bool
}

func decodeWorkflowData(data []byte, source workflowDecodeSource, reporter diagnostic.Reporter, loadStarted time.Time, ctx context.Context, pluginHelpers PluginHelperLoader, resolver PluginSourceResolver) (*Definition, error) {
	path := source.path
	displaySource := source.display
	sourceRoot := source.sourceRoot
	sourceLabel := source.sourceLabel
	sourceIndex := validation.NewLazySourceIndex(displaySource, data)

	var definition Definition
	if err := yamlstrict.Decode(data, &definition); err != nil {
		err = decodeValidationError(err, displaySource, sourceIndex)
		traceFinish(reporter, loadStarted, diagnostic.PhaseDecode, diagnostic.StatusFailed, diagnostic.Location{Source: displaySource}, "", "", "", "", err)
		return nil, fmt.Errorf("decoding workflow %s: %w", displaySource, err)
	}
	if err := validateDefinitionHeader(&definition); err != nil {
		traceFinish(reporter, loadStarted, diagnostic.PhaseDecode, diagnostic.StatusFailed, diagnostic.Location{Source: displaySource}, definition.Name, "", "", "", err)
		return nil, fmt.Errorf("validating workflow %s: %w", displaySource, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolving workflow path %s: %w", path, err)
	}
	definition.Path = abs
	definition.Dir = filepath.Dir(abs)
	definition.sourceRoot = sourceRoot
	definition.sourceLabel = sourceLabel
	definition.pluginRemote = source.remote || PluginLockPolicyFromContext(ctx).Remote
	definition.validationIndex = sourceIndex
	if err := resolveTemplateFiles(definition.Templates, definition.Dir, nil, source.allowedRoot); err != nil {
		return nil, fmt.Errorf("loading workflow templates from %s: %w", displaySource, err)
	}
	annotateDefinitionLocations(data, &definition, abs)
	if sourceLabel != "" {
		definition.Location.Source = remapSource(definition.Location.Source, sourceRoot, sourceLabel)
	}
	traceFinish(reporter, loadStarted, diagnostic.PhaseDecode, diagnostic.StatusSucceeded, definition.Location, definition.Name, "", "", "", nil, countAttr("steps", len(definition.Steps)))
	// A virtual workflow has no file at abs, so require entries must name the logical source
	// rather than the placeholder path they are resolved from.
	requireDisplay := abs
	if source.virtual {
		requireDisplay = displaySource
	}
	requireStarted := traceStart(reporter, diagnostic.PhaseRequire, definition.Location, definition.Name, "", "", "expanding required step files")
	definition.Steps, err = expandWorkflowRequiredSteps(definition.Steps, abs, requireDisplay, source.virtual)
	if err != nil {
		traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
		return nil, fmt.Errorf("loading workflow %s: %w", displaySource, err)
	}
	definition.Finally, err = expandWorkflowRequiredSteps(definition.Finally, abs, requireDisplay, source.virtual)
	if err != nil {
		traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
		return nil, fmt.Errorf("loading workflow %s finally: %w", displaySource, err)
	}
	for name, target := range definition.Targets {
		target.Steps, err = expandWorkflowRequiredSteps(target.Steps, abs, requireDisplay, source.virtual)
		if err != nil {
			traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
			return nil, fmt.Errorf("loading workflow %s target %s: %w", displaySource, name, err)
		}
		target.Finally, err = expandWorkflowRequiredSteps(target.Finally, abs, requireDisplay, source.virtual)
		if err != nil {
			traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
			return nil, fmt.Errorf("loading workflow %s target %s finally: %w", displaySource, name, err)
		}
		definition.Targets[name] = target
	}
	definition.Install, err = expandWorkflowRequiredSteps(definition.Install, abs, requireDisplay, source.virtual)
	if err != nil {
		traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
		return nil, fmt.Errorf("loading workflow %s install: %w", displaySource, err)
	}
	definition.Uninstall, err = expandWorkflowRequiredSteps(definition.Uninstall, abs, requireDisplay, source.virtual)
	if err != nil {
		traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusFailed, definition.Location, definition.Name, "", "", "", err)
		return nil, fmt.Errorf("loading workflow %s uninstall: %w", displaySource, err)
	}
	if sourceLabel != "" {
		remapStepLocations(definition.Steps, sourceRoot, sourceLabel)
		remapStepLocations(definition.Finally, sourceRoot, sourceLabel)
		for _, target := range definition.Targets {
			remapStepLocations(target.Steps, sourceRoot, sourceLabel)
			remapStepLocations(target.Finally, sourceRoot, sourceLabel)
		}
		remapStepLocations(definition.Install, sourceRoot, sourceLabel)
		remapStepLocations(definition.Uninstall, sourceRoot, sourceLabel)
	}
	traceFinish(reporter, requireStarted, diagnostic.PhaseRequire, diagnostic.StatusSucceeded, definition.Location, definition.Name, "", "", "", nil, countAttr("steps", len(definition.Steps)))
	validationStarted := traceStart(reporter, diagnostic.PhaseValidation, definition.Location, definition.Name, "", "", "validating workflow schema")
	if err := definition.ValidateStructure(); err != nil {
		err = definition.ValidationError(err, validation.CodeInvalidWorkflow, "", definition.Location, "")
		traceFinish(reporter, validationStarted, diagnostic.PhaseValidation, diagnostic.StatusFailed, validationDiagnosticLocation(err, definition.Location), definition.Name, "", "", "", err)
		return nil, fmt.Errorf("validating workflow %s: %w", displaySource, err)
	}
	// Plugin namespaces are only trustworthy once the schema has accepted them, so declared
	// helpers are initialized after structural validation and before templates are parsed.
	if resolver != nil && len(definition.Plugins) > 0 {
		definition.resolvedPlugins, err = resolver.ResolvePluginSources(ctx, PluginOrigin{Dir: definition.Dir, Root: sourceRoot, Remote: source.remote, Source: sourceLabel}, definition.Plugins)
		if err != nil {
			return nil, fmt.Errorf("resolving workflow plugins: %w", err)
		}
	} else if len(definition.Plugins) > 0 {
		// Computed once so per-step plugin contexts do not rebuild the map.
		definition.resolvedPlugins = definition.unpinnedPlugins()
	}
	ctx = definition.PluginContext(ctx)
	if pluginHelpers != nil && len(definition.Plugins) > 0 {
		helpers, err := pluginHelpers.LoadHelpers(ctx, definition.ResolvedPlugins())
		if err != nil {
			return nil, fmt.Errorf("loading workflow plugin helpers: %w", err)
		}
		definition.setHelpers(ctx, helpers)
	}
	// Without a helper loader the names a declared plugin contributes are unknown, so strict
	// named-template parsing would reject valid workflows. Discovery only needs the header;
	// Prepare and engine validation re-parse these templates with the real helper set.
	if pluginHelpers != nil || len(definition.Plugins) == 0 {
		if _, err := NewRendererWithHelpers(definition.HelperContext(), definition.Templates, nil, definition.helpers); err != nil {
			err = definition.ValidationError(err, validation.CodeInvalidTemplate, "templates", definition.Location, "")
			traceFinish(reporter, validationStarted, diagnostic.PhaseValidation, diagnostic.StatusFailed, validationDiagnosticLocation(err, definition.Location), definition.Name, "", "", "", err)
			return nil, fmt.Errorf("validating workflow %s: %w", displaySource, err)
		}
	}
	traceFinish(reporter, validationStarted, diagnostic.PhaseValidation, diagnostic.StatusSucceeded, definition.Location, definition.Name, "", "", "", nil)
	if definition.Vars == nil {
		definition.Vars = make(map[string]any)
	}
	if definition.Env == nil {
		definition.Env = make(Environment)
	}
	return &definition, nil
}

// Validate checks the safety limits of a concurrent group.
func (group ConcurrentGroup) Validate() error {
	if len(group.Steps) < 2 {
		return fmt.Errorf("concurrent group must contain at least two steps")
	}
	if group.MaxConcurrency < 1 || group.MaxConcurrency > 100 {
		return fmt.Errorf("concurrent max_concurrency must be between 1 and 100")
	}
	if group.Timeout != nil && group.Timeout.Value() <= 0 {
		return fmt.Errorf("concurrent timeout must be greater than zero")
	}
	return validateConcurrentNeeds(group.Steps)
}

func validateConcurrentNeeds(steps []Step) error {
	ids := make(map[string]int, len(steps))
	for index, workflowStep := range steps {
		if workflowStep.ID == "" {
			continue
		}
		if previous, exists := ids[workflowStep.ID]; exists {
			return fmt.Errorf("concurrent children %d and %d have duplicate id %q", previous+1, index+1, workflowStep.ID)
		}
		ids[workflowStep.ID] = index
	}

	indegree := make([]int, len(steps))
	dependents := make([][]int, len(steps))
	for index, workflowStep := range steps {
		label := concurrentStepLabel(workflowStep, index)
		seen := make(map[string]struct{}, len(workflowStep.Needs))
		for _, need := range workflowStep.Needs {
			if _, duplicate := seen[need]; duplicate {
				return fmt.Errorf("concurrent child %q lists duplicate need %q", label, need)
			}
			seen[need] = struct{}{}
			dependency, exists := ids[need]
			if !exists {
				return fmt.Errorf("concurrent child %q needs unknown sibling %q", label, need)
			}
			if dependency == index {
				return fmt.Errorf("concurrent child %q cannot need itself", label)
			}
			indegree[index]++
			dependents[dependency] = append(dependents[dependency], index)
		}
		ordered := make(map[string]struct{}, len(workflowStep.After))
		for _, sibling := range workflowStep.After {
			if _, duplicate := ordered[sibling]; duplicate {
				return fmt.Errorf("concurrent child %q lists duplicate after %q", label, sibling)
			}
			if _, needed := seen[sibling]; needed {
				return fmt.Errorf("concurrent child %q lists %q in both needs and after", label, sibling)
			}
			ordered[sibling] = struct{}{}
			dependency, exists := ids[sibling]
			if !exists {
				return fmt.Errorf("concurrent child %q runs after unknown sibling %q", label, sibling)
			}
			if dependency == index {
				return fmt.Errorf("concurrent child %q cannot run after itself", label)
			}
			indegree[index]++
			dependents[dependency] = append(dependents[dependency], index)
		}
	}

	ready := make([]int, 0, len(steps))
	for index, degree := range indegree {
		if degree == 0 {
			ready = append(ready, index)
		}
	}
	visited := 0
	for len(ready) > 0 {
		index := ready[0]
		ready = ready[1:]
		visited++
		for _, dependent := range dependents[index] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				ready = append(ready, dependent)
			}
		}
	}
	if visited == len(steps) {
		return nil
	}
	cyclic := make([]string, 0, len(steps)-visited)
	for index, degree := range indegree {
		if degree > 0 {
			cyclic = append(cyclic, concurrentStepLabel(steps[index], index))
		}
	}
	return fmt.Errorf("concurrent needs and after edges contain a cycle involving %q", strings.Join(cyclic, ", "))
}

// EdgeLabel describes a concurrent child's sibling edges for previews, such as
// " [needs: lint] [after: fix]", or returns "" without edges.
func (workflowStep Step) EdgeLabel() string {
	var label string
	if len(workflowStep.Needs) > 0 {
		label += " [needs: " + strings.Join(workflowStep.Needs, ", ") + "]"
	}
	if len(workflowStep.After) > 0 {
		label += " [after: " + strings.Join(workflowStep.After, ", ") + "]"
	}
	return label
}

func concurrentStepLabel(workflowStep Step, index int) string {
	if workflowStep.ID != "" {
		return workflowStep.ID
	}
	return fmt.Sprintf("branch %d", index+1)
}

func validateDefinitionHeader(definition *Definition) error {
	if err := definition.Secrets.Validate(); err != nil {
		return err
	}
	if definition.Version != 1 {
		return fmt.Errorf("unsupported version %d (want 1)", definition.Version)
	}
	for namespace := range definition.Plugins {
		if !ValidPluginNamespace(namespace) {
			return fmt.Errorf("invalid plugin namespace %q", namespace)
		}
	}
	if strings.TrimSpace(definition.PackageVersion) != definition.PackageVersion {
		return fmt.Errorf("package_version must not have leading or trailing whitespace")
	}
	if definition.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(definition.Steps) == 0 && !definition.HasTargets() {
		return fmt.Errorf("at least one step is required")
	}
	if definition.HasTargets() && (len(definition.Steps) > 0 || len(definition.Finally) > 0) {
		return fmt.Errorf("steps and finally cannot be combined with targets")
	}
	if len(definition.Targets) == 0 && definition.Targets != nil {
		return fmt.Errorf("targets must contain at least one target")
	}
	if definition.HasTargets() {
		return nil
	}
	if definition.Cron == "" {
		if definition.Timezone != "" {
			if _, err := time.LoadLocation(definition.Timezone); err != nil {
				return fmt.Errorf("invalid timezone %q: %w", definition.Timezone, err)
			}
		}
		return nil
	}
	if _, err := workflowschedule.Parse(definition.Cron, definition.Timezone); err != nil {
		return err
	}
	return nil
}

// ValidEnvironmentName reports whether name is a portable POSIX-style environment name.
func ValidEnvironmentName(name string) bool { return environmentPattern.MatchString(name) }

// ValidWorkflowName reports whether name can be used as a flat installed workflow filename.
func ValidWorkflowName(name string) bool {
	return ValidWorkflowSelector(name) && !strings.ContainsAny(name, `/\\`)
}

// ValidWorkflowSelector reports whether name can safely identify a recursively discovered workflow.
func ValidWorkflowSelector(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00") || filepath.IsAbs(name) || path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for _, component := range strings.Split(name, "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
	}
	return true
}
