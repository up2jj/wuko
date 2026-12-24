package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/elevation"
	"github.com/up2jj/wuko/engine"
	envload "github.com/up2jj/wuko/environment"
	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/localresource"
	"github.com/up2jj/wuko/observe"
	"github.com/up2jj/wuko/plugin"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/provider"
	workflowschedule "github.com/up2jj/wuko/schedule"
	"github.com/up2jj/wuko/step"
	assertstep "github.com/up2jj/wuko/steps/assert"
	cachestep "github.com/up2jj/wuko/steps/cache"
	changedstep "github.com/up2jj/wuko/steps/changed"
	checkstep "github.com/up2jj/wuko/steps/check"
	"github.com/up2jj/wuko/steps/choice"
	"github.com/up2jj/wuko/steps/confirm"
	dashboardstep "github.com/up2jj/wuko/steps/dashboard"
	datestep "github.com/up2jj/wuko/steps/date"
	decodestep "github.com/up2jj/wuko/steps/decode"
	devenvstep "github.com/up2jj/wuko/steps/devenv"
	dockerstep "github.com/up2jj/wuko/steps/docker"
	editstep "github.com/up2jj/wuko/steps/edit"
	extractstep "github.com/up2jj/wuko/steps/extract"
	filestep "github.com/up2jj/wuko/steps/file"
	formstep "github.com/up2jj/wuko/steps/form"
	gitstep "github.com/up2jj/wuko/steps/git"
	githubactionsstep "github.com/up2jj/wuko/steps/github_actions"
	githubprstep "github.com/up2jj/wuko/steps/github_pr"
	githubreleasestep "github.com/up2jj/wuko/steps/github_release"
	globstep "github.com/up2jj/wuko/steps/glob"
	httpstep "github.com/up2jj/wuko/steps/http"
	importvarsstep "github.com/up2jj/wuko/steps/import_vars"
	inputstep "github.com/up2jj/wuko/steps/input"
	jsonpathstep "github.com/up2jj/wuko/steps/jsonpath"
	keyvaluestep "github.com/up2jj/wuko/steps/key_value"
	logstep "github.com/up2jj/wuko/steps/log"
	logwaitstep "github.com/up2jj/wuko/steps/log_wait"
	luastep "github.com/up2jj/wuko/steps/lua"
	markdowneditstep "github.com/up2jj/wuko/steps/markdown_edit"
	multiplexerstep "github.com/up2jj/wuko/steps/multiplexer"
	passwordstep "github.com/up2jj/wuko/steps/password"
	pathstep "github.com/up2jj/wuko/steps/path"
	printstep "github.com/up2jj/wuko/steps/print"
	processstep "github.com/up2jj/wuko/steps/process"
	requiretoolstep "github.com/up2jj/wuko/steps/require_tool"
	"github.com/up2jj/wuko/steps/review"
	runworkflowstep "github.com/up2jj/wuko/steps/runworkflow"
	scaffoldstep "github.com/up2jj/wuko/steps/scaffold"
	semverstep "github.com/up2jj/wuko/steps/semver"
	setstep "github.com/up2jj/wuko/steps/set"
	"github.com/up2jj/wuko/steps/shell"
	sshstep "github.com/up2jj/wuko/steps/ssh"
	tablestep "github.com/up2jj/wuko/steps/table"
	tcpprobestep "github.com/up2jj/wuko/steps/tcp_probe"
	tempstep "github.com/up2jj/wuko/steps/temp"
	templatestep "github.com/up2jj/wuko/steps/template"
	textstep "github.com/up2jj/wuko/steps/text"
	timestep "github.com/up2jj/wuko/steps/time"
	tlsstep "github.com/up2jj/wuko/steps/tls"
	transformstep "github.com/up2jj/wuko/steps/transform"
	watchstep "github.com/up2jj/wuko/steps/watch"
	"github.com/up2jj/wuko/tui"
	variablefile "github.com/up2jj/wuko/variables"
	"github.com/up2jj/wuko/workflow"
	"golang.org/x/term"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

const shutdownGracePeriod = 10 * time.Second

// shutdownHoldPeriod bounds how long a forced shutdown waits for held work, such as restoring
// unstaged changes hidden for pre-commit, whose own cleanup is limited to 30 seconds.
const shutdownHoldPeriod = 45 * time.Second

// ErrForcedShutdown means graceful cancellation exceeded its budget or a second signal requested
// immediate termination.
var ErrForcedShutdown = errors.New("forced shutdown")

