package file

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/internal/testfs"
	"github.com/up2jj/wuko/step"
)

func TestChecksumVectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data string
		sums       map[string]string
	}{
		{"empty", "", map[string]string{
			"sha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			"sha512": "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e",
			"sha1":   "da39a3ee5e6b4b0d3255bfef95601890afd80709",
			"md5":    "d41d8cd98f00b204e9800998ecf8427e",
		}},
		{"text", "abc", map[string]string{
			"sha256": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
			"sha512": "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
			"sha1":   "a9993e364706816aba3e25717850c26c9cd0d89d",
			"md5":    "900150983cd24fb0d6963f7d28e17f72",
		}},
		{"binary", "\x00\xff\x01\x0a", map[string]string{
			"sha256": "bcd904c0c37d8af56d97c8c3e6be8ec3de17751ca65c0fc3b1882af57980072d",
			"sha512": "cf1f449114d921c195aa7170227c23da7cb2c6507f2b1066ef8f076c2d10ca9b5ea43a9d3ee0492af767f353dbccb3b0848625da48a6ea2690d4221560826220",
			"sha1":   "61ba5f8684208f6a065cdce65decc06433eb26c4",
			"md5":    "e6bab3f4ebb543ee4a1ab29f41570114",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "bytes")
			testfs.Write(t, path, tc.data)
			for algorithm, sum := range tc.sums {
				raw := map[string]any{"operation": "checksum", "path": "bytes", "algorithm": algorithm, "expected": strings.ToUpper(sum)}
				got, err := steptest.Build(t, New, raw).Run(t.Context(), step.Request{RunDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"path": path, "size": int64(len(tc.data)), "algorithm": algorithm, "checksum": sum}
				if diff := cmp.Diff(want, got.Outputs); diff != "" {
					t.Errorf("%s (-want +got)\n%s", algorithm, diff)
				}
			}
			renamed := filepath.Join(dir, "renamed")
			if err := os.Rename(path, renamed); err != nil {
				t.Fatal(err)
			}
			got, err := steptest.Build(t, New, map[string]any{"operation": "checksum", "path": renamed}).Run(t.Context(), step.Request{})
			if err != nil || got.Outputs["algorithm"] != "sha256" || got.Outputs["checksum"] != tc.sums["sha256"] {
				t.Fatalf("default checksum = %v, %v", got, err)
			}
		})
	}
}

func TestInspectionValidation(t *testing.T) {
	t.Parallel()
	for _, raw := range []map[string]any{
		{"operation": "checksum", "algorithm": "sha224"},
		{"operation": "checksum", "algorithm": ""},
		{"operation": "checksum", "expected": ""},
		{"operation": "checksum", "expected": nil},
		{"operation": "checksum", "expected": 42},
		{"operation": "checksum", "expected": strings.Repeat("x", 64)},
		{"operation": "checksum", "expected": "sha256:" + strings.Repeat("0", 64)},
		{"operation": "checksum", "algorithm": "sha512", "expected": strings.Repeat("0", 64)},
		{"operation": "type", "expected": strings.Repeat("0", 64)},
		{"operation": "type", "algorithm": "sha256"},
		{"operation": "read", "algorithm": "md5"},
	} {
		raw["path"] = "file"
		if _, err := New(raw); err == nil {
			t.Errorf("accepted %v", raw)
		}
	}
	for _, key := range []string{"expected", "algorithm"} {
		if _, err := New(map[string]any{"operation": "checksum", "path": "file", key: step.DeferredValue{}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFileType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, data, detected, match string }{
		{"icon.PNG", "\x89PNG\r\n\x1a\n" + strings.Repeat("a", 4096), "image/png", "match"},
		{"report.jpg", "%PDF-1.7\n", "application/pdf", "mismatch"},
		{"empty.txt", "", "text/plain; charset=utf-8", "unknown"},
		{"file", "%PDF-1.7", "application/pdf", "unknown"},
		{"file.wuko-unknown", "%PDF-1.7", "application/pdf", "unknown"},
		{"file.json", `{"value":1}`, "text/plain; charset=utf-8", "unknown"},
		{"file.txt", "abc", "text/plain; charset=utf-8", "match"},
		{"binary.jpg", "\x00\x01", "application/octet-stream", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), tc.name)
			testfs.Write(t, path, tc.data)
			got, err := steptest.Build(t, New, map[string]any{"operation": "type", "path": path}).Run(t.Context(), step.Request{})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"path": path, "size": int64(len(tc.data)), "mime_type": tc.detected, "extension_mime_type": mime.TypeByExtension(filepath.Ext(path)), "match": tc.match}
			if diff := cmp.Diff(want, got.Outputs); diff != "" {
				t.Errorf("(-want +got)\n%s", diff)
			}
		})
	}
}

func TestMIMEMatch(t *testing.T) {
	t.Parallel()
	// Extension types are fixed here because the MIME table depends on the host.
	for _, tc := range []struct{ content, extension, want string }{
		{"text/plain; charset=utf-8", "text/plain", "match"},
		{"\x1f\x8b\x08", "application/gzip", "match"},
		{"RIFF\x00\x00\x00\x00WAVE", "audio/x-wav", "match"},
		{"RIFF\x00\x00\x00\x00AVI ", "video/x-msvideo", "match"},
		{"OggS\x00", "audio/ogg", "match"},
		{"<?xml version=\"1.0\"?>", "application/xml", "match"},
		{"<?xml version=\"1.0\"?>", "image/svg+xml", "unknown"},
		{"<!-- icon --><svg/>", "image/svg+xml", "unknown"},
		{"<?xml version=\"1.0\"?>", "image/png", "mismatch"},
		{"PK\x03\x04", "application/java-archive", "unknown"},
		{"PK\x03\x04", "application/epub+zip", "unknown"},
		{"PK\x03\x04", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "unknown"},
		{"PK\x03\x04", "application/pdf", "mismatch"},
		{"\x1f\x8b\x08", "application/zip", "mismatch"},
		{"\x1a\x45\xdf\xa3", "video/x-matroska", "unknown"},
	} {
		content := http.DetectContentType([]byte(tc.content))
		if got := mimeMatch(content, tc.extension, 1); got != tc.want {
			t.Errorf("mimeMatch(%q, %q) = %q, want %q", content, tc.extension, got, tc.want)
		}
	}
}

func TestInspectionSymlinksAndSpecialFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testfs.Write(t, filepath.Join(dir, "target.pdf"), "%PDF-1.7\n")
	for name, target := range map[string]string{"report.jpg": "link", "link": "target.pdf", "loop": "loop", "broken": "missing", "pipe-link": "pipe"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"checksum", "type"} {
		for _, name := range []string{"report.jpg", "loop", "broken", ".", "pipe", "pipe-link", os.DevNull} {
			for _, follow := range []bool{false, true} {
				raw := map[string]any{"operation": op, "path": name}
				if follow {
					raw["follow_symlinks"] = true
				}
				got, err := steptest.Build(t, New, raw).Run(t.Context(), step.Request{RunDir: dir})
				if name != "report.jpg" || !follow {
					if err == nil || got.Outputs != nil {
						t.Errorf("accepted %v", raw)
					}
					continue
				}
				if err != nil || got.Outputs["path"] != filepath.Join(dir, name) || got.Outputs["size"] != int64(9) {
					t.Fatalf("%v = %v, %v", raw, got, err)
				}
				if op == "type" && got.Outputs["match"] != "mismatch" || op == "checksum" && got.Outputs["checksum"] != "0716f9264c9fe19f5d7455276107f3ddcc1d3497f63d60689a73558ae8a1bf5e" {
					t.Errorf("unexpected %v", got)
				}
			}
		}
	}
}

type inspectionSession struct {
	*targetSession
	inspect func(io.Writer) (executor.Inspection, error)
}

func (s inspectionSession) InspectFile(_ context.Context, _ string, _ executor.InspectOptions, dst io.Writer) (executor.Inspection, error) {
	return s.inspect(dst)
}

func TestInspectionErrorsNeverFallBackToHost(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "file")
	testfs.Write(t, path, "abc")
	runner := remoteRunner(t, map[string]any{"operation": "checksum", "path": path, "expected": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"})
	if _, err := runner.Run(t.Context(), step.Request{Executor: newTargetSession()}); err == nil || !strings.Contains(err.Error(), "does not support file inspection") {
		t.Fatalf("unsupported target = %v", err)
	}
	for _, tc := range []struct {
		name, content, sum string
		err                error
	}{
		{"access", "", "", os.ErrPermission},
		{"failure", "", "", errors.New("tool failed")},
		{"invalid", "", "garbage", nil},
		{"mismatch", "", strings.Repeat("0", 64), nil},
		{"short", "ab", "", nil},
		{"interrupted", "abc", "", io.ErrUnexpectedEOF},
		{"canceled", "abc", "", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			session := inspectionSession{newTargetSession(), func(dst io.Writer) (executor.Inspection, error) {
				calls++
				_, _ = io.WriteString(dst, tc.content)
				return executor.Inspection{Size: 3, Checksum: tc.sum}, tc.err
			}}
			got, err := runner.Run(t.Context(), step.Request{Executor: session})
			if err == nil || got.Outputs != nil || calls != 1 {
				t.Fatalf("got %v, %v, calls=%d", got, err, calls)
			}
		})
	}
}

// Observe the real local stream at the executor boundary.
type measuredInspection struct {
	*targetSession
	chunks int
	bytes  int
	cancel context.CancelFunc
}

func (s *measuredInspection) InspectFile(ctx context.Context, path string, opts executor.InspectOptions, dst io.Writer) (executor.Inspection, error) {
	return (executor.LocalFileSystem{}).InspectFile(ctx, path, opts, io.MultiWriter(dst, s))
}

func (s *measuredInspection) Write(p []byte) (int, error) {
	s.chunks++
	s.bytes += len(p)
	if s.cancel != nil {
		s.cancel()
	}
	return len(p), nil
}

func TestInspectionBoundsAndCancellation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "large")
	const size = 4 << 20
	testfs.Write(t, path, strings.Repeat("x", size))
	for _, tc := range []struct {
		operation string
		interrupt bool
	}{
		{"type", false}, {"checksum", false}, {"checksum", true},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		s := &measuredInspection{targetSession: newTargetSession()}
		if tc.interrupt {
			s.cancel = cancel
		}
		runner := remoteRunner(t, map[string]any{"operation": tc.operation, "path": path})
		got, err := runner.Run(ctx, step.Request{Executor: s})
		cancel()
		switch {
		case tc.interrupt:
			if !errors.Is(err, context.Canceled) || got.Outputs != nil || s.chunks != 1 || s.bytes >= size {
				t.Errorf("canceled after %d bytes: %v, %v", s.bytes, got, err)
			}
		case err != nil || got.Outputs["size"] != int64(size):
			t.Fatalf("got %v, %v", got, err)
		case tc.operation == "type" && s.bytes != 512:
			t.Errorf("sampled %d bytes", s.bytes)
		case tc.operation == "checksum" && (s.chunks < 2 || s.bytes != size):
			t.Errorf("received %d chunks, %d bytes", s.chunks, s.bytes)
		}
	}
}
