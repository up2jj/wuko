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
		write := func(data string) {
			t.Helper()
			if _, err := (fileWriter{path, cfg.Rotation}).Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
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
		f := fileWriter{path, &rotation{bytes: 80}}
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
