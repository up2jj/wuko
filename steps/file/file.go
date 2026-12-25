// Package file implements declarative filesystem workflow operations.
package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/internal/fsutil"
	"github.com/up2jj/wuko/step"
)

const (
	operationRead        = "read"
	operationChecksum    = "checksum"
	operationType        = "type"
	operationWrite       = "write"
	operationCopy        = "copy"
	operationMove        = "move"
	operationRemove      = "remove"
	operationMkdir       = "mkdir"
	operationList        = "list"
	operationStat        = "stat"
	operationChmod       = "chmod"
	operationFind        = "find"
	operationLink        = "link"
	operationTruncate    = "truncate"
	operationTail        = "tail"
	operationDiskUsage   = "disk_usage"
	operationAtomicSwap  = "atomic_swap"
	operationPermissions = "permissions"
	operationTouch       = "touch"
	operationAppend      = "append"
	operationEnsureLine  = "ensure_line"
	operationEnsureBlock = "ensure_block"
)

var modePattern = regexp.MustCompile(`^0[0-7]{3}$`)

type Config struct {
	Operation      string   `yaml:"operation"`
	Path           string   `yaml:"path"`
	Algorithm      string   `yaml:"algorithm,omitempty"`
	Expected       string   `yaml:"expected,omitempty"`
	Paths          []string `yaml:"paths,omitempty"`
	Destination    string   `yaml:"destination,omitempty"`
	Content        string   `yaml:"content,omitempty"`
	Recursive      bool     `yaml:"recursive,omitempty"`
	Overwrite      bool     `yaml:"overwrite,omitempty"`
	FollowSymlinks bool     `yaml:"follow_symlinks,omitempty"`
	Mode           string   `yaml:"mode,omitempty"`
	Patterns       []string `yaml:"patterns,omitempty"`
	Types          []string `yaml:"types,omitempty"`
	MinSize        string   `yaml:"min_size,omitempty"`
	MaxSize        string   `yaml:"max_size,omitempty"`
	MinAge         string   `yaml:"min_age,omitempty"`
	MaxAge         string   `yaml:"max_age,omitempty"`
	LinkType       string   `yaml:"link_type,omitempty"`
	Replace        string   `yaml:"replace,omitempty"`
	Size           string   `yaml:"size,omitempty"`
	Lines          int      `yaml:"lines,omitempty"`
	Bytes          string   `yaml:"bytes,omitempty"`
	MaxBytes       string   `yaml:"max_bytes,omitempty"`
	Largest        int      `yaml:"largest,omitempty"`
	Create         bool     `yaml:"create,omitempty"`
	AccessedAt     string   `yaml:"accessed_at,omitempty"`
	ModifiedAt     string   `yaml:"modified_at,omitempty"`
	Line           string   `yaml:"line,omitempty"`
	Match          string   `yaml:"match,omitempty"`
	PresentIf      string   `yaml:"present_if,omitempty"`
	Marker         string   `yaml:"marker,omitempty"`
	Check          bool     `yaml:"check,omitempty"`

	EnsureNewline  bool   `yaml:"ensure_newline,omitempty"`
	UnlessContains string `yaml:"unless_contains,omitempty"`
	UnlessMatches  string `yaml:"unless_matches,omitempty"`
}

type Runner struct {
	config  Config
	present map[string]bool
}

func Register(registry *step.Registry) error {
	return registry.RegisterDefinition("file", step.Registration{Builder: New, Config: Config{}, Outputs: step.OpenObject()})
}

// Write describes one write another step performs through the file step's own
// implementation: the same atomic replacement, overwrite refusal, permission
// preservation, and executor filesystem routing.
type Write struct {
	Path      string
	Content   string
	Overwrite bool
	Mode      string
}

