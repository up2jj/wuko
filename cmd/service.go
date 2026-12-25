package cmd

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/up2jj/wuko/service"
)

func newServiceCmd(deps dependencies) *cobra.Command {
	command := &cobra.Command{
		Use: "service", Short: "Run workflows as systemd, OpenRC or launchd services", Args: cobra.NoArgs,
		Example: "  wuko service install backup --file ./backup.yaml\n  wuko service status backup",
	}
	command.AddCommand(newServiceInstallCmd(deps))
	for _, action := range []struct {
		name, short string
	}{
		{"start", "Start a service and enable its autostart"},
		{"stop", "Stop a service and disable its autostart until start"},
		{"status", "Show installation, runtime and autostart status"},
		{"uninstall", "Stop and remove a Wuko-managed service"},
	} {
		command.AddCommand(newServiceActionCmd(action.name, action.short))
	}
	return command
}

func newServiceInstallCmd(deps dependencies) *cobra.Command {
	var scope, backend string
	var options service.Options
	command := &cobra.Command{
		Use: "install SERVICE", Short: "Install and start a service for a local workflow", Args: cobra.ExactArgs(1),
		Example: "  wuko service install backup --file ./backup.yaml\n  wuko service install backup --scope system --run-as backup --file /srv/backup/backup.yaml",
		RunE: func(command *cobra.Command, args []string) error {
			manager, err := service.NewWithBackend(service.Scope(scope), backend)
			if err != nil {
				return err
			}
			if options.Workflow == "" || options.Workflow == "-" {
				return fmt.Errorf("--file must name a local workflow file")
			}
			if options.Executable == "" {
				options.Executable, err = deps.executable()
				if err != nil {
					return fmt.Errorf("finding Wuko executable: %w", err)
				}
			}
			for _, path := range []*string{&options.Workflow, &options.Executable, &options.WorkingDir} {
				if *path != "" && !filepath.IsAbs(*path) {
					*path, err = filepath.Abs(*path)
					if err != nil {
						return fmt.Errorf("resolving service path: %w", err)
					}
				}
			}
			installed, err := manager.Install(command.Context(), args[0], options)
			if err != nil {
				return err
			}
			state := "installed (autostart enabled)"
			switch {
			case installed.Existing:
				state = "already installed"
			case installed.Pending && installed.Backend == "openrc":
				state = "installed (autostart enabled, activation unconfirmed until the next OpenRC user session)"
			case installed.Pending:
				state = "installed, waiting for a graphical login"
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "%s (%s, %s): %s at %s\n", args[0], scope, installed.Backend, state, installed.Path)
			if err == nil && installed.Pending && installed.Backend == "openrc" {
				_, err = fmt.Fprintf(command.OutOrStdout(), "Start an OpenRC user session with XDG_RUNTIME_DIR set, then run wuko service status %s.\n", args[0])
			}
			return err
		},
	}
	addServiceFlags(command, &scope, &backend)
	command.Flags().StringVar(&options.Workflow, "file", "", "local workflow YAML file (required)")
	command.Flags().StringVar(&options.WorkingDir, "workdir", "", "working directory (defaults to the workflow file's directory)")
	command.Flags().StringVar(&options.Target, "target", "", "workflow target")
	command.Flags().StringVar(&options.RunAs, "run-as", "", "existing non-root account for a system service")
	command.Flags().StringVar(&options.Executable, "executable", "", "path to the installed Wuko executable (defaults to this binary)")
	_ = command.MarkFlagRequired("file")
	_ = command.MarkFlagFilename("file", "yaml", "yml")
	_ = command.MarkFlagDirname("workdir")
	_ = command.MarkFlagFilename("executable")
	markCLIOnly(command, "file", "workdir", "target", "run-as", "executable")
	return command
}

func newServiceActionCmd(action, short string) *cobra.Command {
	var scope, backend string
	command := &cobra.Command{
		Use: action + " SERVICE", Short: short, Args: cobra.ExactArgs(1),
		Example: "  wuko service " + action + " backup",
		RunE: func(command *cobra.Command, args []string) error {
			manager, err := service.NewWithBackend(service.Scope(scope), backend)
			if err != nil {
				return err
			}
			name := args[0]
			ctx := command.Context()
			out := command.OutOrStdout()
			var state string
			switch action {
			case "start":
				state, err = "start requested (autostart enabled)", manager.Start(ctx, name)
			case "stop":
				state, err = "stopped (autostart disabled)", manager.Stop(ctx, name)
			case "uninstall":
				state, err = "uninstalled", manager.Uninstall(ctx, name)
			case "status":
				status, err := manager.Status(ctx, name)
				if err != nil && !status.Installed {
					return err
				}
				if !status.Installed {
					_, err := fmt.Fprintf(out, "%s (%s): not installed\n", name, scope)
					return err
				}
				if _, writeErr := fmt.Fprintf(out, "%s (%s): installed at %s\nbackend: %s\n", name, scope, status.Path, status.Backend); writeErr != nil {
					return writeErr
				}
				if status.Native != "" {
					if _, writeErr := fmt.Fprintln(out, status.Native); writeErr != nil {
						return writeErr
					}
				}
				if status.Logs != "" {
					if _, writeErr := fmt.Fprintln(out, "logs:", status.Logs); writeErr != nil {
						return writeErr
					}
				}
				return err
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "%s (%s): %s\n", name, scope, state)
			return err
		},
	}
	addServiceFlags(command, &scope, &backend)
	return command
}

const backendUsage = "service manager (auto, systemd, openrc or launchd)"

func serviceBackends() []string { return []string{"auto", "systemd", "openrc", "launchd"} }

func addServiceFlags(command *cobra.Command, scope, backend *string) {
	command.Flags().StringVar(backend, "backend", "auto", backendUsage)
	markCLIOnly(command, "backend")
	_ = command.RegisterFlagCompletionFunc("backend", cobra.FixedCompletions(serviceBackends(), cobra.ShellCompDirectiveNoFileComp))
	command.Flags().StringVar(scope, "scope", string(service.User), "service scope (user or system)")
	markCLIOnly(command, "scope")
	_ = command.RegisterFlagCompletionFunc("scope", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{string(service.User), string(service.System)}, cobra.ShellCompDirectiveNoFileComp
	})
}