const noWorkflowsHelp = `No workflows found.

Create .wuko/workflows/hello.yaml:

  version: 1
  name: hello
  steps:
    - id: greet
      type: shell
      with:
        script: echo "Hello from Wuko"

Run it:
  wuko run hello

Run a file directly:
  wuko run --file ./workflow.yaml

Run a trusted remote workflow:
  wuko run https://example.com/workflow.yaml
  wuko run github:owner/repo@main:path/to/workflow.yaml

More help:
  wuko --help
`

const noInvokableWorkflowsHelp = `No directly invokable workflows found.

Use wuko list to inspect dependency-only workflows.
`

type dependencies struct {
	stdin             io.Reader
	stdout            io.Writer
	stderr            io.Writer
	cwd               func() (string, error)
	environment       envload.InvocationLoader
	homeDir           func() (string, error)
	configDir         func() (string, error)
	cacheDir          func() (string, error)
	agentLookPath     func(string) (string, error)
	executable        func() (string, error)
	resourceRunner    func(context.Context, localresource.Limits, process.Options) (process.Result, error)
	registry          *step.Registry
	executors         *executor.Registry
	elevatedExecutor  process.Executor
	plugins           *plugin.Manager
	httpClient        *http.Client
	providers         *provider.Registry
	loader            *workflow.Loader
	isInteractive     func(io.Reader) bool
	now               func() time.Time
	waitUntil         func(context.Context, time.Time) error
	getenv            func(string) string
	openURL           func(string) error
	openEditor        func(context.Context, io.Reader, io.Writer, io.Writer, string) error
	confirm           func(context.Context, io.Reader, io.Writer, string, bool) (bool, error)
	selectMany        func(context.Context, io.Reader, io.Writer, string, []tui.Option) ([]int, error)
	selectWorkflow    func(context.Context, io.Reader, io.Writer, tui.SelectionPickerConfig) (tui.Selection, error)
	viewText          func(context.Context, io.Reader, io.Writer, tui.TextViewerConfig) error
	reinstallWorkflow func(*cobra.Command, workflow.Source) error
	debug             *bool
	// workflowCache is shared by every child-workflow invoker built during one command
	// execution. A nil cache stays correct and simply memoizes nothing.
	workflowCache *workflowInvocationCache
}

func Execute() error {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	// Canceling closes signal observers, which would restore SIGHUP's default action and let a
	// late reload request kill the process before cleanup finishes. Nothing reads this channel:
	// subscribing is enough to keep the signal from terminating Wuko.
	hangups := make(chan os.Signal, 1)
	defer signal.Stop(hangups)
	ignoreHangup := func() { signal.Notify(hangups, syscall.SIGHUP) }
	return executeWithSignals(signals, shutdownGracePeriod, ignoreHangup, replaceAfter(func(ctx context.Context) error {
		return NewRootCmd().ExecuteContext(ctx)
	}, process.Replace))
}

// executeWithSignals runs execute until it returns or a signal starts graceful shutdown.
// beforeCancel runs after that first signal, before the context is canceled.
func executeWithSignals(signals <-chan os.Signal, gracePeriod time.Duration, beforeCancel func(), execute func(context.Context) error) error {
	holds := &shutdownHolds{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), shutdownHoldsKey{}, holds))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- execute(ctx) }()

	select {
	case err := <-done:
		return err
	case <-signals:
		beforeCancel()
		cancel()
	}

	timer := time.NewTimer(gracePeriod)
	defer timer.Stop()
	var forced error
	select {
	case err := <-done:
		return err
	case received := <-signals:
		forced = fmt.Errorf("%w after receiving %s during graceful shutdown", ErrForcedShutdown, received)
	case <-timer.C:
		forced = fmt.Errorf("%w after graceful shutdown exceeded %s", ErrForcedShutdown, gracePeriod)
	}
	process.KillTrackedGroups()
	// Exiting now could leave the worktree half restored. Killed processes let held work
	// finish promptly; a further signal or the hold period still forces the exit.
	hold := time.NewTimer(shutdownHoldPeriod)
	defer hold.Stop()
	select {
	case <-holds.released():
	case <-signals:
	case <-hold.C:
	}
	return forced
}

type shutdownHoldsKey struct{}

// shutdownHolds counts work that a forced shutdown must wait for.
type shutdownHolds struct {
	mu     sync.Mutex
	active int
	idle   chan struct{}
}

