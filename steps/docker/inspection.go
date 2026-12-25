package docker

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sync"

	"github.com/moby/moby/client"

	"github.com/up2jj/wuko/executor"
	"github.com/up2jj/wuko/internal/fileinspect"
)

func (session *dockerExecutorSession) InspectFile(ctx context.Context, name string, options executor.InspectOptions, dst io.Writer) (executor.Inspection, error) {
	session.mu.Lock()
	original, err := session.prepareFilePath(ctx, name)
	id := session.containerID
	shell, ok := serviceShell(session.config)
	if err != nil {
		session.mu.Unlock()
		return executor.Inspection{}, err
	}
	// Reads below run unlocked, so count this inspection as container activity: a canceled
	// sibling exec must not remove the container underneath it.
	session.active++
	session.mu.Unlock()
	defer func() {
		session.mu.Lock()
		session.active--
		session.mu.Unlock()
	}()
	if !ok {
		return executor.Inspection{}, fmt.Errorf("inspecting a file in Docker requires a shell-backed init")
	}
	target, size, err := session.inspectionTarget(ctx, id, original, options.FollowSymlinks)
	if err != nil {
		return executor.Inspection{}, err
	}
	// Check the original path as the configured user, including permissions
	// on every directory traversed by a link, before requesting archive data.
	sum, err := fileinspect.Probe(ctx, session.Run, shell, original, options.Algorithm)
	if err != nil {
		return executor.Inspection{}, err
	}
	result := executor.Inspection{Size: size, Checksum: sum}
	if sum != "" {
		return result, nil
	}
	copied, err := session.client.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: target})
	if err != nil {
		return executor.Inspection{}, containerPathError("reading", name, err)
	}
	// A canceled read may be blocked waiting for the next archive chunk.
	closeStream := sync.OnceFunc(func() { _ = copied.Content.Close() })
	defer closeStream()
	stop := context.AfterFunc(ctx, closeStream)
	defer stop()
	reader := tar.NewReader(copied.Content)
	header, err := reader.Next()
	if ctx.Err() != nil {
		return executor.Inspection{}, ctx.Err()
	}
	if err != nil {
		return executor.Inspection{}, fmt.Errorf("reading Docker file header: %w", err)
	}
	if header.Typeflag != tar.TypeReg || header.Size != size {
		return executor.Inspection{}, fmt.Errorf("Docker file type or size changed during inspection")
	}
	err = options.Stream(dst, reader)
	if ctx.Err() != nil {
		return executor.Inspection{}, ctx.Err()
	}
	if err != nil {
		return executor.Inspection{}, fmt.Errorf("reading Docker file: %w", err)
	}
	return result, ctx.Err()
}

// LinkTarget is already in the container namespace. Never apply host mount
// mappings a second time, even if an absolute target resembles a host path.
func (session *dockerExecutorSession) inspectionTarget(ctx context.Context, id, target string, follow bool) (string, int64, error) {
	for links := 0; links <= 40; links++ {
		result, err := session.client.ContainerStatPath(ctx, id, client.ContainerStatPathOptions{Path: target})
		if err != nil {
			return "", 0, containerPathError("inspecting", target, err)
		}
		stat := result.Stat
		switch {
		case stat.Mode.IsRegular():
			return target, stat.Size, nil
		case stat.Mode&fs.ModeSymlink == 0:
			return "", 0, fmt.Errorf("not a regular file")
		case !follow:
			return "", 0, fmt.Errorf("symbolic link requires follow_symlinks")
		case stat.LinkTarget == "":
			return "", 0, fmt.Errorf("missing Docker link target")
		case path.IsAbs(stat.LinkTarget):
			target = stat.LinkTarget
		default:
			target = path.Join(path.Dir(target), stat.LinkTarget)
		}
	}
	return "", 0, fmt.Errorf("too many symbolic links")
}