// NewWrite builds a write runner from typed parameters. A caller holding content it has
// already produced in memory uses this rather than New, whose raw configuration map is
// encoded to YAML and parsed back: that costs several times the body in transient
// allocations and rejects outright any content that is not valid UTF-8.
func NewWrite(write Write) (step.Runner, error) {
	if write.Path == "" {
		return nil, fmt.Errorf("path is required")
	}
	if err := ValidateMode(write.Mode); err != nil {
		return nil, err
	}
	present := map[string]bool{"operation": true, "path": true, "content": true, "overwrite": true}
	if write.Mode != "" {
		present["mode"] = true
	}
	return &executorAwareRunner{Runner: &Runner{
		config: Config{
			Operation: operationWrite,
			Path:      write.Path,
			Content:   write.Content,
			Overwrite: write.Overwrite,
			Mode:      write.Mode,
		},
		present: present,
	}}, nil
}

// ValidateMode reports whether value is a quoted octal mode the file step accepts. An
// empty mode is valid and means the mode is left to the operation's own default.
func ValidateMode(value string) error {
	if value == "" {
		return nil
	}
	_, err := parseMode(value)
	return err
}

func New(raw map[string]any) (step.Runner, error) {
	if value, ok := raw["mode"]; ok && step.ConfigKnown(raw, "mode") {
		if _, ok := value.(string); !ok {
			return nil, fmt.Errorf("mode must be a quoted octal string")
		}
	}
	for _, key := range []string{"algorithm", "expected"} {
		if value, ok := raw[key]; ok && step.ConfigKnown(raw, key) {
			if _, ok := value.(string); !ok {
				return nil, fmt.Errorf("%s must be a string", key)
			}
		}
	}
	var config Config
	if err := step.DecodeConfig(raw, &config); err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(raw))
	for key := range raw {
		present[key] = true
	}
	if config.Operation == operationChecksum && !present["algorithm"] {
		config.Algorithm = "sha256"
	}
	runner := &Runner{config: config, present: present}
	if err := runner.validate(false); err != nil {
		return nil, err
	}
	// An operation that is still a template cannot be shown to be remote-capable, so the
	// step stays host-only rather than being admitted into an executor scope on a guess.
	if remoteCapable(config.Operation) {
		return &executorAwareRunner{Runner: runner}, nil
	}
	return runner, nil
}