// holdShutdown delays a forced shutdown until the returned release runs. Contexts not created
// by executeWithSignals have no holds, and their release does nothing.
func holdShutdown(ctx context.Context) func() {
	holds, ok := ctx.Value(shutdownHoldsKey{}).(*shutdownHolds)
	if !ok {
		return func() {}
	}
	holds.mu.Lock()
	defer holds.mu.Unlock()
	if holds.active == 0 {
		holds.idle = make(chan struct{})
	}
	holds.active++
	var once sync.Once
	return func() {
		once.Do(func() {
			holds.mu.Lock()
			defer holds.mu.Unlock()
			if holds.active--; holds.active == 0 {
				close(holds.idle)
			}
		})
	}
}

func (holds *shutdownHolds) released() <-chan struct{} {
	holds.mu.Lock()
	defer holds.mu.Unlock()
	if holds.active == 0 {
		idle := make(chan struct{})
		close(idle)
		return idle
	}
	return holds.idle
}

func NewRootCmd() *cobra.Command {
	registry := step.NewRegistry()
	executors := executor.NewRegistry()
	plugins := plugin.NewManager(plugin.Config{CWD: os.Getwd, HomeDir: os.UserHomeDir, ConfigDir: os.UserConfigDir, Stderr: os.Stderr, HostVersion: version})
	registry.SetResolver(plugins.ResolveStep)
	registry.SetOutputSchemaResolver(plugins.ResolveOutputSchema)
	executors.SetResolver(plugins.ResolveExecutor)
	if err := registerBuiltinSteps(registry); err != nil {
		panic(err)
	}
	if err := dockerstep.RegisterExecutor(executors); err != nil {
		panic(err)
	}
	if err := devenvstep.RegisterExecutor(executors); err != nil {
		panic(err)
	}
	if err := sshstep.RegisterExecutor(executors); err != nil {
		panic(err)
	}
	environments := envload.NewDefaultResolver()
	return newRootCmd(dependencies{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr,
		cwd: os.Getwd, environment: environments,
		homeDir: os.UserHomeDir, configDir: os.UserConfigDir, registry: registry, executors: executors, plugins: plugins,
		elevatedExecutor: elevation.NewExecutor(),
		agentLookPath:    exec.LookPath,
		executable:       os.Executable,
		loader:           defaultWorkflowLoader(plugins), providers: defaultProviderRegistry(), isInteractive: interactive,
		now: time.Now, waitUntil: workflowschedule.Wait,
		getenv:         os.Getenv,
		openEditor:     openWorkflowEditor(os.Getenv),
		confirm:        tui.Confirm,
		selectMany:     tui.SelectMany,
		selectWorkflow: tui.SelectWithIntentConfig,
		viewText:       tui.ViewText,
	})
}

func registerBuiltinSteps(registry *step.Registry) error {
	for _, register := range []func(*step.Registry) error{
		formstep.Register, inputstep.Register, passwordstep.Register, choice.Register, datestep.Register, pathstep.Register, review.Register, tablestep.Register, dashboardstep.Register,
		confirm.Register, assertstep.Register, checkstep.Register, printstep.Register, setstep.Register, transformstep.Register, templatestep.Register, importvarsstep.Register, decodestep.Register, jsonpathstep.Register, editstep.Register, markdowneditstep.Register, textstep.Register, extractstep.Register, semverstep.Register, httpstep.Register, tcpprobestep.Register, filestep.Register, scaffoldstep.Register, tempstep.Register, globstep.Register, watchstep.Register, cachestep.Register, changedstep.Register, requiretoolstep.Register,
		dockerstep.Register, gitstep.Register, githubprstep.Register, githubactionsstep.Register, githubreleasestep.Register, keyvaluestep.Register, luastep.Register, logwaitstep.Register, multiplexerstep.Register, timestep.Register, shell.Register, processstep.Register, devenvstep.RegisterTask,
		runworkflowstep.Register, logstep.Register, tlsstep.Register,
	} {
		if err := register(registry); err != nil {
			return err
		}
	}
	return nil
}

func workflowEngine(deps dependencies) *engine.Engine {
	return engine.New(
		deps.registry,
		engine.WithExecutors(deps.executors),
		engine.WithElevatedExecutor(deps.elevatedExecutor),
		engine.WithWorkflowInvoker(commandWorkflowInvoker{deps: deps}),
		engine.WithBackgroundControl(observe.NewControl(nil)),
	)
}

