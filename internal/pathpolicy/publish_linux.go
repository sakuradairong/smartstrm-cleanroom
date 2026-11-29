package pathpolicy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// AtomicFileAt writes and syncs a 0644 regular file through the already pinned
// parent. No publication may replace a symlink or special file. Without
// overwrite, RENAME_NOREPLACE arbitrates concurrent publishers atomically.
func AtomicFileAt(ctx context.Context, parent *os.File, name string, overwrite bool, write func(io.Writer) error) error {
	if err := checkBaseName(name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	temporary := ".smartstrm-copy-" + hex.EncodeToString(random)
	fd, err := unix.Openat(int(parent.Fd()), temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), temporary)
	defer unix.Unlinkat(int(parent.Fd()), temporary, 0)
	if err = write(file); err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = file.Chmod(0644)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = publishRegularAt(parent, temporary, name, overwrite); err != nil {
		return err
	}
	return parent.Sync()
}

func publishRegularAt(parent *os.File, temporary, name string, overwrite bool) (err error) {
	parentFD := int(parent.Fd())
	if !overwrite {
		return unix.Renameat2(parentFD, temporary, parentFD, name, unix.RENAME_NOREPLACE)
	}
	// A pre-rename stat cannot enforce "replace only regular files": the
	// entry can change immediately after it. Capture it, validate in the
	// private namespace, then publish without replacing any new arrival.
	// Readers may see a brief absence. On failure Close restores the old
	// entry, or retains recovery material if a competing writer took its name.
	captured, err := CaptureFileAt(parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return unix.Renameat2(parentFD, temporary, parentFD, name, unix.RENAME_NOREPLACE)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, captured.Close()) }()
	info, err := StatFileAt(captured.directory, "entry")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("target %q must be a regular file", name)
	}
	if err = unix.Renameat2(parentFD, temporary, parentFD, name, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	// The old regular inode is now superseded; never remove the public name.
	if err = unix.Unlinkat(int(captured.directory.Fd()), "entry", 0); err != nil {
		return err
	}
	captured.pending = false
	return nil
}
