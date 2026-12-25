// Package service installs Wuko workflows with the host's service manager.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/up2jj/wuko/internal/filelock"
	"github.com/up2jj/wuko/process"
)

type Scope string

const (
	User   Scope = "user"
	System Scope = "system"
)

const stopTimeoutSeconds = 60 // Allow both Wuko's normal cleanup and its shutdown holds.

type Options struct {
	Executable string
	Workflow   string
	WorkingDir string
	Target     string
	RunAs      string
}

type InstallResult struct {
	Backend  string
	Path     string
	Existing bool
	Pending  bool
}

type Status struct {
	Backend   string
	Path      string
	Installed bool
	Native    string
	Logs      string
}

type Manager struct {
	kind   string
	linux  *linuxManagers
	scope  Scope
	uid    int
	dir    string
	native backend
	exec   process.Executor
}

type backend interface {
	names(string) (id, filename string)
	program() string
	render(job, definition) []byte
	checkNew(context.Context, job) error
	prepare(job, definition) error
	start(context.Context, job, bool) (bool, error)
	stop(context.Context, job) error
	status(context.Context, job) (Status, error)
	reload(context.Context) error
}

type job struct {
	openrc bool
	id     string
	path   string
}

type definition struct {
	Options
	account *user.User
}

func (d definition) args() []string {
	args := []string{d.Executable, "run", "--file", d.Workflow, "--reporter", "plain", "--once=false", "--dry-run=false", "--pick=false"}
	if d.Target != "" {
		args = append(args, "--", d.Target)
	}
	return args
}

// New uses the current user's manager or the system manager on the local host.
func New(scope Scope) (*Manager, error) {
	return NewWithBackend(scope, "auto")
}

