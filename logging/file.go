package logging

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/up2jj/wuko/internal/filelock"
)

// Each append reopens the active pathname under a separate lock so another
// Wuko process can rotate it without leaving writers on the old inode.
type fileWriter struct {
	path   string
	policy *rotation
}

func (f fileWriter) Write(data []byte) (n int, err error) {
	if f.policy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		lock, e := filelock.Acquire(ctx, f.path+".wuko-rotate.lock")
		if e != nil {
			return 0, e
		}
		defer func() { err = errors.Join(err, lock.Release()) }()
		if e = f.rotate(time.Now().UTC(), int64(len(data))); e != nil {
			return 0, e
		}
	}
	out, e := os.OpenFile(f.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return 0, e
	}
	n, err = out.Write(data)
	return n, errors.Join(err, out.Close())
}

const archiveFormat = "20060102T150405.000000000Z"

func (f fileWriter) rotate(now time.Time, size int64) error {
	info, err := os.Lstat(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return fmt.Errorf("rotation requires a regular file")
	}
	dir := f.path + ".wuko-archives"
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	archiveDir, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !archiveDir.IsDir() {
		return fmt.Errorf("archive path must be a directory, not a symlink")
	}
	marker := filepath.Join(dir, "active")
	if m, err := os.Lstat(marker); err == nil && !m.Mode().IsRegular() {
		return fmt.Errorf("rotation marker must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	r := f.policy
	if info == nil || info.Size() == 0 {
		return markStart(marker, now)
	}
	start, err := os.Stat(marker)
	if errors.Is(err, os.ErrNotExist) {
		if err = markStart(marker, info.ModTime()); err != nil {
			return err
		}
		start, err = os.Stat(marker)
	}
	if err != nil {
		return err
	}
	if (r.bytes == 0 || info.Size() <= r.bytes-size) && (r.Interval == 0 || now.Sub(start.ModTime()) < r.Interval) {
		return nil
	}
	archive := filepath.Join(dir, now.Format(archiveFormat)+".log")
	if _, err = os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("archive name unavailable: %s", archive)
	}
	if err = os.Rename(f.path, archive); err != nil {
		return err
	}
	if r.Compress {
		if err = compressArchive(archive); err != nil {
			return err
		}
	}
	if err = markStart(marker, now); err != nil {
		return err
	}
	return r.prune(dir, now)
}

func markStart(path string, t time.Time) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, t, t)
}

func compressArchive(path string) (err error) {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(path+".gz", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(dst)
	_, err = io.Copy(gz, src)
	if err = errors.Join(err, gz.Close(), dst.Close()); err != nil {
		return errors.Join(err, os.Remove(path+".gz"))
	}
	return os.Remove(path)
}

// The active file never counts toward retention. Only our exact archive
// names in this destination's private directory are candidates for removal.
func (r rotation) prune(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	kept := 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		name := strings.TrimSuffix(e.Name(), ".gz")
		stamp, ok := strings.CutSuffix(name, ".log")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		t, err := time.Parse(archiveFormat, stamp)
		if err != nil || t.Format(archiveFormat) != stamp {
			continue
		}
		if r.MaxAge > 0 && now.Sub(t) > r.MaxAge || r.MaxBackups > 0 && kept >= r.MaxBackups {
			if err = os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		} else {
			kept++
		}
	}
	return nil
}