func newRootCmd(deps dependencies) *cobra.Command {
	if deps.workflowCache == nil {
		deps.workflowCache = &workflowInvocationCache{}
	}
	if deps.registry == nil {
		deps.registry = step.NewRegistry()
	}
	if deps.executors == nil {
		deps.executors = executor.NewRegistry()
	}
	if deps.plugins == nil {
		deps.plugins = plugin.NewManager(plugin.Config{CWD: deps.cwd, HomeDir: deps.homeDir, ConfigDir: deps.configDir, CacheDir: deps.cacheDir, Stderr: deps.stderr, HostVersion: version, HTTPClient: deps.httpClient})
	}
	deps.registry.SetResolver(deps.plugins.ResolveStep)
	deps.registry.SetOutputSchemaResolver(deps.plugins.ResolveOutputSchema)
	deps.executors.SetResolver(deps.plugins.ResolveExecutor)
	if deps.loader == nil {
		deps.loader = defaultWorkflowLoader(deps.plugins)
	}
	if deps.providers == nil {
		deps.providers = defaultProviderRegistry()
	}
	if deps.isInteractive == nil {
		deps.isInteractive = interactive
	}
	if deps.agentLookPath == nil {
		deps.agentLookPath = exec.LookPath
	}
	if deps.executable == nil {
		deps.executable = os.Executable
	}
	if deps.now == nil {
		deps.now = time.Now
	}
	if deps.waitUntil == nil {
		deps.waitUntil = workflowschedule.Wait
	}
	if deps.getenv == nil {
		deps.getenv = os.Getenv
	}
	if deps.openEditor == nil {
		deps.openEditor = openWorkflowEditor(deps.getenv)
	}
	if deps.confirm == nil {
		deps.confirm = tui.Confirm
	}
	if deps.selectMany == nil {
		deps.selectMany = tui.SelectMany
	}
	if deps.selectWorkflow == nil {
		deps.selectWorkflow = tui.SelectWithIntentConfig
	}
	if deps.viewText == nil {
		deps.viewText = tui.ViewText
	}
	debug := false
	deps.debug = &debug
	configuration := &localConfiguration{}
	var defaultRun runWorkflowConfig
	root := &cobra.Command{
		Use:           "wuko",
		Short:         "Run trusted YAML workflows",
		Long:          "Run trusted YAML workflows.\n\nWith a default workflow in wuko.yml, bare wuko runs it and accepts the flags of `wuko run`.",
		Version:       fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, date),
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			if preset := configuration.document.Default; preset != nil {
				args := []string{string(preset.Workflow)}
				if preset.Target != "" {
					args = append(args, string(preset.Target))
				}
				return dispatchRun(command, deps, args, defaultRun)
			}
			return runWorkflowPicker(command, deps)
		},
	}
	root.SetIn(deps.stdin)
	root.SetOut(deps.stdout)
	root.SetErr(deps.stderr)
	addRunFlags(root, &defaultRun)
	// Bare wuko accepts run flags only with a default workflow, so keep them out of the
	// root help and completion; `wuko run --help` documents them.
	root.Flags().VisitAll(func(flag *pflag.Flag) { flag.Hidden = true })
	root.PersistentFlags().String("config", "", "read CLI configuration from a YAML file instead of the current directory")
	root.PersistentFlags().Bool("no-config", false, "ignore CLI configuration, including the default workflow")
	_ = root.MarkPersistentFlagFilename("config", "yaml", "yml")
	root.PersistentFlags().Bool("frozen-lockfile", false, "require existing local plugin pins without modifying wuko.lock")
	root.PersistentFlags().StringArray("log", nil, "configure a log handler (NAME.FIELD=VALUE; repeatable)")
	root.PersistentFlags().String("worker-log-config", "", "configuration origin for a resource worker")
	_ = root.PersistentFlags().MarkHidden("worker-log-config")
	root.PersistentFlags().BoolVar(&debug, "debug", false, "trace workflow loading, validation, and execution to stderr (may expose non-secret configuration)")
	root.PersistentFlags().StringArray("env-loader", nil, "load the invocation environment with auto, none, mise, asdf, or direnv (repeatable)")
	_ = root.RegisterFlagCompletionFunc("env-loader", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{envload.LoaderAuto, envload.LoaderNone, envload.LoaderMise, envload.LoaderASDF, envload.LoaderDirenv}, cobra.ShellCompDirectiveNoFileComp
	})
	root.AddCommand(newRunCmd(deps), newUICmd(deps), newListCmd(deps), newTreeCmd(deps), newValidateCmd(deps), newAgentCmd(deps), newShimCmd(deps), newGitCmd(deps), newServiceCmd(deps), newInstallCmd(deps), newUninstallCmd(deps), newMarketplaceCmd(deps), newPluginCmd(deps), newCompletionCmd(), newScriptSDKCmd(deps))
	root.AddCommand(newReferenceCmd())
	configureHelp(root)
	registerWorkflowFlagCompletions(root)
	wrapPluginTeardown(root, deps.plugins)
	wrapLocalConfiguration(root, configuration, deps)
	return root
}

