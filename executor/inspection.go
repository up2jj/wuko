package executor

import (
	"context"
	"fmt"
	"io"
	"os"
	"syscall"
)

// FileInspector extends FileSystem for regular files. For a checksum it returns
// the target's digest or, if the tool is unavailable, streams all bytes to dst.
// With no algorithm it streams only the prefix needed for MIME detection.
// Size always describes the entire file. Implementations must not retry errors
// by switching to another method.
type FileInspector interface {
	InspectFile(ctx context.Context, path string, options InspectOptions, dst io.Writer) (Inspection, error)
}

type InspectOptions struct {
	Algorithm      string
	FollowSymlinks bool
}

type Inspection struct {
	Size     int64
	Checksum string
}

const MIMEPrefixSize = 512

// Stream copies the requested bytes without buffering a whole file.
func (o InspectOptions) Stream(dst io.Writer, src io.Reader) error {
	if o.Algorithm == "" {
		src = io.LimitReader(src, MIMEPrefixSize)
	}
	_, err := io.Copy(dst, src)
	return err
}

func (LocalFileSystem) InspectFile(ctx context.Context, path string, options InspectOptions, dst io.Writer) (Inspection, error) {
	if err := ctx.Err(); err != nil {
		return Inspection{}, err
	}
	stat := os.Lstat
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if options.FollowSymlinks {
		stat = os.Stat
	} else {
		flags |= syscall.O_NOFOLLOW
	}
	info, err := stat(path)
	if err != nil {
		return Inspection{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Inspection{}, fmt.Errorf("symbolic link requires follow_symlinks")
	}
	if !info.Mode().IsRegular() {
		return Inspection{}, fmt.Errorf("not a regular file")
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return Inspection{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return Inspection{}, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return Inspection{}, fmt.Errorf("file changed while opening")
	}
	if err := options.Stream(dst, file); err != nil {
		return Inspection{}, err
	}
	return Inspection{Size: opened.Size()}, ctx.Err()
}
