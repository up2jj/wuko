package service

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/up2jj/wuko/internal/fsutil"
)

func ensureDirectory(path string, owner int, mode os.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("creating service directory %s: %w", path, err)
	}
	return checkDirectory(path, owner)
}

func checkDirectory(path string, owner int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checking service directory %s: %w", path, err)
	}
	if !info.IsDir() || !ownedBy(info, owner) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("unsafe service directory %s: expected a directory owned by UID %d and writable only by its owner", path, owner)
	}
	return nil
}

func ownedBy(info os.FileInfo, owner int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == owner
}

func sameFile(first, second string) bool {
	a, err := os.Stat(first)
	if err != nil {
		return false
	}
	b, err := os.Stat(second)
	return err == nil && os.SameFile(a, b)
}

// Put the ownership marker and digest in the native file so installation is
// atomic and a partially registered service is still recognizable and removable.
func seal(j job, body []byte, format string) []byte {
	sum := sha256.New()
	sum.Write([]byte(j.id + "\x00"))
	sum.Write(body)
	header := fmt.Sprintf(format, sum.Sum(nil))
	return append([]byte(header), body...)
}

const (
	rcHeader    = "#!/sbin/openrc-run\n# Wuko managed v1 sha256=%x\n"
	unitHeader  = "# Wuko managed v1 sha256=%x\n"
	plistHeader = "<!-- Wuko managed v1 sha256=%x -->\n"
)

func readDefinition(j job, owner int) ([]byte, error) {
	info, err := os.Lstat(j.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !ownedBy(info, owner) || info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("refusing to manage unsafe service definition %s", j.path)
	}
	data, err := os.ReadFile(j.path)
	if err != nil {
		return nil, fmt.Errorf("reading service definition %s: %w", j.path, err)
	}
	if j.openrc {
		_, body, ok := bytes.Cut(data, []byte("\n"))
		_, body, ok2 := bytes.Cut(body, []byte("\n"))
		if ok && ok2 && info.Mode().Perm()&0100 != 0 && bytes.Equal(data, seal(j, body, rcHeader)) {
			return data, nil
		}
	} else {
		_, body, ok := bytes.Cut(data, []byte("\n"))
		if ok && (bytes.Equal(data, seal(j, body, unitHeader)) || bytes.Equal(data, seal(j, body, plistHeader))) {
			return data, nil
		}
	}
	return nil, fmt.Errorf("refusing to manage foreign or modified service definition %s", j.path)
}

// Link a complete file into place without replacing a definition created by
// another tool after our ownership check.
func createDefinition(j job, data []byte) error {
	path := j.path
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, ".wuko-definition-*")
	if err != nil {
		return fmt.Errorf("creating temporary service definition: %w", err)
	}
	defer os.Remove(file.Name())
	mode := os.FileMode(0o644)
	if j.openrc {
		mode = 0o755
	}
	err = file.Chmod(mode)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("writing service definition %s: %w", path, err)
	}
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("installing service definition %s: %w", path, err)
	}
	return fsutil.SyncDirectory(directory)
}

func createOutput(path string, uid int, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if os.IsExist(err) {
		info, inspectErr := os.Lstat(path)
		if inspectErr != nil {
			return fmt.Errorf("checking service output %s: %w", path, inspectErr)
		}
		if info.Mode().IsRegular() && ownedBy(info, uid) && info.Mode().Perm()&^mode == 0 {
			return nil
		}
		return fmt.Errorf("unsafe service output %s: expected permissions %04o or stricter and UID %d", path, mode, uid)
	}
	if err != nil {
		return fmt.Errorf("creating service output %s: %w", path, err)
	}
	if mode == 0o644 {
		if err := file.Chmod(mode); err != nil {
			_ = file.Close()
			_ = os.Remove(path)
			return fmt.Errorf("setting service output mode: %w", err)
		}
	}
	if uid != os.Geteuid() {
		if err := file.Chown(uid, -1); err != nil {
			_ = file.Close()
			_ = os.Remove(path)
			return fmt.Errorf("setting service output owner %s: %w", path, err)
		}
	}
	return file.Close()
}
