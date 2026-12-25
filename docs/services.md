# Workflow services

[Back to the CLI guide](cli.md)

`wuko service` installs a local workflow as a native service. Linux supports systemd and
OpenRC, including Alpine Linux. macOS uses launchd. The manager runs the installed Wuko
binary with the specified YAML file.

## Choose a service manager

All five service commands default to `--backend auto`. Wuko looks for an existing definition
with the requested name and scope first. For a new installation it checks which manager is
active. A container with only the command-line tools installed needs a running manager before
Wuko can install a service.

If both Linux managers are active or both contain a definition, select one explicitly.

```sh
wuko service install backup --backend openrc --file ./backup.yaml
wuko service status backup --backend openrc
```

Valid choices are `auto`, `systemd` and `openrc` on Linux, and `auto` and `launchd` on macOS.
Pass `--backend` on the command line. It cannot change an existing service's manager. To
migrate, uninstall the service with its original manager first.

## Run at login

Run these commands as the account that will execute the workflow.

```sh
wuko service install backup --scope user --file ./backup.yaml
wuko service status backup
wuko service stop backup
wuko service start backup
wuko service uninstall backup
```

`user` is the default scope. With systemd the unit starts with the per-user systemd manager,
normally at login. Linux accounts with lingering can also have their user manager start at boot
and survive logout. On macOS the LaunchAgent starts at graphical login. Installation without
a graphical session prepares the agent for the next login when the per-user domain is available.

### OpenRC user sessions

Use [OpenRC user services](https://github.com/OpenRC/openrc/blob/master/user-guide.md#user-services)
with `rc-service --user` and `rc-update --user`. OpenRC 0.62 or newer is recommended.
Wuko installs `wuko-backup` under `$XDG_CONFIG_HOME/rc/init.d` (normally
`~/.config/rc/init.d`). Check the session as the account that will run the workflow.

```sh
rc-status --user -r
rc-service --user wuko-backup status
```

If the system runs OpenRC but the current shell cannot reach a user session, Wuko prepares
the user script and the autostart link for the next OpenRC user session. The default runlevel
is `default`. Wuko also recognizes a literal `rc_default_runlevel` setting in `rc.conf`.
Stopping or uninstalling removes the service from every runlevel.
It leaves login configuration and system services alone.

If activation is unconfirmed, check that your login starts an OpenRC user session and sets
`XDG_RUNTIME_DIR`. A regular shell login alone may be insufficient. Run
`wuko service status backup` from that session. If the definition was saved but autostart
failed, correct the reported problem and run `wuko service start backup`. Without a reachable
session, `stop` can disable autostart but cannot confirm the process has stopped. Retry
`stop` or `uninstall` from the active session to finish.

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

System services can run before login. Installation and other changes require
administrator privileges. The workflow runs as the account selected by `--run-as`.

On OpenRC the script is installed in `/etc/init.d`. Wuko registers it with `rc-update` and
controls it with `rc-service`. It uses `rc_default_runlevel` from `rc.conf` or `rc.conf.d` only
when the host boots with `openrc-init`, and the `default` runlevel otherwise. The user and system scopes can use the same service name.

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

On OpenRC a supervisor in the Wuko binary runs under the service account. It waits five
seconds before restarting a failed `wuko run`. A successful one-shot run reports
`completed`. Use `wuko service start` to run it again. A stop request cancels any pending
restart and allows up to 60 seconds for shutdown. If the supervisor itself is killed,
check the logs and use `wuko service start` to recover. The new supervisor waits for the
interrupted workflow to finish its cleanup before running it again.

Linux workflow [resource limits](cli.md#local-cpu-and-memory-limits) still require systemd.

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

On OpenRC, stdout and stderr go to `~/.config/rc/logs/wuko-backup.log` in user scope
(under `$XDG_CONFIG_HOME` if set) or `/var/log/wuko/wuko-backup.<uid>.log` in system
scope. The adjacent `.success` file records the last successfully completed supervisor PID.

For service `backup` on systemd, use `journalctl --user -u wuko-backup.service` in user scope and
`journalctl -u wuko-backup.service` in system scope. On macOS look for
`com.wuko.workflow.backup.*.log` under `~/Library/Logs/Wuko` or `/var/log/wuko`, respectively.
System log filenames include the runtime UID.
