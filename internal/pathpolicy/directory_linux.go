package pathpolicy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// OpenDirectoryAt opens a relative directory one component at a time without
// following links. The caller owns the returned fd; parent remains open.
// Reject .. before cleaning so no intermediate component can escape parent.
func OpenDirectoryAt(parent *os.File, relative string) (*os.File, error) {
	if relative == "" || filepath.IsAbs(relative) {
		return nil, fmt.Errorf("directory must be relative")
	}
	parts := strings.Split(relative, string(filepath.Separator))
	for _, part := range parts {
		if part == ".." {
			return nil, fmt.Errorf("directory must not contain ..")
		}
	}
	fd, err := unix.Openat(int(parent.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("open safe subdirectory %q: %w", relative, err)
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), filepath.Join(parent.Name(), relative)), nil
}

func checkBaseName(name string) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("expected a single file name: %q", name)
	}
	return nil
}

// StatFileAt stats the entry itself, including symlinks, without opening FIFO
// or device contents. FileInfo.Name is the basename, never an absolute path.
func StatFileAt(parent *os.File, name string) (os.FileInfo, error) {
	if err := checkBaseName(name); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	return file.Stat()
}