func defaultWorkflowLoader(plugins *plugin.Manager) *workflow.Loader {
	if plugins == nil {
		return workflow.NewLoader(nil)
	}
	return workflow.NewLoader(nil, workflow.WithPluginHelpers(plugins), workflow.WithPluginActions(plugins), workflow.WithPluginResolver(plugins))
}

func wrapPluginTeardown(command *cobra.Command, manager *plugin.Manager) {
	if command.Annotations[referenceAnnotation] == "true" {
		return
	}
	if command.RunE != nil {
		run := command.RunE
		command.RunE = func(command *cobra.Command, args []string) (runErr error) {
			frozen, _ := command.Flags().GetBool("frozen-lockfile")
			command.SetContext(workflow.ContextWithPluginLockPolicy(command.Context(), workflow.PluginLockPolicy{Frozen: frozen}))
			defer func() {
				teardownCtx, cancel := context.WithTimeout(context.WithoutCancel(command.Context()), 10*time.Second)
				defer cancel()
				runErr = errors.Join(runErr, manager.Close(teardownCtx, pluginStopReason(runErr)))
			}()
			return runWithLogging(command, manager, func() error { return run(command, args) })
		}
	}
	for _, child := range command.Commands() {
		wrapPluginTeardown(child, manager)
	}
}

func pluginStopReason(runErr error) string {
	if errors.Is(runErr, context.Canceled) {
		return "canceled"
	}
	if runErr != nil {
		return "failed"
	}
	return "completed"
}

func defaultProviderRegistry() *provider.Registry {
	registry := &provider.Registry{}
	for _, item := range []provider.Provider{provider.NewGitHub(), provider.NewGit()} {
		if err := registry.Register(item); err != nil {
			panic(err)
		}
	}
	return registry
}

