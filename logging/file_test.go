package logging

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/up2jj/wuko/internal/filelock"
	"github.com/up2jj/wuko/internal/testfs"
)

func TestRotateOnFirstConditionAndRetain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit")
	cfg, err := parse(map[string]any{"type": "file", "path": path, "rotation": map[string]any{"interval": "1h", "max_size": "8B", "max_backups": 2, "max_age": "3h", "compress": true}})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		f := &fileWriter{path: path, policy: cfg.Rotation, failed: func(err error) { t.Error(err) }}
		write := func(data string) {
			t.Helper()
			if _, err := f.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
			f.maintenance.Wait()
		}
		check := func(want ...string) {
			t.Helper()
			files, err := filepath.Glob(path + ".wuko-archives/*.gz")
			if err != nil || len(files) != len(want) {
				t.Fatalf("archives %v, want %v (%v)", files, want, err)
			}
			for i, f := range files {
				file, err := os.Open(f)
				if err != nil {
					t.Fatal(err)
				}
				r, err := gzip.NewReader(file)
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(r)
				r.Close()
				file.Close()
				if err != nil || string(got) != want[i] {
					t.Fatalf("got %q, want %q (%v)", got, want[i], err)
				}
			}
		}
		write("12345678")
		check()
		time.Sleep(time.Minute)
		write("a")
		check("12345678")
		time.Sleep(59 * time.Minute)
		write("b")
		check("12345678")
		time.Sleep(time.Minute)
		write("c")
		check("12345678", "ab")
		time.Sleep(time.Minute)
		write("oversized")
		check("ab", "c")
		time.Sleep(4 * time.Hour)
		write("z")
		check("oversized")
	})
}

func TestCompressionFailureAndPrune(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now().UTC()
	path := filepath.Join(dir, now.Add(-time.Hour).Format(archiveFormat)+".log")
	testfs.Write(t, path, "original")
	testfs.Write(t, path+".gz", "prior")
	if err := compressArchive(path); err == nil {
		t.Fatal("overwrote destination")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatal("lost original")
	}
	testfs.Write(t, path+".unrelated", "keep")
	if err := (rotation{MaxAge: time.Minute}).prune(dir, now); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 || !strings.HasSuffix(files[0].Name(), ".unrelated") {
		t.Fatal(files)
	}
}

func TestConcurrentRotation(t *testing.T) {
	t.Parallel()
	if path := os.Getenv("WUKO_TEST_ROTATE_PATH"); path != "" {
		f := &fileWriter{path: path, policy: &rotation{bytes: 80}, failed: func(err error) { t.Error(err) }}
		defer f.maintenance.Wait()
		for i := range 20 {
			if _, err := fmt.Fprintf(f, "{\"id\":\"%s-%02d\"}\n", os.Getenv("WUKO_TEST_ROTATE_ID"), i); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	path := filepath.Join(t.TempDir(), "shared")
	children := make([]*exec.Cmd, 2)
	for i := range children {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConcurrentRotation$")
		cmd.Env = append(os.Environ(), "WUKO_TEST_ROTATE_PATH="+path, fmt.Sprintf("WUKO_TEST_ROTATE_ID=%d", i))
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children[i] = cmd
	}
	for _, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(path + ".wuko-archives/*.log")
	seen := map[string]int{}
	for _, f := range append(files, path) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			seen[line]++
		}
	}
	if len(seen) != 40 {
		t.Fatal(seen)
	}
	for i := range children {
		for j := range 20 {
			if seen[fmt.Sprintf("{\"id\":\"%d-%02d\"}", i, j)] != 1 {
				t.Fatal(seen)
			}
		}
	}
}

func TestRotationKeepsRecordWhenMaintenanceFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit")
	var failure error
	f := &fileWriter{path: path, policy: &rotation{bytes: 4, Compress: true}, failed: func(err error) { failure = err }}
	if _, err := f.Write([]byte("old\n")); err != nil {
		t.Fatal(err)
	}
	// A directory at the lock's path makes maintenance fail after the rename.
	if err := os.Mkdir(filepath.Join(f.archiveDir(), "maintenance.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("new\n")); err != nil {
		t.Fatal(err)
	}
	f.maintenance.Wait()
	if failure == nil {
		t.Error("maintenance failure not reported")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new\n" {
		t.Fatalf("active file %q: %v", data, err)
	}
}

func TestWriteDoesNotWaitForMaintenance(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit")
	f := &fileWriter{path: path, policy: &rotation{bytes: 4, Compress: true}, failed: func(err error) { t.Error(err) }}
	if _, err := f.Write([]byte("one\n")); err != nil {
		t.Fatal(err)
	}
	lock, err := filelock.Acquire(t.Context(), filepath.Join(f.archiveDir(), "maintenance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("two\n")); err != nil {
		t.Fatal(err)
	}
	f.maintenance.Wait()
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("six\n")); err != nil {
		t.Fatal(err)
	}
	f.maintenance.Wait()
	// The later pass also compresses the archive that was skipped.
	if files, _ := filepath.Glob(f.archiveDir() + "/*.gz"); len(files) != 2 {
		t.Fatal(files)
	}
}
