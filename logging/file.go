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
	"sync"
	"time"

	"github.com/up2jj/wuko/internal/filelock"
	"github.com/up2jj/wuko/plugin/sdk"
)

// Each append reopens the active pathname under a separate lock so another
// Wuko process can rotate it without leaving writers on the old inode.
type fileWriter struct {
	path        string
	policy      *rotation
	failed      func(error)
	maintenance sync.WaitGroup
}

// fileSession waits for archive maintenance. The work is local and finite, and
// abandoning it would leave short-lived commands unable to compress a large archive.
type fileSession struct {
	sdk.LogHandlerSession
	file *fileWriter
}

func (s fileSession) Close(context.Context) error {
	s.file.maintenance.Wait()
	return nil
}

func (f *fileWriter) Write(data []byte) (n int, err error) {
	if f.policy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		lock, e := filelock.Acquire(ctx, f.path+".wuko-rotate.lock")
		if e != nil {
			return 0, e
		}
		defer func() { err = errors.Join(err, lock.Release()) }()
		now := time.Now().UTC()
		rotated, e := f.rotate(now, int64(len(data)))
		if rotated {
			// Compressing here would hold the lock and stall every other writer.
			f.maintenance.Go(func() {
				if err := f.maintain(now); err != nil {
					f.failed(err)
				}
			})
			// The new active file is usable even if recording its start failed.
			defer func() { err = errors.Join(err, e) }()
		} else if e != nil {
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

// maintain compresses and prunes archives. Every pass covers the whole directory,
// so work skipped because another writer holds the lock is picked up later.
func (f *fileWriter) maintain(now time.Time) error {
	dir := f.archiveDir()
	lock, acquired, err := filelock.TryAcquire(context.Background(), filepath.Join(dir, "maintenance.lock"))
	if err != nil || !acquired {
		return err
	}
	if f.policy.Compress {
		err = compressArchives(dir)
	}
	return errors.Join(err, f.policy.prune(dir, now), lock.Release())
}

func (f *fileWriter) archiveDir() string { return f.path + ".wuko-archives" }

const archiveFormat = "20060102T150405.000000000Z"

// rotate reports whether it moved the active file aside, which can hold even with an error.
func (f *fileWriter) rotate(now time.Time, size int64) (bool, error) {
	info, err := os.Lstat(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if info != nil && !info.Mode().IsRegular() {
		return false, fmt.Errorf("rotation requires a regular file")
	}
	dir := f.archiveDir()
	if err = os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	archiveDir, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	if !archiveDir.IsDir() {
		return false, fmt.Errorf("archive path must be a directory, not a symlink")
	}
	marker := filepath.Join(dir, "active")
	if m, err := os.Lstat(marker); err == nil && !m.Mode().IsRegular() {
		return false, fmt.Errorf("rotation marker must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	r := f.policy
	if info == nil || info.Size() == 0 {
		return false, markStart(marker, now)
	}
	start, err := os.Stat(marker)
	if errors.Is(err, os.ErrNotExist) {
		if err = markStart(marker, info.ModTime()); err != nil {
			return false, err
		}
		start, err = os.Stat(marker)
	}
	if err != nil {
		return false, err
	}
	if (r.bytes == 0 || info.Size() <= r.bytes-size) && (r.Interval == 0 || now.Sub(start.ModTime()) < r.Interval) {
		return false, nil
	}
	archive := filepath.Join(dir, now.Format(archiveFormat)+".log")
	if _, err = os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("archive name unavailable: %s", archive)
	}
	if err = os.Rename(f.path, archive); err != nil {
		return false, err
	}
	return true, markStart(marker, now)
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

func compressArchives(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, ok := archiveTime(e); !ok || filepath.Ext(e.Name()) != ".log" {
			continue
		}
		path := filepath.Join(dir, e.Name())
		// An interrupted run can leave both files. Retention removes the original.
		if _, statErr := os.Lstat(path + ".gz"); statErr == nil {
			continue
		}
		err = errors.Join(err, compressArchive(path))
	}
	return err
}

// The maintenance lock makes the temporary name exclusive. Renaming a finished
// file keeps an interrupted run from leaving a truncated archive behind.
func compressArchive(path string) (err error) {
	target, temp := path+".gz", path+".gz.tmp"
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("archive name unavailable: %s", target)
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(dst)
	_, err = io.Copy(gz, src)
	if err = errors.Join(err, gz.Close(), dst.Close()); err == nil {
		err = os.Rename(temp, target)
	}
	if err != nil {
		return errors.Join(err, os.Remove(temp))
	}
	return os.Remove(path)
}

// archiveTime accepts only regular files with our exact archive names.
func archiveTime(e os.DirEntry) (time.Time, bool) {
	stamp, ok := strings.CutSuffix(strings.TrimSuffix(e.Name(), ".gz"), ".log")
	if !ok || !e.Type().IsRegular() {
		return time.Time{}, false
	}
	t, err := time.Parse(archiveFormat, stamp)
	return t, err == nil && t.Format(archiveFormat) == stamp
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
		t, ok := archiveTime(e)
		if !ok {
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