func runWorkflowPicker(command *cobra.Command, deps dependencies) error {
	cwd, home, config, err := directories(deps)
	if err != nil {
		return err
	}
	reporter := diagnosticsFor(command, deps, cwd)
	diagnostic.Emit(reporter, diagnostic.Event{Phase: diagnostic.PhaseInvocation, Status: diagnostic.StatusStarted, Message: "workflow picker", Attributes: []diagnostic.Attribute{diagnostic.Attr("run_dir", cwd)}})
	allSources, warnings, err := discoverWorkflowPickerSources(cwd, home, config, reporter)
	if err != nil {
		return err
	}
	if err := writeDiscoveryWarnings(command.ErrOrStderr(), warnings); err != nil {
		return err
	}
	discovered := len(allSources)
	sources := slices.DeleteFunc(slices.Clone(allSources), func(source workflow.Source) bool { return !source.Invokable })
	if !deps.isInteractive(command.InOrStdin()) {
		for _, source := range sources {
			if err := writeWorkflowSource(command.OutOrStdout(), source); err != nil {
				return err
			}
		}
		return nil
	}
	pickerState, stateErr := loadWorkflowPickerState(command.Context(), config)
	if stateErr != nil {
		fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot load workflow picker state: %v\n", stateErr)
	}
	if stateErr == nil && pickerState.reconcile(allSources) {
		if err := saveWorkflowPickerState(command.Context(), config, pickerState); err != nil {
			fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot save workflow picker state: %v\n", err)
		}
	}
	if len(sources) == 0 {
		if discovered > 0 {
			fmt.Fprint(command.OutOrStdout(), noInvokableWorkflowsHelp)
			return nil
		}
		if len(warnings) > 0 {
			fmt.Fprint(command.OutOrStdout(), noValidWorkflowsHelp)
			return nil
		}
		fmt.Fprint(command.OutOrStdout(), noWorkflowsHelp)
		return nil
	}

	sortMode := pickerState.sortMode()
	navigation := workflowPickerNavigation{allowScopeToggle: true}
	notice := discoveryWarningNotice(warnings)
	addNotice := func(message string) {
		if notice == "" {
			notice = message
			return
		}
		notice += "; " + message
	}
	refresh := func() bool {
		refreshed, refreshWarnings, refreshErr := discoverWorkflowPickerSources(cwd, home, config, reporter)
		if refreshErr != nil {
			addNotice("refresh failed: " + refreshErr.Error())
			return false
		}
		if warningErr := writeDiscoveryWarnings(command.ErrOrStderr(), refreshWarnings); warningErr != nil {
			addNotice("cannot write discovery warnings: " + warningErr.Error())
		}
		if message := discoveryWarningNotice(refreshWarnings); message != "" {
			addNotice(message)
		}
		sources = slices.DeleteFunc(slices.Clone(refreshed), func(source workflow.Source) bool { return !source.Invokable })
		discovered = len(refreshed)
		if pickerState.reconcile(refreshed) {
			if saveErr := saveWorkflowPickerState(command.Context(), config, pickerState); saveErr != nil {
				addNotice("cannot save picker state: " + saveErr.Error())
			}
		}
		if len(sources) == 0 {
			if discovered > 0 {
				fmt.Fprint(command.OutOrStdout(), noInvokableWorkflowsHelp)
			} else if len(refreshWarnings) > 0 {
				fmt.Fprint(command.OutOrStdout(), noValidWorkflowsHelp)
			} else {
				fmt.Fprint(command.OutOrStdout(), noWorkflowsHelp)
			}
			return true
		}
		return false
	}
	resumeAfterReturn := func(source workflow.Source, observer *returnDestinationObserver, runErr error) (bool, error) {
		if !observer.requested(workflow.ReturnDestinationPicker) {
			return false, runErr
		}
		if errors.Is(runErr, context.Canceled) {
			return false, runErr
		}
		if command.Context().Err() != nil {
			return false, errors.Join(runErr, command.Context().Err())
		}
		if runErr != nil {
			addNotice(fmt.Sprintf("workflow %s failed: %v", workflowDisplayName(source), runErr))
		}
		// The finished run keeps its plugin declarations and lifecycles to itself: the next
		// selection declares its own sources, and a stateful plugin starts fresh for it.
		if resetErr := resetWorkflowPickerPlugins(command.Context(), deps, runErr); resetErr != nil {
			addNotice("plugin teardown failed: " + resetErr.Error())
		}
		navigation.active = ""
		return !refresh(), nil
	}
	for {
		title := fmt.Sprintf("Workflows (sort: %s)", sortMode)
		selection, err := navigation.selectWorkflow(command, deps, sources, pickerState, sortMode, title, notice)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		notice = ""
		source, ok := selection.Option.Value.(workflow.Source)
		if !ok {
			return fmt.Errorf("workflow selection did not contain a workflow")
		}
		diagnostic.Emit(reporter, diagnostic.Event{Phase: diagnostic.PhaseSelection, Status: diagnostic.StatusSucceeded, Location: diagnostic.Location{Source: source.Path}, Message: workflowDisplayName(source)})
		switch selection.Intent {
		case tui.SelectionPrimary:
			returnObserver := &returnDestinationObserver{}
			runErr := runWorkflow(command, deps, nil, runWorkflowConfig{workflowFile: source.Path, remoteLocator: source.Locator, targetName: source.Target, returnObserver: returnObserver, replaceProcess: true})
			if runErr == nil {
				pickerState.markRecent(workflowPickerSourcePath(source))
				if err := saveWorkflowPickerState(command.Context(), config, pickerState); err != nil {
					fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot save workflow picker state: %v\n", err)
				}
			}
			if runErr == nil && processReplacementFrom(command.Context()).requested() {
				// The workflow's final step takes over the process once the command returns.
				return nil
			}
			resume, err := resumeAfterReturn(source, returnObserver, runErr)
			if !resume {
				return err
			}
		case tui.SelectionUI:
			if !source.HasForm {
				notice = fmt.Sprintf("workflow %s does not declare a form", workflowDisplayName(source))
				continue
			}
			returnObserver := &returnDestinationObserver{}
			runErr := runWorkflowUI(command, deps, nil, uiWorkflowConfig{workflowFile: source.Path, remoteLocator: source.Locator, targetName: source.Target, returnObserver: returnObserver})
			if runErr == nil {
				pickerState.markRecent(workflowPickerSourcePath(source))
				if err := saveWorkflowPickerState(command.Context(), config, pickerState); err != nil {
					fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot save workflow picker state: %v\n", err)
				}
			}
			resume, err := resumeAfterReturn(source, returnObserver, runErr)
			if !resume {
				return err
			}
		case tui.SelectionMarketplace:
			if source.MarketplaceURL == "" {
				notice = fmt.Sprintf("workflow %s was not installed from a marketplace", workflowDisplayName(source))
				continue
			}
			openURL := deps.openURL
			if openURL == nil {
				openURL = openBrowser
			}
			if err := openURL(source.MarketplaceURL); err != nil {
				notice = err.Error()
			}
		case tui.SelectionReinstall:
			reinstall := deps.reinstallWorkflow
			if reinstall == nil {
				reinstall = func(command *cobra.Command, source workflow.Source) error {
					return reinstallMarketplaceWorkflow(command, deps, source)
				}
			}
			if err := reinstall(command, source); err != nil {
				addNotice(err.Error())
				continue
			}
			if refresh() {
				return nil
			}
		case tui.SelectionEditor:
			if source.Locator != "" {
				addNotice("remote workflows cannot be edited in place")
				continue
			}
			if err := deps.openEditor(command.Context(), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr(), source.Path); err != nil {
				addNotice(err.Error())
			}
			if refresh() {
				return nil
			}
		case tui.SelectionTogglePin:
			pickerState.togglePinned(workflowPickerSourcePath(source))
			if err := saveWorkflowPickerState(command.Context(), config, pickerState); err != nil {
				fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot save workflow picker state: %v\n", err)
			}
		case tui.SelectionToggleSort:
			if sortMode == workflowPickerSortName {
				sortMode = workflowPickerSortRecent
			} else {
				sortMode = workflowPickerSortName
			}
			pickerState.Sort = sortMode.String()
			if err := saveWorkflowPickerState(command.Context(), config, pickerState); err != nil {
				fmt.Fprintf(command.ErrOrStderr(), "Warning: cannot save workflow picker state: %v\n", err)
			}
		case tui.SelectionValidate, tui.SelectionTree, tui.SelectionDryRun:
			title, content, failed := runWorkflowPickerInspection(command, deps, source, selection.Intent)
			if err := deps.viewText(command.Context(), command.InOrStdin(), command.OutOrStdout(), tui.TextViewerConfig{Title: title, Content: content, Failed: failed}); err != nil {
				if errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}
		default:
			target := ""
			if source.Target != "" {
				target = " " + shellQuote(source.Target)
			}
			if source.Locator != "" {
				fmt.Fprintf(command.OutOrStdout(), "wuko run %s%s\n", shellQuote(source.Locator), target)
				return nil
			}
			if source.Effective {
				fmt.Fprintf(command.OutOrStdout(), "wuko run %s%s\n", shellQuote(source.Name), target)
				return nil
			}
			fmt.Fprintf(command.OutOrStdout(), "wuko run --file %s%s\n", shellQuote(source.Path), target)
			return nil
		}
	}
}

