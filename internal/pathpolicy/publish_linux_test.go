package pathpolicy

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestAtomicFileAtPinsParentAndRejectsLateTargets(t *testing.T) {
	for _, kind := range []string{"absent", "regular", "symlink", "fifo", "directory"} {
		for _, overwrite := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/no-replace", true: "/overwrite"}[overwrite], func(t *testing.T) {
				base, outside := t.TempDir(), t.TempDir()
				original, moved := filepath.Join(base, "parent"), filepath.Join(base, "moved")
				require.NoError(t, os.Mkdir(original, 0755))
				external := filepath.Join(outside, "cover.jpg")
				require.NoError(t, os.WriteFile(external, []byte("outside"), 0600))
				parent, err := OpenDirectory(original, false)
				require.NoError(t, err)
				defer parent.Close()
				ready, resume := make(chan struct{}), make(chan struct{})
				result := make(chan error, 1)
				go func() {
					result <- AtomicFileAt(context.Background(), parent, "cover.jpg", overwrite, func(w io.Writer) error {
						close(ready)
						<-resume
						_, err := io.WriteString(w, "new")
						return err
					})
				}()
				<-ready
				require.NoError(t, os.Rename(original, moved))
				require.NoError(t, os.Symlink(outside, original))
				target := filepath.Join(moved, "cover.jpg")
				switch kind {
				case "regular":
					require.NoError(t, os.WriteFile(target, []byte("winner"), 0600))
				case "symlink":
					require.NoError(t, os.Symlink(external, target))
				case "fifo":
					require.NoError(t, unix.Mkfifo(target, 0600))
				case "directory":
					require.NoError(t, os.Mkdir(target, 0755))
				}
				close(resume)
				err = <-result
				if kind == "absent" || kind == "regular" && overwrite {
					require.NoError(t, err)
					data, err := os.ReadFile(target)
					require.NoError(t, err)
					require.Equal(t, "new", string(data))
					info, err := os.Stat(target)
					require.NoError(t, err)
					require.Equal(t, os.FileMode(0644), info.Mode().Perm())
				} else {
					require.Error(t, err)
					if !overwrite {
						require.ErrorIs(t, err, os.ErrExist)
					}
					if kind == "regular" {
						data, err := os.ReadFile(target)
						require.NoError(t, err)
						require.Equal(t, "winner", string(data))
					}
					if kind == "symlink" {
						link, err := os.Readlink(target)
						require.NoError(t, err)
						require.Equal(t, external, link)
					}
				}
				data, err := os.ReadFile(external)
				require.NoError(t, err)
				require.Equal(t, "outside", string(data))
				entries, err := os.ReadDir(moved)
				require.NoError(t, err)
				require.Len(t, entries, 1, "staging or capture directory leaked")
			})
		}
	}
}

func TestAtomicFileAtConcurrentNoReplaceAndCleanup(t *testing.T) {
	root := t.TempDir()
	parent, err := OpenDirectory(root, false)
	require.NoError(t, err)
	defer parent.Close()
	start := make(chan struct{})
	results := make(chan error, 16)
	var workers sync.WaitGroup
	for i := 0; i < 16; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- AtomicFileAt(context.Background(), parent, "winner", false, func(w io.Writer) error {
				<-start
				_, err := io.WriteString(w, "complete")
				return err
			})
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else {
			require.ErrorIs(t, err, os.ErrExist)
		}
	}
	require.Equal(t, 1, success)
	ctx, cancel := context.WithCancel(context.Background())
	err = AtomicFileAt(ctx, parent, "canceled", false, func(w io.Writer) error { cancel(); _, err := io.WriteString(w, "partial"); return err })
	require.ErrorIs(t, err, context.Canceled)
	want := errors.New("failed write")
	require.ErrorIs(t, AtomicFileAt(context.Background(), parent, "failed", false, func(io.Writer) error { return want }), want)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestOpenDirectoryAtConcurrentIntermediateSwap(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	root := filepath.Join(base, "root")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "child", "deep"), 0755))
	require.NoError(t, os.Mkdir(filepath.Join(outside, "deep"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "child", "deep", "entry"), []byte("inside"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "deep", "entry"), []byte("outside"), 0600))
	parent, err := OpenDirectory(root, false)
	require.NoError(t, err)
	defer parent.Close()
	for _, relative := range []string{"..", "child/../child", "child/../../outside", outside} {
		_, err := OpenDirectoryAt(parent, relative)
		require.Error(t, err)
	}
	alternate := filepath.Join(base, "alternate")
	require.NoError(t, os.Symlink(outside, alternate))
	stop, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				finished <- nil
				return
			default:
				if err := unix.Renameat2(unix.AT_FDCWD, filepath.Join(root, "child"), unix.AT_FDCWD, alternate, unix.RENAME_EXCHANGE); err != nil {
					finished <- err
					return
				}
			}
		}
	}()
	// Baseline and deterministic link rejection complement the stress loop:
	// successes must always read inside, while a link must always fail closed.
	var readErr error
	for i := 0; i < 500; i++ {
		dir, err := OpenDirectoryAt(parent, "child/deep")
		if err != nil {
			continue
		}
		data, err := ReadFileAt(dir, "entry", 64)
		dir.Close()
		if err != nil || string(data) != "inside" {
			readErr = errors.New("subpath read escaped pinned directory")
			break
		}
	}
	close(stop)
	require.NoError(t, <-finished)
	require.NoError(t, readErr)
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
	_, err = OpenDirectoryAt(parent, "link/deep")
	require.Error(t, err)
}