func (r *Runner) Run(ctx context.Context, request step.Request) (step.Result, error) {
	if err := r.validate(true); err != nil {
		return step.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	path, err := resolvePath(request.RunDir, r.config.Path)
	if err != nil {
		return step.Result{}, err
	}
	target, err := executor.FileSystemFor(request.Executor)
	if err != nil {
		return step.Result{}, fmt.Errorf("file %s: %w", r.config.Operation, err)
	}
	if r.config.Operation == operationChecksum || r.config.Operation == operationType {
		return r.inspect(ctx, target, path)
	}
	if !executor.IsLocal(target) {
		return r.runRemote(ctx, target, path)
	}
	switch r.config.Operation {
	case operationRead:
		return r.read(ctx, path)
	case operationWrite:
		return r.write(ctx, path)
	case operationCopy:
		return r.copy(ctx, request.RunDir, path)
	case operationMove:
		return r.move(ctx, request.RunDir, path)
	case operationRemove:
		return r.remove(ctx, request.RunDir, path)
	case operationMkdir:
		return r.mkdir(ctx, path)
	case operationList:
		return r.list(ctx, path)
	case operationStat:
		return r.stat(ctx, path)
	case operationChmod:
		return r.chmod(ctx, path)
	case operationFind:
		return r.find(ctx, path)
	case operationLink:
		return r.link(ctx, request.RunDir, path)
	case operationTruncate:
		return r.truncate(ctx, path)
	case operationTail:
		return r.tail(ctx, path)
	case operationDiskUsage:
		return r.diskUsage(ctx, path)
	case operationAtomicSwap:
		return r.atomicSwap(ctx, request.RunDir, path)
	case operationPermissions:
		return r.permissions(ctx, path)
	case operationTouch:
		return r.touch(ctx, path)
	case operationAppend, operationEnsureLine, operationEnsureBlock:
		return r.edit(ctx, request.RunDir)
	default:
		return step.Result{}, fmt.Errorf("unsupported file operation %q", r.config.Operation)
	}
}

func (r *Runner) validate(resolved bool) error {
	if r.config.Operation == "" {
		return fmt.Errorf("operation is required")
	}
	// The editing operations may name their files through paths instead; every other
	// operation rejects paths below as a field it does not allow.
	if r.config.Path == "" && !r.present["paths"] {
		return fmt.Errorf("path is required")
	}
	if !resolved && templated(r.config.Operation) {
		return nil
	}
	allowed := map[string]bool{"operation": true, "path": true}
	require := func(field string) error {
		if !r.present[field] {
			return fmt.Errorf("%s is required for %s", field, r.config.Operation)
		}
		return nil
	}
	switch r.config.Operation {
	case operationRead, operationStat:
	case operationType:
		allowed["follow_symlinks"] = true
	case operationChecksum:
		allowed["follow_symlinks"], allowed["algorithm"], allowed["expected"] = true, true, true
		if err := r.validateChecksum(resolved); err != nil {
			return err
		}
	case operationWrite:
		allowed["content"], allowed["overwrite"], allowed["mode"] = true, true, true
		allowed["follow_symlinks"] = true
		if err := require("content"); err != nil {
			return err
		}
	case operationCopy, operationMove:
		allowed["destination"], allowed["overwrite"] = true, true
		if err := require("destination"); err != nil {
			return err
		}
		if r.config.Destination == "" {
			return fmt.Errorf("destination must not be empty")
		}
	case operationRemove:
		allowed["recursive"] = true
	case operationMkdir:
		allowed["recursive"], allowed["mode"] = true, true
	case operationList:
		allowed["recursive"] = true
	case operationChmod:
		allowed["mode"] = true
		if err := require("mode"); err != nil {
			return err
		}
	case operationFind:
		for _, field := range []string{"patterns", "types", "min_size", "max_size", "min_age", "max_age", "mode"} {
			allowed[field] = true
		}
		if err := require("patterns"); err != nil {
			return err
		}
	case operationLink:
		allowed["destination"], allowed["link_type"], allowed["replace"] = true, true, true
		for _, field := range []string{"destination", "link_type"} {
			if err := require(field); err != nil {
				return err
			}
		}
	case operationTruncate:
		allowed["size"] = true
	case operationTail:
		allowed["lines"], allowed["bytes"], allowed["max_bytes"] = true, true, true
	case operationDiskUsage:
		allowed["largest"] = true
	case operationAtomicSwap:
		allowed["destination"], allowed["replace"] = true, true
		if err := require("destination"); err != nil {
			return err
		}
	case operationPermissions:
		allowed["mode"], allowed["recursive"] = true, true
		if err := require("mode"); err != nil {
			return err
		}
	case operationTouch:
		for _, field := range []string{"create", "mode", "accessed_at", "modified_at"} {
			allowed[field] = true
		}
	case operationAppend, operationEnsureLine, operationEnsureBlock:
		fields, required := editFields(r.config.Operation)
		for _, field := range fields {
			allowed[field] = true
		}
		if err := require(required); err != nil {
			return err
		}
	default:
		if !resolved && templated(r.config.Operation) {
			return nil
		}
		return fmt.Errorf("operation must be read, write, checksum, type, copy, move, remove, mkdir, list, stat, chmod, find, link, truncate, tail, disk_usage, atomic_swap, permissions, touch, append, ensure_line, or ensure_block")
	}
	for field := range r.present {
		if !allowed[field] {
			return fmt.Errorf("%s is not allowed for %s", field, r.config.Operation)
		}
	}
	if r.config.Mode != "" && (resolved || !templated(r.config.Mode)) {
		if _, err := parseMode(r.config.Mode); err != nil {
			return err
		}
	}
	if err := r.validateAdvanced(resolved); err != nil {
		return err
	}
	return nil
}

func (r *Runner) read(ctx context.Context, path string) (step.Result, error) {
	input, err := os.Open(path)
	if err != nil {
		return step.Result{}, fmt.Errorf("reading file %s: %w", path, err)
	}
	defer input.Close()
	var content bytes.Buffer
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return step.Result{}, err
		}
		count, readErr := input.Read(buffer)
		if count > 0 {
			content.Write(buffer[:count])
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return step.Result{}, fmt.Errorf("reading file %s: %w", path, readErr)
		}
	}
	return step.Result{Outputs: map[string]any{"path": path, "content": content.String(), "size": int64(content.Len())}}, nil
}