// NewWithBackend selects a service manager. Automatic selection also considers
// existing definitions, so it is resolved separately for each service name.
func NewWithBackend(scope Scope, kind string) (*Manager, error) {
	switch kind {
	case "auto", "systemd", "openrc", "launchd":
	default:
		return nil, fmt.Errorf("invalid service backend %q (want auto, systemd, openrc or launchd)", kind)
	}
	if scope != User && scope != System {
		return nil, fmt.Errorf("invalid service scope %q (want user or system)", scope)
	}
	uid := os.Geteuid()
	if scope == User && uid == 0 {
		return nil, errors.New("run user service commands as the account that owns the service")
	}
	executor := process.LocalExecutor{}
	manager := &Manager{scope: scope, uid: uid, exec: executor}
	switch runtime.GOOS {
	case "linux":
		if kind == "launchd" {
			return nil, fmt.Errorf("backend %s is unsupported on Linux", kind)
		}
		manager.kind = kind
		var err error
		manager.linux, err = linuxBackends(scope, executor)
		if err != nil {
			return nil, err
		}
	case "darwin":
		if kind != "auto" && kind != "launchd" {
			return nil, fmt.Errorf("backend %s is unsupported on macOS", kind)
		}
		manager.kind = "launchd"
		manager.dir = "/Library/LaunchDaemons"
		logs := "/var/log/wuko"
		domain := "system"
		if scope == User {
			account, err := user.LookupId(strconv.Itoa(uid))
			if err != nil {
				return nil, fmt.Errorf("finding launch agent account: %w", err)
			}
			manager.dir = filepath.Join(account.HomeDir, "Library", "LaunchAgents")
			logs = filepath.Join(account.HomeDir, "Library", "Logs", "Wuko")
			domain = "gui/" + strconv.Itoa(uid)
		}
		manager.native = launchd{runner{"/bin/launchctl", executor}, domain, logs, uid}
	default:
		return nil, fmt.Errorf("services are unsupported on %s", runtime.GOOS)
	}
	return manager, nil
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (m *Manager) job(name string) (job, error) {
	if err := checkName(name); err != nil {
		return job{}, err
	}
	id, filename := m.native.names(name)
	return job{id: id, path: filepath.Join(m.dir, filename), openrc: m.kind == "openrc"}, nil
}

func (m *Manager) Install(ctx context.Context, name string, options Options) (result InstallResult, err error) {
	m, j, err := m.resolve(ctx, name, true)
	if err != nil {
		return result, err
	}
	if err := m.authorize(); err != nil {
		return result, err
	}
	d, err := m.definition(options)
	if err != nil {
		return result, err
	}
	if err := ensureDirectory(m.dir, m.owner(), 0o755); err != nil {
		return result, err
	}
	lock, err := m.lock(ctx, j)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()

	data := m.native.render(j, d)
	existing, err := readDefinition(j, m.owner())
	if err == nil {
		if !bytes.Equal(existing, data) {
			return result, fmt.Errorf("service %q already has a different definition at %s; uninstall it before installing a new definition", name, j.path)
		}
		return InstallResult{Backend: m.kind, Path: j.path, Existing: true}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if err := m.native.checkNew(ctx, j); err != nil {
		return result, err
	}
	if err := m.checkAccess(ctx, d); err != nil {
		return result, err
	}
	if err := m.native.prepare(j, d); err != nil {
		return result, err
	}
	if err := createDefinition(j, data); err != nil {
		return result, err
	}
	if m.linux != nil {
		// Each backend locks its own directory, so a concurrent installation
		// through the other one becomes visible only after both have written.
		if _, err := m.linux.installed(name, "auto"); err != nil {
			return result, errors.Join(fmt.Errorf("service %q was installed concurrently with another backend: %w", name, err), os.Remove(j.path))
		}
	}
	pending, err := m.native.start(ctx, j, true)
	if err != nil {
		return result, fmt.Errorf("definition saved at %s but activation did not complete; check status and retry with wuko service start %s --scope %s: %w", j.path, name, m.scope, err)
	}
	return InstallResult{Backend: m.kind, Path: j.path, Pending: pending}, nil
}

func (m *Manager) Start(ctx context.Context, name string) error {
	return m.change(ctx, name, func(m *Manager, j job, _ []byte) error {
		pending, err := m.native.start(ctx, j, false)
		if err == nil && pending {
			return errors.New("autostart enabled, activation unconfirmed; start from an active OpenRC user session")
		}
		return err
	})
}

func (m *Manager) Stop(ctx context.Context, name string) error {
	return m.change(ctx, name, func(m *Manager, j job, _ []byte) error { return m.native.stop(ctx, j) })
}

func (m *Manager) Uninstall(ctx context.Context, name string) error {
	return m.change(ctx, name, func(m *Manager, j job, data []byte) error {
		if err := m.native.stop(ctx, j); err != nil {
			return fmt.Errorf("definition retained at %s while stop is unconfirmed: %w", j.path, err)
		}
		if err := os.Remove(j.path); err != nil {
			return fmt.Errorf("removing service definition: %w", err)
		}
		if err := m.native.reload(ctx); err != nil {
			restore := createDefinition(j, data)
			return errors.Join(fmt.Errorf("service stopped but removal could not be reloaded; retry uninstall: %w", err), restore)
		}
		return nil
	})
}

func (m *Manager) Status(ctx context.Context, name string) (Status, error) {
	m, j, err := m.resolve(ctx, name, false)
	if errors.Is(err, errNotInstalled) {
		return Status{}, nil
	}
	if err != nil {
		return Status{}, err
	}
	if _, err := readDefinition(j, m.owner()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Status{Backend: m.kind, Path: j.path}, nil
		}
		return Status{}, err
	}
	status, err := m.native.status(ctx, j)
	status.Backend = m.kind
	status.Path = j.path
	status.Installed = true
	return status, err
}

func (m *Manager) change(ctx context.Context, name string, action func(*Manager, job, []byte) error) (err error) {
	m, j, err := m.resolve(ctx, name, false)
	if errors.Is(err, errNotInstalled) {
		return fmt.Errorf("service %q is not installed", name)
	}
	if err != nil {
		return err
	}
	if err := m.authorize(); err != nil {
		return err
	}
	if err := checkDirectory(m.dir, m.owner()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("service %q is not installed", name)
		}
		return err
	}
	lock, err := m.lock(ctx, j)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	data, err := readDefinition(j, m.owner())
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("service %q is not installed", name)
	}
	if err != nil {
		return err
	}
	return action(m, j, data)
}

