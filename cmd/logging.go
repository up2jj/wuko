package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/up2jj/wuko/diagnostic"
	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/yamlstrict"
	"github.com/up2jj/wuko/logging"
	"github.com/up2jj/wuko/plugin"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/reporter"
	"github.com/up2jj/wuko/workflow"
)

type synchronizedStream struct {
	mu     *sync.Mutex
	writer io.Writer
}

func (w synchronizedStream) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

// Capture only the declaring workflow's pins. An inherited destination may
// open another session with different settings, even in a child that has no
// plugin steps or plugin declarations of its own.
type workflowLogPlugins struct {
	manager *plugin.Manager
	sources map[string]workflow.ResolvedPluginSource
}

func (p workflowLogPlugins) PrepareLog(ctx context.Context, kind string, with map[string]any) (func(context.Context) (sdk.LogHandlerSession, error), error) {
	return p.manager.PrepareLog(workflow.ContextWithResolvedPlugins(ctx, p.sources), kind, with)
}

// Plugin declarations in CLI configuration are scoped to log handlers.
// They must not implicitly authorize plugin steps in an unrelated workflow.
type globalPlugins struct {
	manager      *plugin.Manager
	dir          string
	declarations map[string]workflow.PluginSource
}

func (g globalPlugins) PrepareLog(ctx context.Context, kind string, with map[string]any) (func(context.Context) (sdk.LogHandlerSession, error), error) {
	ns, _, _ := strings.Cut(kind, ".")
	source, ok := g.declarations[ns]
	if !ok {
		return nil, fmt.Errorf("missing plugins.%s in CLI configuration", ns)
	}
	ctx = workflow.ContextWithPluginLockPolicy(ctx, workflow.PluginLockPolicy{Frozen: true})
	sources, err := g.manager.ResolvePluginSources(ctx, workflow.PluginOrigin{Dir: g.dir}, map[string]workflow.PluginSource{ns: source})
	if err != nil {
		return nil, err
	}
	return g.manager.PrepareLog(workflow.ContextWithResolvedPlugins(ctx, sources), kind, with)
}

func runWithLogging(cmd *cobra.Command, m *plugin.Manager, run func() error) (err error) {
	cfg, _ := cmd.Context().Value(localConfigurationKey{}).(*localConfiguration)
	if cfg == nil || cmd.CommandPath() == "wuko plugin lock" || cmd.Name() == "help" {
		return run()
	}
	flags := cmd.Flags()
	dry, _ := flags.GetBool("dry-run")
	if !dry && (optionProvided(cmd, "cpus") || optionProvided(cmd, "memory")) {
		return run()
	}
	doc, path := cfg.document, cfg.path
	if origin, _ := flags.GetString("worker-log-config"); origin != "" {
		data, err := os.ReadFile(origin)
		if err != nil {
			return err
		}
		if err = yamlstrict.Decode(data, &doc); err != nil {
			return err
		}
		path = origin
	}
	raw, _ := flags.GetStringArray("log")
	overrides, err := logging.Overrides(raw)
	if err != nil {
		return err
	}
	out, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	// Keep terminal descriptors intact for commands that use a TTY.
	var mu sync.Mutex
	if _, ok := out.(*os.File); !ok {
		out = synchronizedStream{&mu, out}
		cmd.SetOut(out)
	}
	if _, ok := stderr.(*os.File); !ok {
		stderr = synchronizedStream{&mu, stderr}
		cmd.SetErr(stderr)
	}
	format, _ := flags.GetString("format")
	report, _ := flags.GetString("report-json")
	redirect := report == "-" || format == "json" || format == "yaml"
	opt := logging.Options{
		RedirectStdout: redirect, Stdout: out, Stderr: stderr, Overrides: overrides, DryRun: dry,
		GlobalPlugins: globalPlugins{m, filepath.Dir(path), doc.Plugins},
		WorkflowPlugins: func(ctx context.Context) logging.Plugins {
			return workflowLogPlugins{m, workflow.ResolvedPluginsFromContext(ctx)}
		},
	}
	scope, err := logging.New(cmd.Context(), doc.Logging, opt)
	if err != nil {
		return err
	}
	cmd.SetContext(logging.WithScope(cmd.Context(), scope))
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(cmd.Context()), 10*time.Second)
		defer cancel()
		if err == nil {
			for _, name := range scope.UnusedOverrides() {
				fmt.Fprintf(stderr, "Warning: --log %s matches no declared handler\n", name)
			}
		}
		err = errors.Join(err, scope.Close(ctx))
	}()
	return run()
}

func diagnosticsFor(command *cobra.Command, deps dependencies, dir string) diagnostic.Reporter {
	debug := debugFor(command, deps, dir)
	scope := logging.FromContext(command.Context())
	if !scope.Accepts(logging.Diagnostic) {
		return debug
	}
	return func(e diagnostic.Event) { diagnostic.Emit(debug, e); scope.Diagnostic(e) }
}

// Observe failures before the engine emits any lifecycle records.
func logObserver(cmd *cobra.Command) reporter.Reporter {
	scope := logging.FromContext(cmd.Context())
	failed := false
	failure := func(event, name, id string, status engine.ExecutionStatus, attrs map[string]any) {
		if failed || !scope.Accepts(logging.Reporter) {
			return
		}
		failed = true
		level := "error"
		if status == engine.StatusCanceled {
			level = "warn"
		}
		attrs["event"], attrs["status"] = event, string(status)
		scope.Event(sdk.LogRecord{Level: level, Source: logging.Reporter, Message: event, WorkflowName: name, InvocationID: id, Attrs: attrs})
	}
	return reporter.Funcs{
		ProgressFunc: func(e engine.ProgressEvent) {
			if e.Kind == engine.WorkflowFinished && e.Depth == 0 && e.Status.Unsuccessful() {
				failed = true
			}
		},
		DiagnosticFunc: func(e diagnostic.Event) {
			scope.Diagnostic(e)
			if e.Phase == diagnostic.PhaseSchedule {
				if e.Status == diagnostic.StatusDetail {
					failed = false
				}
				if e.Status == diagnostic.StatusFailed {
					failure("schedule_failed", e.WorkflowName, string(e.InvocationID), engine.StatusFailed, map[string]any{})
				}
			}
		},
		FinishFunc: func(_ context.Context, o reporter.Outcome) error {
			if !o.DryRun && o.Status.Unsuccessful() {
				failure("invocation_finished", o.WorkflowName, string(o.InvocationID), o.Status, map[string]any{"duration_ms": o.Duration.Milliseconds()})
			}
			return nil
		},
	}
}