func (r *Runner) write(ctx context.Context, path string) (step.Result, error) {
	mode := os.FileMode(0o644)
	writePath := path
	info, err := os.Lstat(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return step.Result{}, fmt.Errorf("inspecting destination %s: %w", path, err)
	}
	if exists {
		if !r.config.Overwrite {
			return step.Result{}, fmt.Errorf("destination %s already exists; set overwrite to true", path)
		}
		if r.config.FollowSymlinks && info.Mode()&os.ModeSymlink != 0 {
			// Stat follows the whole chain, so dangling links and loops fail here.
			if info, err = os.Stat(path); err != nil {
				return step.Result{}, fmt.Errorf("resolving destination %s: %w", path, err)
			}
			if !info.Mode().IsRegular() {
				return step.Result{}, fmt.Errorf("destination %s must link to a regular file", path)
			}
			if writePath, err = filepath.EvalSymlinks(path); err != nil {
				return step.Result{}, fmt.Errorf("resolving destination %s: %w", path, err)
			}
		}
		if info.IsDir() {
			return step.Result{}, fmt.Errorf("destination %s is a directory", path)
		}
		if info.Mode().IsRegular() {
			mode = info.Mode().Perm()
		}
	}
	if r.config.Mode != "" {
		mode, err = parseMode(r.config.Mode)
		if err != nil {
			return step.Result{}, err
		}
	}
	if err := atomicWrite(ctx, writePath, strings.NewReader(r.config.Content), mode, r.config.Overwrite); err != nil {
		return step.Result{}, err
	}
	return step.Result{Outputs: map[string]any{
		"path": path, "size": int64(len(r.config.Content)), "mode": formatMode(mode), "created": !exists,
	}}, nil
}

func (r *Runner) copy(ctx context.Context, runDir, source string) (step.Result, error) {
	destination, err := resolvePath(runDir, r.config.Destination)
	if err != nil {
		return step.Result{}, err
	}
	info, err := os.Stat(source)
	if err != nil {
		return step.Result{}, fmt.Errorf("inspecting source %s: %w", source, err)
	}
	if !info.Mode().IsRegular() {
		return step.Result{}, fmt.Errorf("source %s must be a regular file", source)
	}
	if err := ensureDestination(destination, r.config.Overwrite); err != nil {
		return step.Result{}, err
	}
	input, err := os.Open(source)
	if err != nil {
		return step.Result{}, fmt.Errorf("opening source %s: %w", source, err)
	}
	defer input.Close()
	if err := atomicWrite(ctx, destination, input, info.Mode().Perm(), r.config.Overwrite); err != nil {
		return step.Result{}, err
	}
	return step.Result{Outputs: map[string]any{
		"path": source, "destination": destination, "size": info.Size(), "mode": formatMode(info.Mode()),
	}}, nil
}