func (m *Manager) lock(ctx context.Context, j job) (*filelock.Handle, error) {
	return filelock.Acquire(ctx, filepath.Join(m.dir, "."+j.id+".wuko-lock"))
}

func (m *Manager) owner() int {
	if m.scope == System {
		return 0
	}
	return m.uid
}

func (m *Manager) authorize() error {
	if m.scope == System && m.uid != 0 {
		return errors.New("changing system services requires administrator privileges")
	}
	if m.native.program() == "" {
		return fmt.Errorf("%s service manager is unavailable", m.kind)
	}
	return nil
}

func (m *Manager) definition(options Options) (definition, error) {
	if options.Workflow == "" || options.Workflow == "-" {
		return definition{}, errors.New("--file must name a local workflow file")
	}
	if options.WorkingDir == "" {
		options.WorkingDir = filepath.Dir(options.Workflow)
	}
	paths := []struct {
		field string
		path  *string
	}{
		{"Wuko executable", &options.Executable}, {"workflow file", &options.Workflow}, {"working directory", &options.WorkingDir},
	}
	for _, entry := range paths {
		if !filepath.IsAbs(*entry.path) || !validText(*entry.path) {
			return definition{}, fmt.Errorf("%s must be an absolute path without control characters", entry.field)
		}
		*entry.path = filepath.Clean(*entry.path)
	}
	if !validText(options.Target) {
		return definition{}, errors.New("workflow target contains invalid characters")
	}
	d := definition{Options: options}
	if m.scope == User {
		if options.RunAs != "" {
			return definition{}, errors.New("--run-as applies only to system services")
		}
		return d, nil
	}
	if options.RunAs == "" {
		return definition{}, errors.New("system services require --run-as with an existing non-root account")
	}
	account, err := user.Lookup(options.RunAs)
	if err != nil {
		return definition{}, fmt.Errorf("looking up runtime account %q: %w", options.RunAs, err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 || !validText(account.Username) || !filepath.IsAbs(account.HomeDir) || !validText(account.HomeDir) {
		return definition{}, fmt.Errorf("invalid runtime account %q: expected a non-root account with an absolute home directory", options.RunAs)
	}
	d.account = account
	return d, nil
}

func validText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || r == 0xfffe || r == 0xffff
	})
}

func (m *Manager) checkAccess(ctx context.Context, d definition) error {
	probe := executableIn("/bin/test", "/usr/bin/test", "/run/current-system/sw/bin/test")
	if probe == "" {
		return errors.New("cannot check workflow access: the test utility is unavailable")
	}
	for _, check := range []struct {
		flag, path, purpose string
	}{
		{"-x", d.Executable, "execute the Wuko binary"},
		{"-x", d.WorkingDir, "enter the working directory"},
		{"-r", d.Workflow, "read the workflow file"},
	} {
		options := process.Options{Command: probe, Args: []string{check.flag, check.path}, Dir: d.WorkingDir}
		account := "the current user"
		if d.account != nil {
			options.User = d.account.Uid
			account = d.account.Username
		}
		if _, err := m.exec.Run(ctx, options); err != nil {
			return fmt.Errorf("%s must be able to %s at %s: %w", account, check.purpose, check.path, err)
		}
	}
	for _, path := range []string{d.Executable, d.Workflow} {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("checking %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", path)
		}
	}
	return nil
}

func executableIn(paths ...string) string {
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	return ""
}
