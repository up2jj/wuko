package ssh

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/steps/file"
)

func TestFakeSSHInspection(t *testing.T) {
	provider, request := fakeProvider(t)
	// Give the server a deterministic PATH with no checksum utilities.
	bin := t.TempDir()
	for _, name := range []string{"mkdir", "cat", "rm", "sh", "head", "dirname", "stat"} {
		if name == "stat" && runtime.GOOS == "darwin" {
			testfs.WriteFile(t, filepath.Join(bin, name), []byte(`#!/bin/sh
if [ "$1" = -Lc ]; then exec /usr/bin/stat -Lf '%z %Xp %m' "$4"; fi
exec /usr/bin/stat -f '%z %Xp %m' "$4"
`), 0755)
			continue
		}
		source, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(source, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	request.Env["PATH"] = bin
	opened, err := provider.Open(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	s := opened.(*session)
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	name := "team's report.jpg"
	testfs.Write(t, filepath.Join(request.RunDir, name), "local")
	testfs.Write(t, filepath.Join(provider.config.Directory, "data.pdf"), "%PDF-1.7\n")
	if err := os.Symlink("data.pdf", filepath.Join(provider.config.Directory, name)); err != nil {
		t.Fatal(err)
	}
	req := step.Request{Executor: s, RunDir: request.RunDir}
	raw := map[string]any{"operation": "type", "path": name}
	if _, err := steptest.Build(t, file.New, raw).Run(t.Context(), req); err == nil {
		t.Fatal("followed link by default")
	}
	raw["follow_symlinks"] = true
	got, err := steptest.Build(t, file.New, raw).Run(t.Context(), req)
	if err != nil || got.Outputs["match"] != "mismatch" || got.Outputs["mime_type"] != "application/pdf" || got.Outputs["size"] != int64(9) {
		t.Fatalf("type = %v, %v", got, err)
	}
	raw["operation"] = "checksum"
	for algorithm, sum := range map[string]string{
		"sha256": "0716f9264c9fe19f5d7455276107f3ddcc1d3497f63d60689a73558ae8a1bf5e",
		"sha512": "bc3a2934aef2582c7dbf748f46dcb6be3a70f43b6dd335efedda0ac12db31b0a4c4e4eecf2798a9b4400a5ee5eda9cfcd9aea4285bd9703df6d2498f3d4a477a",
		"sha1":   "eebe4e01aa9b893bfff8bf5a8cd9a0ba1d939d44",
		"md5":    "b491de58ba84d5e12333a236add6ddb5",
	} {
		raw["algorithm"] = algorithm
		runner := steptest.Build(t, file.New, raw)
		got, err := runner.Run(t.Context(), req)
		if err != nil || got.Outputs["checksum"] != sum || got.Outputs["size"] != int64(9) {
			t.Fatalf("stream %s = %v, %v", algorithm, got, err)
		}
		// Native computation must open the remote file on stdin, and send
		// no file data to the writer.
		testfs.WriteFile(t, filepath.Join(bin, algorithm+"sum"), []byte("#!/bin/sh\nread -r line && [ \"$line\" = '%PDF-1.7' ] || exit 1\necho '"+sum+"  -'\n"), 0755)
		info, err := s.InspectFile(t.Context(), name, executor.InspectOptions{FollowSymlinks: true, Algorithm: algorithm}, nil)
		if err != nil || info.Checksum != sum || info.Size != 9 {
			t.Fatalf("native %s = %v, %v", algorithm, info, err)
		}
	}
	testfs.WriteFile(t, filepath.Join(bin, "sha256sum"), []byte("#!/bin/sh\nexit 127\n"), 0755)
	raw["algorithm"] = "sha256"
	if got, err := steptest.Build(t, file.New, raw).Run(t.Context(), req); err == nil || got.Outputs != nil {
		t.Fatalf("failed tool retried: %v, %v", got, err)
	}
}

// Simulate a broken transport or cancellation after the first bytes arrive.
// The remote group must be stopped before the step returns.
func TestSSHInspectionInterrupted(t *testing.T) {
	t.Parallel()
	for _, cancelRead := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		stopped := false
		s := &session{config: ExecutorConfig{Host: "fake", Directory: "/remote"}, remoteDir: "/private"}
		s.run = func(transport context.Context, opts process.Options) (process.Result, error) {
			cmd := opts.Args[len(opts.Args)-1]
			switch {
			case strings.Contains(cmd, "if stat "):
				return process.Result{Stdout: "100 81a4 0"}, nil
			case strings.HasPrefix(cmd, "exec sh -c "+quote(stopScript)):
				stopped = true
			case strings.Contains(cmd, quote(runScript)):
				if opts.Stdout == nil {
					return process.Result{Stdout: "stream\n"}, nil
				}
				_, _ = io.WriteString(opts.Stdout, "part")
				if cancelRead {
					cancel()
					<-transport.Done()
				}
				return process.Result{}, io.ErrUnexpectedEOF
			case strings.Contains(cmd, "status"):
				return process.Result{Stdout: "0"}, nil
			}
			return process.Result{}, nil
		}
		runner := steptest.Build(t, file.New, map[string]any{"operation": "checksum", "path": "/remote/file"})
		got, err := runner.Run(ctx, step.Request{Executor: s})
		cancel()
		if err == nil || got.Outputs != nil || !stopped || cancelRead && !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, %v, stopped=%t", got, err, stopped)
		}
	}
}
