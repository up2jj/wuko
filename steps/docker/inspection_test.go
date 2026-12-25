package docker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/process"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/steps/file"
)

type inspectionClient struct {
	*filesystemClient
	archives []string
	stream   io.ReadCloser
}

func (c *inspectionClient) ExecAttach(ctx context.Context, id string, opts client.ExecAttachOptions) (client.ExecAttachResult, error) {
	return c.fakeClient.ExecAttach(ctx, id, opts)
}

func (c *inspectionClient) CopyFromContainer(ctx context.Context, id string, opts client.CopyFromContainerOptions) (client.CopyFromContainerResult, error) {
	c.archives = append(c.archives, opts.SourcePath)
	if c.stream != nil {
		return client.CopyFromContainerResult{Content: c.stream}, nil
	}
	return c.filesystemClient.CopyFromContainer(ctx, id, opts)
}

func inspectionFixture() (*inspectionClient, *dockerExecutorSession) {
	c := &inspectionClient{filesystemClient: newFilesystemClient()}
	c.stat["/workspace/report.jpg"] = container.PathStat{Mode: fs.ModeSymlink, LinkTarget: "assets/file.pdf"}
	c.stat["/workspace/assets/file.pdf"] = container.PathStat{Size: 9}
	c.content["/workspace/assets/file.pdf"] = []byte("%PDF-1.7\n")
	c.output = multiplexedOutput("stream\n", "")
	session := filesystemSession(c, "/host", pathMapping{source: "/host", target: "/workspace"})
	session.config.User = "1001"
	return c, session
}

func TestDockerInspection(t *testing.T) {
	t.Parallel()
	const sum = "0716f9264c9fe19f5d7455276107f3ddcc1d3497f63d60689a73558ae8a1bf5e"
	for _, tc := range []struct {
		name, operation, response, key, want string
		archive                              bool
	}{
		{"native", "checksum", "checksum " + strings.ToUpper(sum) + "  -\n", "checksum", sum, false},
		{"stream", "checksum", "stream\n", "checksum", sum, true},
		{"type", "type", "stream\n", "match", "mismatch", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, s := inspectionFixture()
			c.output = multiplexedOutput(tc.response, "")
			runner := steptest.Build(t, file.New, map[string]any{"operation": tc.operation, "path": "report.jpg", "follow_symlinks": true})
			got, err := runner.Run(t.Context(), step.Request{RunDir: "/host", Executor: s})
			if err != nil || got.Outputs[tc.key] != tc.want || got.Outputs["size"] != int64(9) || got.Outputs["path"] != "/host/report.jpg" {
				t.Fatalf("got %v, %v", got, err)
			}
			if c.execOptions.User != "1001" || c.execOptions.Cmd[4] != "/workspace/report.jpg" {
				t.Fatalf("exec = %#v", c.execOptions)
			}
			if tc.archive {
				if len(c.archives) != 1 || c.archives[0] != "/workspace/assets/file.pdf" {
					t.Fatalf("archives = %v", c.archives)
				}
			} else if len(c.archives) != 0 {
				t.Fatal("native checksum fetched file")
			}
		})
	}
}

func TestDockerInspectionRejectsUnsafeReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, response string
		exit           int64
		mode           fs.FileMode
		follow         bool
	}{
		{"denied", "unreadable\n", 1, 0, false},
		{"tool exit", "stream\n", 127, 0, false},
		{"invalid digest", "checksum bad  -\n", 0, 0, false},
		{"malformed", "checksum stream\n", 0, 0, false},
		{"link", "stream\n", 0, fs.ModeSymlink, false},
		{"broken", "stream\n", 0, fs.ModeSymlink, true},
		{"fifo", "stream\n", 0, fs.ModeNamedPipe, true},
		{"directory", "stream\n", 0, fs.ModeDir, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, s := inspectionFixture()
			c.exitCode = tc.exit
			c.output = multiplexedOutput(tc.response, "")
			c.stat["/workspace/report.jpg"] = container.PathStat{Mode: tc.mode, LinkTarget: "unknown"}
			runner := steptest.Build(t, file.New, map[string]any{"operation": "checksum", "path": "report.jpg", "follow_symlinks": tc.follow})
			got, err := runner.Run(t.Context(), step.Request{Executor: s, RunDir: "/host"})
			if tc.name == "denied" && !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("permission error = %v", err)
			}
			if err == nil || got.Outputs != nil || len(c.archives) > 0 {
				t.Fatalf("got %v, %v, archives %v", got, err, c.archives)
			}
		})
	}
}

func TestDockerInspectionTruncatedArchive(t *testing.T) {
	t.Parallel()
	c, s := inspectionFixture()
	data, err := buildArchive(archiveEntry{name: "file.pdf", data: []byte("%PDF-1.7\n")})
	if err != nil {
		t.Fatal(err)
	}
	c.stream = io.NopCloser(bytes.NewReader(data[:515]))
	_, err = s.InspectFile(t.Context(), "/workspace/assets/file.pdf", executor.InspectOptions{Algorithm: "sha256"}, io.Discard)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated read = %v", err)
	}
}

func TestDockerInspectionCancellationClosesArchive(t *testing.T) {
	t.Parallel()
	c, s := inspectionFixture()
	reader, writer := io.Pipe()
	defer writer.Close()
	c.stream = reader
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.InspectFile(ctx, "/workspace/assets/file.pdf", executor.InspectOptions{Algorithm: "sha256"}, io.Discard)
		done <- err
	}()
	if _, err := writer.Write([]byte("partial header")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	if _, err := writer.Write([]byte("more")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("archive still open: %v", err)
	}
}

func TestDockerInspectionKeepsContainerWhenSiblingIsCanceled(t *testing.T) {
	t.Parallel()
	c, s := inspectionFixture()
	data, err := buildArchive(archiveEntry{name: "file.pdf", data: []byte("%PDF-1.7\n")})
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer writer.Close()
	c.stream = reader
	done := make(chan error, 1)
	go func() {
		_, err := s.InspectFile(t.Context(), "/workspace/assets/file.pdf", executor.InspectOptions{Algorithm: "sha256"}, io.Discard)
		done <- err
	}()
	// The write returns once the inspection is reading the archive, so its probe is over.
	if _, err := writer.Write(data[:100]); err != nil {
		t.Fatal(err)
	}
	// The probe was the first attach; block the second, which is the sibling below.
	c.blockingAttaches = 2
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Run(ctx, process.Options{Command: "sleep", Dir: "/host", Stdout: io.Discard, Stderr: io.Discard}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sibling error = %v", err)
	}
	if c.removed {
		t.Fatal("canceled sibling removed the container during an inspection")
	}
	if _, err := writer.Write(data[100:]); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("inspection = %v", err)
	}
	if s.active != 0 {
		t.Fatalf("active = %d after inspection", s.active)
	}
}
