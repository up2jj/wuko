// Package fileinspect implements the shared SSH and Docker checksum protocol.
package fileinspect

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"github.com/up2jj/wuko/process"
)

// Open as the execution user even when only sampling or when a missing
// command requires streaming through Docker's privileged archive API.
// Prefix tool output so no tool can accidentally signal a missing command.
const probeScript = `set -eu
[ -f "$1" ] || exit 1
[ -r "$1" ] || { printf 'unreadable\n'; exit 1; }
exec < "$1"
if [ -z "$2" ] || ! command -v "$2" >/dev/null 2>&1; then
  printf 'stream\n'
else
  printf 'checksum '
  exec "$2"
fi`

// Probe returns an empty digest only when a stream was requested or the
// checksum utility is absent. A failed command never triggers a retry.
func Probe(ctx context.Context, run func(context.Context, process.Options) (process.Result, error), shell, path, algorithm string) (string, error) {
	var tool string
	switch algorithm {
	case "":
	case "sha256", "sha512", "sha1", "md5":
		tool = algorithm + "sum"
	default:
		return "", fmt.Errorf("unsupported checksum algorithm %q", algorithm)
	}
	result, err := run(ctx, process.Options{
		Command: shell, Args: []string{"-c", probeScript, "wuko", path, tool},
		Dir: "/", Env: map[string]string{}, StdoutPolicy: process.OutputCapture, StderrPolicy: process.OutputCapture, CaptureLimit: 1024,
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		if result.Stdout == "unreadable\n" {
			return "", fmt.Errorf("opening file on target: %w", fs.ErrPermission)
		}
		return "", fmt.Errorf("inspecting file on target: %w", err)
	}
	if result.StdoutTruncated || result.ExitCode != 0 {
		return "", fmt.Errorf("incomplete checksum response from target")
	}
	if result.Stdout == "stream\n" {
		return "", nil
	}
	fields := strings.Fields(result.Stdout)
	if tool == "" || len(fields) != 3 || fields[0] != "checksum" || fields[2] != "-" {
		return "", fmt.Errorf("invalid checksum response from target")
	}
	return fields[1], nil
}
