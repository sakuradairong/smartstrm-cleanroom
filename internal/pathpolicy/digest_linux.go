package pathpolicy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// DigestFileAt streams regular files through a pinned parent, without following
// links or allocating memory proportional to an asset's size.
func DigestFileAt(ctx context.Context, parent *os.File, name string) (string, int64, error) {
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(name), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", 0, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("output must be a regular file")
	}
	h := sha256.New()
	buf := make([]byte, 64<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
			size += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

func (c *CapturedFile) RemoveIfDigest(ctx context.Context, digest string, size int64) (bool, error) {
	actual, actualSize, err := DigestFileAt(ctx, c.directory, "entry")
	if err != nil {
		return false, err
	}
	if actual != digest || actualSize != size {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := unix.Unlinkat(int(c.directory.Fd()), "entry", 0); err != nil {
		return false, err
	}
	c.pending = false
	return true, nil
}
