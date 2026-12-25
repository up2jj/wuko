package file

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/step"
)

var checksumAlgorithms = map[string]func() hash.Hash{
	"sha256": sha256.New, "sha512": sha512.New,
	"sha1": sha1.New, "md5": md5.New,
}

func validDigest(value string, size int) bool {
	if len(value) != hex.EncodedLen(size) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (r *Runner) validateChecksum(resolved bool) error {
	algorithm := r.config.Algorithm
	if !resolved && templated(algorithm) {
		return nil
	}
	newHash, ok := checksumAlgorithms[algorithm]
	if !ok {
		return fmt.Errorf("algorithm must be sha256, sha512, sha1, or md5")
	}
	if r.present["expected"] && (resolved || !templated(r.config.Expected)) {
		size := newHash().Size()
		if !validDigest(r.config.Expected, size) {
			return fmt.Errorf("expected must contain exactly %d hexadecimal digits for %s", hex.EncodedLen(size), algorithm)
		}
	}
	return nil
}

// Check the length independently of the transport, including when a remote
// command reports success after sending only part of the file.
type inspectionWriter struct {
	ctx context.Context
	dst io.Writer
	n   int64
}

func (w *inspectionWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.dst.Write(data)
	w.n += int64(n)
	return n, err
}

func (r *Runner) inspect(ctx context.Context, target executor.FileSystem, path string) (step.Result, error) {
	inspector, ok := target.(executor.FileInspector)
	if !ok {
		return step.Result{}, fmt.Errorf("file %s: this executor does not support file inspection", r.config.Operation)
	}
	options := executor.InspectOptions{Algorithm: r.config.Algorithm, FollowSymlinks: r.config.FollowSymlinks}
	var sample bytes.Buffer
	var digest hash.Hash
	writer := &inspectionWriter{ctx: ctx, dst: &sample}
	if options.Algorithm != "" {
		digest = checksumAlgorithms[options.Algorithm]()
		writer.dst = digest
	}
	info, err := inspector.InspectFile(ctx, path, options, writer)
	if err != nil {
		return step.Result{}, fmt.Errorf("file %s %s: %w", r.config.Operation, path, err)
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	want := info.Size
	if digest == nil {
		want = min(want, executor.MIMEPrefixSize)
	} else if info.Checksum != "" {
		want = 0
	}
	if info.Size < 0 || writer.n != want {
		return step.Result{}, fmt.Errorf("reading %s: received %d bytes, expected %d", path, writer.n, want)
	}
	outputs := map[string]any{"path": path, "size": info.Size}
	if digest == nil {
		content := http.DetectContentType(sample.Bytes())
		extension := mime.TypeByExtension(filepath.Ext(r.config.Path))
		outputs["mime_type"], outputs["extension_mime_type"] = content, extension
		outputs["match"] = mimeMatch(content, extension, info.Size)
	} else {
		sum := info.Checksum
		if sum == "" {
			sum = hex.EncodeToString(digest.Sum(nil))
		} else if !validDigest(sum, digest.Size()) {
			return step.Result{}, fmt.Errorf("invalid %s checksum from executor", options.Algorithm)
		}
		if r.present["expected"] && !strings.EqualFold(sum, r.config.Expected) {
			return step.Result{}, fmt.Errorf("%s checksum mismatch for %s", options.Algorithm, path)
		}
		outputs["algorithm"], outputs["checksum"] = options.Algorithm, strings.ToLower(sum)
	}
	return step.Result{Outputs: outputs}, nil
}

// mimeAliases maps extension types to the names http.DetectContentType uses for the same
// format. MIME tables differ between hosts, so several spellings can occur.
var mimeAliases = map[string]string{
	"application/gzip":         "application/x-gzip",
	"application/xml":          "text/xml",
	"application/vnd.rar":      "application/x-rar-compressed",
	"application/x-rar":        "application/x-rar-compressed",
	"audio/ogg":                "application/ogg",
	"video/ogg":                "application/ogg",
	"audio/wav":                "audio/wave",
	"audio/x-wav":              "audio/wave",
	"audio/vnd.wave":           "audio/wave",
	"audio/x-aiff":             "audio/aiff",
	"audio/webm":               "video/webm",
	"video/x-msvideo":          "video/avi",
	"video/vnd.avi":            "video/avi",
	"image/vnd.microsoft.icon": "image/x-icon",
	"image/x-ms-bmp":           "image/bmp",
}

func mimeMatch(content, extension string, size int64) string {
	detected, _, err := mime.ParseMediaType(content)
	declared, _, extErr := mime.ParseMediaType(extension)
	if alias, ok := mimeAliases[declared]; ok {
		declared = alias
	}
	switch {
	case size == 0 || err != nil || extErr != nil || detected == "application/octet-stream" || declared == "application/octet-stream":
		return "unknown"
	case detected == declared:
		return "match"
	case detected == "text/plain" || genericContainer(detected, declared):
		return "unknown"
	default:
		return "mismatch"
	}
}

// genericContainer reports whether the signature identifies only the container on which the
// declared format is built, which neither confirms nor contradicts the extension.
func genericContainer(detected, declared string) bool {
	switch detected {
	case "application/zip":
		return strings.HasSuffix(declared, "+zip") ||
			strings.HasPrefix(declared, "application/vnd.openxmlformats-officedocument.") ||
			strings.HasPrefix(declared, "application/vnd.oasis.opendocument.") ||
			strings.HasPrefix(declared, "application/vnd.ms-") && strings.HasSuffix(declared, ".macroenabled.12") ||
			declared == "application/java-archive" || declared == "application/x-java-archive" ||
			declared == "application/vnd.android.package-archive"
	case "text/xml", "text/html":
		// XML that opens with a comment is sniffed as HTML.
		return declared == "text/xml" || strings.HasSuffix(declared, "+xml")
	case "video/mp4":
		return declared == "audio/mp4" || declared == "audio/mp4a-latm" || declared == "audio/x-m4a" ||
			declared == "video/x-m4v" || declared == "video/quicktime"
	case "video/webm":
		return declared == "video/x-matroska" || declared == "video/matroska" || declared == "audio/x-matroska"
	default:
		return false
	}
}