func discoverWorkflowPickerSources(cwd, home, config string, reporter diagnostic.Reporter) ([]workflow.Source, []workflow.DiscoveryWarning, error) {
	discoveryStarted := time.Now()
	diagnostic.Emit(reporter, diagnostic.Event{Phase: diagnostic.PhaseDiscovery, Status: diagnostic.StatusStarted, Time: discoveryStarted, Message: "discovering workflows"})
	sources, warnings, err := workflow.DiscoverForBrowsing(cwd, home, config)
	if err != nil {
		diagnostic.Emit(reporter, diagnostic.Event{Phase: diagnostic.PhaseDiscovery, Status: diagnostic.StatusFailed, Duration: time.Since(discoveryStarted), Error: err})
		return nil, nil, err
	}
	blocked := make(map[string]bool)
	for _, warning := range warnings {
		if warning.Source.Effective {
			blocked[warning.Source.Name] = true
		}
	}
	sources = slices.DeleteFunc(sources, func(source workflow.Source) bool { return blocked[source.Name] })
	discovered := len(sources)
	diagnostic.Emit(reporter, diagnostic.Event{Phase: diagnostic.PhaseDiscovery, Status: diagnostic.StatusSucceeded, Duration: time.Since(discoveryStarted), Attributes: []diagnostic.Attribute{diagnostic.Attr("workflows", fmt.Sprint(discovered))}})
	return sources, warnings, nil
}