func (r *Runner) move(ctx context.Context, runDir, source string) (step.Result, error) {
	destination, err := resolvePath(runDir, r.config.Destination)
	if err != nil {
		return step.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	if err := renamePath(source, destination, r.config.Overwrite); errors.Is(err, syscall.EXDEV) {
		if err := moveAcrossFilesystems(ctx, source, destination, r.config.Overwrite); err != nil {
			return step.Result{}, fmt.Errorf("moving %s to %s across filesystems: %w", source, destination, err)
		}
	} else if err != nil {
		if !r.config.Overwrite && errors.Is(err, os.ErrExist) {
			return step.Result{}, fmt.Errorf("destination %s already exists; set overwrite to true", destination)
		}
		return step.Result{}, fmt.Errorf("moving %s to %s: %w", source, destination, err)
	}
	info, err := os.Lstat(destination)
	if err != nil {
		return step.Result{}, fmt.Errorf("inspecting moved path %s: %w", destination, err)
	}
	return step.Result{Outputs: map[string]any{
		"path": source, "destination": destination, "size": info.Size(), "mode": formatMode(info.Mode()),
	}}, nil
}

func (r *Runner) remove(ctx context.Context, runDir, path string) (step.Result, error) {
	if rootPath(path) {
		return step.Result{}, fmt.Errorf("refusing to remove filesystem root %s", path)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return step.Result{Outputs: map[string]any{"path": path, "removed": false}}, nil
	}
	if err == nil && info.IsDir() {
		if err := protectRunDirectory("remove", runDir, path); err != nil {
			return step.Result{}, err
		}
	}
	if err != nil {
		return step.Result{}, fmt.Errorf("inspecting path %s: %w", path, err)
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	if info.IsDir() && r.config.Recursive {
		err = removeAll(ctx, path)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		return step.Result{}, fmt.Errorf("removing %s: %w", path, err)
	}
	return step.Result{Outputs: map[string]any{"path": path, "removed": true}}, nil
}

func (r *Runner) mkdir(ctx context.Context, path string) (step.Result, error) {
	mode := os.FileMode(0o755)
	var err error
	if r.config.Mode != "" {
		mode, err = parseMode(r.config.Mode)
		if err != nil {
			return step.Result{}, err
		}
	}
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return step.Result{}, fmt.Errorf("path %s exists and is not a directory", path)
		}
		return step.Result{Outputs: map[string]any{"path": path, "created": false, "mode": formatMode(info.Mode())}}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return step.Result{}, fmt.Errorf("inspecting directory %s: %w", path, err)
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	if r.config.Recursive {
		err = os.MkdirAll(path, mode)
	} else {
		err = os.Mkdir(path, mode)
	}
	if err != nil {
		return step.Result{}, fmt.Errorf("creating directory %s: %w", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return step.Result{}, fmt.Errorf("setting directory mode: %w", err)
	}
	return step.Result{Outputs: map[string]any{"path": path, "created": true, "mode": formatMode(mode)}}, nil
}

func (r *Runner) list(ctx context.Context, path string) (step.Result, error) {
	entries := make([]map[string]any, 0)
	add := func(entryPath string, info os.FileInfo) {
		relative, _ := filepath.Rel(path, entryPath)
		entries = append(entries, fileEntry(relative, info))
	}
	if r.config.Recursive {
		err := filepath.WalkDir(path, func(entryPath string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entryPath == path {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			add(entryPath, info)
			return nil
		})
		if err != nil {
			return step.Result{}, fmt.Errorf("listing directory %s: %w", path, err)
		}
	} else {
		items, err := os.ReadDir(path)
		if err != nil {
			return step.Result{}, fmt.Errorf("listing directory %s: %w", path, err)
		}
		for _, entry := range items {
			if err := ctx.Err(); err != nil {
				return step.Result{}, err
			}
			info, err := entry.Info()
			if err != nil {
				return step.Result{}, fmt.Errorf("inspecting %s: %w", entry.Name(), err)
			}
			add(filepath.Join(path, entry.Name()), info)
		}
	}
	slices.SortFunc(entries, func(a, b map[string]any) int {
		return strings.Compare(a["path"].(string), b["path"].(string))
	})
	values := make([]any, len(entries))
	for i, entry := range entries {
		values[i] = entry
	}
	return step.Result{Outputs: map[string]any{"path": path, "entries": values}}, nil
}

func (r *Runner) stat(ctx context.Context, path string) (step.Result, error) {
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return step.Result{Outputs: map[string]any{"path": path, "exists": false}}, nil
	}
	if err != nil {
		return step.Result{}, fmt.Errorf("inspecting path %s: %w", path, err)
	}
	outputs := fileEntry(filepath.Base(path), info)
	outputs["path"] = path
	outputs["exists"] = true
	return step.Result{Outputs: outputs}, nil
}

func (r *Runner) chmod(ctx context.Context, path string) (step.Result, error) {
	mode, err := parseMode(r.config.Mode)
	if err != nil {
		return step.Result{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return step.Result{}, fmt.Errorf("inspecting path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return step.Result{}, fmt.Errorf("refusing to chmod symbolic link %s", path)
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	if err := os.Chmod(path, mode); err != nil {
		return step.Result{}, fmt.Errorf("changing mode of %s: %w", path, err)
	}
	return step.Result{Outputs: map[string]any{"path": path, "mode": formatMode(mode)}}, nil
}

func atomicWrite(ctx context.Context, destination string, source io.Reader, mode os.FileMode, overwrite bool) (resultErr error) {
	directory := filepath.Dir(destination)
	temporary, err := os.CreateTemp(directory, ".wuko-file-*")
	if err != nil {
		return fmt.Errorf("creating temporary file for %s: %w", destination, err)
	}
	temporaryPath := temporary.Name()
	open := true
	defer func() {
		_ = os.Remove(temporaryPath)
		if open {
			closeErr := temporary.Close()
			if resultErr == nil && closeErr != nil {
				resultErr = fmt.Errorf("closing temporary file: %w", closeErr)
			}
		}
	}()
	if err := temporary.Chmod(mode); err != nil {
		return fmt.Errorf("setting temporary file mode: %w", err)
	}
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, readErr := source.Read(buffer)
		if count > 0 {
			if _, err := temporary.Write(buffer[:count]); err != nil {
				return fmt.Errorf("writing temporary file: %w", err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return fmt.Errorf("reading source: %w", readErr)
		}
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("syncing temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("closing temporary file: %w", err)
	}
	open = false
	if err := renamePath(temporaryPath, destination, overwrite); err != nil {
		if !overwrite && errors.Is(err, os.ErrExist) {
			return fmt.Errorf("destination %s already exists; set overwrite to true", destination)
		}
		return fmt.Errorf("installing %s: %w", destination, err)
	}
	return syncDirectory(directory)
}

func syncDirectory(path string) error {
	return fsutil.SyncDirectory(path)
}

func renamePath(source, destination string, overwrite bool) error {
	if overwrite {
		return os.Rename(source, destination)
	}
	return renameNoReplace(source, destination)
}

func moveAcrossFilesystems(ctx context.Context, source, destination string, overwrite bool) error {
	if err := ensureDestination(destination, overwrite); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return fmt.Errorf("inspecting source %s: %w", source, err)
	}
	switch {
	case info.Mode().IsRegular():
		if err := copyRegularFile(ctx, source, destination, info.Mode().Perm(), overwrite); err != nil {
			return err
		}
	case info.IsDir():
		if err := copyDirectory(ctx, source, destination, info.Mode().Perm(), overwrite); err != nil {
			return err
		}
	case info.Mode()&os.ModeSymlink != 0:
		if err := copySymlink(source, destination, overwrite); err != nil {
			return err
		}
	default:
		return fmt.Errorf("source %s must be a regular file, directory, or symbolic link", source)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if info.IsDir() {
		if err := removeAll(ctx, source); err != nil {
			return fmt.Errorf("removing source directory %s: %w", source, err)
		}
		return nil
	}
	if err := os.Remove(source); err != nil {
		return fmt.Errorf("removing source %s: %w", source, err)
	}
	return nil
}

func copyRegularFile(ctx context.Context, source, destination string, mode os.FileMode, overwrite bool) error {
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("opening source %s: %w", source, err)
	}
	defer input.Close()
	return atomicWrite(ctx, destination, input, mode, overwrite)
}

func copySymlink(source, destination string, overwrite bool) error {
	target, err := os.Readlink(source)
	if err != nil {
		return fmt.Errorf("reading symbolic link %s: %w", source, err)
	}
	directory := filepath.Dir(destination)
	stagingDirectory, err := os.MkdirTemp(directory, ".wuko-move-*")
	if err != nil {
		return fmt.Errorf("creating temporary directory for %s: %w", destination, err)
	}
	defer os.RemoveAll(stagingDirectory)
	temporaryPath := filepath.Join(stagingDirectory, "link")
	if err := os.Symlink(target, temporaryPath); err != nil {
		return fmt.Errorf("creating temporary symbolic link: %w", err)
	}
	if err := renamePath(temporaryPath, destination, overwrite); err != nil {
		if !overwrite && errors.Is(err, os.ErrExist) {
			return fmt.Errorf("destination %s already exists; set overwrite to true", destination)
		}
		return fmt.Errorf("installing symbolic link %s: %w", destination, err)
	}
	return syncDirectory(directory)
}

type directoryMode struct {
	path string
	mode os.FileMode
}

func copyDirectory(ctx context.Context, source, destination string, mode os.FileMode, overwrite bool) error {
	directory := filepath.Dir(destination)
	stagingPath, err := os.MkdirTemp(directory, ".wuko-move-*")
	if err != nil {
		return fmt.Errorf("creating temporary directory for %s: %w", destination, err)
	}
	defer os.RemoveAll(stagingPath)
	directories := []directoryMode{{path: stagingPath, mode: mode}}
	err = filepath.WalkDir(source, func(sourcePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if sourcePath == source {
			return nil
		}
		relative, err := filepath.Rel(source, sourcePath)
		if err != nil {
			return err
		}
		targetPath := filepath.Join(stagingPath, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(targetPath, 0o700); err != nil {
				return err
			}
			directories = append(directories, directoryMode{path: targetPath, mode: info.Mode().Perm()})
			return nil
		case info.Mode().IsRegular():
			return copyRegularFile(ctx, sourcePath, targetPath, info.Mode().Perm(), false)
		case info.Mode()&os.ModeSymlink != 0:
			linkTarget, err := os.Readlink(sourcePath)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, targetPath)
		default:
			return fmt.Errorf("source entry %s must be a regular file, directory, or symbolic link", sourcePath)
		}
	})
	if err != nil {
		return fmt.Errorf("copying directory %s: %w", source, err)
	}
	for i := len(directories) - 1; i >= 0; i-- {
		if err := os.Chmod(directories[i].path, directories[i].mode); err != nil {
			return fmt.Errorf("preserving directory mode for %s: %w", directories[i].path, err)
		}
	}
	if err := renamePath(stagingPath, destination, overwrite); err != nil {
		if !overwrite && errors.Is(err, os.ErrExist) {
			return fmt.Errorf("destination %s already exists; set overwrite to true", destination)
		}
		return fmt.Errorf("installing directory %s: %w", destination, err)
	}
	return syncDirectory(directory)
}

func ensureDestination(path string, overwrite bool) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspecting destination %s: %w", path, err)
	}
	if !overwrite {
		return fmt.Errorf("destination %s already exists; set overwrite to true", path)
	}
	return nil
}

func resolvePath(runDir, path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	if runDir == "" {
		var err error
		runDir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("finding run directory: %w", err)
		}
	}
	value, err := filepath.Abs(filepath.Join(runDir, path))
	if err != nil {
		return "", fmt.Errorf("resolving path %s: %w", path, err)
	}
	return filepath.Clean(value), nil
}

func parseMode(value string) (os.FileMode, error) {
	if !modePattern.MatchString(value) {
		return 0, fmt.Errorf("mode must be a quoted octal string between \"0000\" and \"0777\"")
	}
	parsed, err := strconv.ParseUint(value, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("parsing mode %q: %w", value, err)
	}
	return os.FileMode(parsed), nil
}

func removeAll(ctx context.Context, root string) error {
	paths := make([]string, 0)
	if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		paths = append(paths, path)
		return nil
	}); err != nil {
		return err
	}
	for i := len(paths) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(paths[i]); err != nil {
			return err
		}
	}
	return nil
}

func formatMode(mode os.FileMode) string { return fmt.Sprintf("%04o", mode.Perm()) }

func rootPath(path string) bool { return filepath.Dir(filepath.Clean(path)) == filepath.Clean(path) }

func fileEntry(path string, info os.FileInfo) map[string]any {
	return entryOutputs(path, info.Size(), info.Mode(), info.ModTime())
}

func entryOutputs(path string, size int64, mode os.FileMode, modified time.Time) map[string]any {
	return map[string]any{
		"name": filepath.Base(path), "path": filepath.ToSlash(path), "type": fileType(mode),
		"size": size, "mode": formatMode(mode), "modified_at": modified.UTC().Format(time.RFC3339Nano),
	}
}

func fileType(mode os.FileMode) string {
	switch {
	case mode.IsRegular():
		return "file"
	case mode.IsDir():
		return "directory"
	case mode&os.ModeSymlink != 0:
		return "symlink"
	default:
		return "other"
	}
}

func templated(value string) bool { return strings.Contains(value, "{{") }
