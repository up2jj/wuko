# Workflow services

[Back to the CLI guide](cli.md)

`wuko service` installs a local workflow as a native service. Linux uses systemd and macOS uses
launchd. The manager runs the installed Wuko binary with the specified YAML file.

## Run at login

Run these commands as the account that will execute the workflow.

```sh
wuko service install backup --scope user --file ./backup.yaml
wuko service status backup
wuko service stop backup
wuko service start backup
wuko service uninstall backup
```

`user` is the default scope. On Linux the unit starts with the per-user systemd manager,
normally at login. Linux accounts with lingering can also have their user manager start at boot
and survive logout. On macOS the LaunchAgent starts at graphical login. Installation without
a graphical session prepares the agent for the next login when the per-user domain is available.

## Run at system startup

Use a trusted Wuko installation and an existing non-root account that can execute Wuko, read the
workflow, and enter its working directory. Use your installed binary's absolute path in place of
`/usr/local/bin/wuko` if it differs.

```sh
sudo /usr/local/bin/wuko service install backup --scope system \
  --run-as backup --file /srv/backup/backup.yaml
wuko service status backup --scope system
sudo /usr/local/bin/wuko service stop backup --scope system
sudo /usr/local/bin/wuko service start backup --scope system
sudo /usr/local/bin/wuko service uninstall backup --scope system
```

The system unit or LaunchDaemon can run before login. Installation and other changes require
administrator privileges. The workflow runs as the account selected by `--run-as`.

## Workflow inputs and schedule

The service uses the workflow's directory as its working directory. Set `--workdir` if it needs
another directory and `--target` to select a workflow target. Relative paths in the install
command are resolved at installation. The installed definition records an absolute binary path.
Use `--executable` to specify a stable installed path if your package manager exposes a
versioned executable path.

Wuko runs without a terminal using the service account's environment. Supply workflow inputs
through files, defaults, or providers available to that account. The manager's `PATH` can differ
from an interactive shell. Use absolute paths or the workflow's environment configuration for
tools installed outside it.

Put a recurring schedule in YAML using [`cron`](execution.md#scheduled-runs). A workflow
with `cron` stays alive between attempts and reports individual failures to its logs. A workflow
with an active [`observe`](workflow-control.md#observe) waits for events. A workflow that
finishes successfully runs once per activation. The manager retries when the Wuko process fails.
Stopping an active run by way of the manager uses Wuko's
[graceful shutdown](graceful-shutdown.md).

## Manage services and read logs

- `install` writes the service definition, enables autostart, and requests activation when its
  manager is available. A macOS session can defer launching a registered agent. Installing the same
  definition again preserves the current autostart
  and process state. To change the definition, uninstall it and install it again with the new options.
- `stop` stops the current process and disables autostart across logins and reboots. `start`
  enables autostart again and starts the process.
- `status` shows the installed definition, the manager's state, and where to find logs.
  The manager reports the Wuko process state. See the workflow logs for the outcome of an individual
  scheduled run.
- `uninstall` stops and removes the managed configuration. The workflow and its logs remain on
  disk. Wuko reports a conflict if it encounters a foreign or edited definition at the same path.

For service `backup` on Linux, use `journalctl --user -u wuko-backup.service` in user scope and
`journalctl -u wuko-backup.service` in system scope. On macOS look for
`com.wuko.workflow.backup.*.log` under `~/Library/Logs/Wuko` or `/var/log/wuko`, respectively.
System log filenames include the runtime UID.