func runWorkflowPickerInspection(command *cobra.Command, deps dependencies, source workflow.Source, intent tui.SelectionIntent) (string, string, bool) {
	var output bytes.Buffer
	previousOut, previousErr := command.OutOrStdout(), command.ErrOrStderr()
	command.SetOut(&output)
	command.SetErr(&output)
	defer command.SetOut(previousOut)
	defer command.SetErr(previousErr)

	label := workflowDisplayName(source)
	var title string
	var err error
	switch intent {
	case tui.SelectionValidate:
		title = "Validate — " + label
		err = validateWorkflowSources(command, deps, nil, validateWorkflowConfig{sources: []workflow.Source{source}})
	case tui.SelectionTree:
		title = "Tree — " + label
		err = renderWorkflowTree(command, deps, nil, treeWorkflowConfig{workflowFile: source.Path, remoteLocator: source.Locator, targetName: source.Target})
	case tui.SelectionDryRun:
		title = "Dry run — " + label
		err = runWorkflow(command, deps, nil, runWorkflowConfig{workflowFile: source.Path, remoteLocator: source.Locator, targetName: source.Target, dryRun: true})
	default:
		title = "Inspect — " + label
		err = fmt.Errorf("unsupported workflow inspection")
	}
	if resetErr := resetWorkflowPickerPlugins(command.Context(), deps, err); resetErr != nil {
		err = errors.Join(err, fmt.Errorf("plugin teardown failed: %w", resetErr))
	}
	if err != nil {
		if output.Len() > 0 && !strings.HasSuffix(output.String(), "\n") {
			output.WriteByte('\n')
		}
		cwd, _ := deps.cwd()
		if !tui.WriteValidation(&output, err, cwd) {
			fmt.Fprintf(&output, "Error: %v\n", err)
		}
	}
	return title, output.String(), err != nil
}

func workflowPickerOption(source workflow.Source) tui.Option {
	return workflowPickerOptionWithState(source, false, false)
}

func writeWorkflowSource(writer io.Writer, source workflow.Source) error {
	if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s", source.Name, source.Scope, source.Description, source.Path); err != nil {
		return err
	}
	if dependencies := workflowDependencySummary(source.DependsOn); dependencies != "" {
		if _, err := fmt.Fprintf(writer, "\t%s", dependencies); err != nil {
			return err
		}
	}
	if !source.Invokable {
		if _, err := fmt.Fprint(writer, "\tnot directly invokable"); err != nil {
			return err
		}
	}
	if source.Target != "" {
		if _, err := fmt.Fprintf(writer, "\ttarget %s", source.Target); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(writer)
	return err
}

func workflowDependencySummary(dependencies map[string]string) string {
	if len(dependencies) == 0 {
		return ""
	}
	items := make([]string, 0, len(dependencies))
	for _, alias := range slices.Sorted(maps.Keys(dependencies)) {
		name := dependencies[alias]
		if alias == name {
			items = append(items, name)
			continue
		}
		items = append(items, alias+"="+name)
	}
	return "depends on " + strings.Join(items, ", ")
}

func debugFor(command *cobra.Command, deps dependencies, runDir string) diagnostic.Reporter {
	if deps.debug == nil || !*deps.debug {
		return nil
	}
	return tui.NewDebug(command.ErrOrStderr(), runDir).Report
}

func shellQuote(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return !(r == '_' || r == '-' || r == '.' || r == '/' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) == -1 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func directories(deps dependencies) (string, string, string, error) {
	cwd, err := deps.cwd()
	if err != nil {
		return "", "", "", fmt.Errorf("finding current directory: %w", err)
	}
	home, err := deps.homeDir()
	if err != nil {
		return "", "", "", fmt.Errorf("finding home directory: %w", err)
	}
	config, err := deps.configDir()
	if err != nil {
		return "", "", "", fmt.Errorf("finding user config directory: %w", err)
	}
	return cwd, home, config, nil
}

func interactive(reader io.Reader) bool {
	file, ok := reader.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func colorEnabled(writer io.Writer) bool {
	if _, disabled := os.LookupEnv("NO_COLOR"); disabled || os.Getenv("TERM") == "dumb" {
		return false
	}
	file, ok := writer.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func parseVars(ctx context.Context, baseDir string, files, values []string) (map[string]any, error) {
	result, err := variablefile.LoadFiles(ctx, baseDir, files)
	if err != nil {
		return nil, err
	}
	overrides, err := parseVarOverrides(values)
	if err != nil {
		return nil, err
	}
	maps.Copy(result, overrides)
	return result, nil
}

func parseVarOverrides(values []string) (map[string]any, error) {
	result := make(map[string]any, len(values))
	for _, entry := range values {
		key, raw, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid variable %q; expected key=value", entry)
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil || hasMoreJSON(decoder) {
			value = raw
		}
		result[key] = value
	}
	return result, nil
}

func hasMoreJSON(decoder *json.Decoder) bool {
	var extra any
	return decoder.Decode(&extra) != io.EOF
}

func parseEnv(values []string) (map[string]string, error) {
	result := make(map[string]string, len(values))
	for _, entry := range values {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !workflow.ValidEnvironmentName(key) {
			return nil, fmt.Errorf("invalid environment override %q; expected KEY=value", entry)
		}
		result[key] = value
	}
	return result, nil
}
