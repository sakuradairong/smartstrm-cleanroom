package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// Pause at the walk's cancellation checkpoint, after enumeration and before
// stat/read. A real goroutine replaces the directory while this operation waits.
// No production test hook or scheduler luck is needed to hit this window.
type coverWalkBarrier struct {
	context.Context
	once          sync.Once
	ready, resume chan struct{}
}

func (c *coverWalkBarrier) Err() error {
	c.once.Do(func() { close(c.ready); <-c.resume })
	return c.Context.Err()
}

func waitCoverSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cover race barrier")
	}
}

// Observe actual access as well as final bytes: a read-only escape would not
// be caught by checking that external content remained unchanged.
func watchOutside(t *testing.T, directories ...string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, directory := range directories {
		_, err := unix.InotifyAddWatch(fd, directory, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO)
		require.NoError(t, err)
	}
	return func() {
		t.Helper()
		buf := make([]byte, 64<<10)
		n, err := unix.Read(fd, buf)
		require.Equal(t, -1, n, "outside directory accessed: inotify bytes %x", buf[:max(n, 0)])
		require.ErrorIs(t, err, unix.EAGAIN)
	}
}

func gatedFFmpeg(t *testing.T) (binary, args, ready, release string) {
	t.Helper()
	dir := t.TempDir()
	binary, args, ready, release = filepath.Join(dir, "ffmpeg"), filepath.Join(dir, "args"), filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	t.Setenv("COVER_ARGS", args)
	t.Setenv("COVER_READY", ready)
	t.Setenv("COVER_RELEASE", release)
	script := `#!/bin/sh
printf '%s\n' "$@" >> "$COVER_ARGS"
for last; do :; done
: > "$COVER_READY"
while [ ! -e "$COVER_RELEASE" ]; do sleep 0.005; done
sleep 0.01
printf jpeg > "$last"
`
	require.NoError(t, os.WriteFile(binary, []byte(script), 0755))
	return
}

func waitCoverFile(t *testing.T, name string) {
	t.Helper()
	require.Eventually(t, func() bool { _, err := os.Stat(name); return err == nil }, 5*time.Second, time.Millisecond)
}

func TestExtractVideoCoversDirectorySwap(t *testing.T) {
	for _, scope := range []string{"root", "subpath"} {
		for _, phase := range []string{"before-read", "ffmpeg"} {
			t.Run(scope+"/"+phase, func(t *testing.T) {
				base, outside := t.TempDir(), t.TempDir()
				root := filepath.Join(base, "task")
				current := root
				options := CoverOptions{PublicURL: "http://media.example", Timeout: 5 * time.Second, Overwrite: true}
				if scope == "subpath" {
					current = filepath.Join(root, "child")
					options.Subpath = "/child"
				}
				require.NoError(t, os.MkdirAll(filepath.Join(current, "nested"), 0755))
				require.NoError(t, os.Mkdir(filepath.Join(outside, "nested"), 0755))
				for _, rel := range []string{"movie.strm", "nested/episode.strm"} {
					require.NoError(t, os.WriteFile(filepath.Join(current, rel), []byte("http://media.example/stream/local?path=inside&sig=x"), 0644))
					require.NoError(t, os.WriteFile(filepath.Join(outside, rel), []byte("http://media.example/stream/local?path=OUTSIDE&sig=x"), 0600))
				}
				require.NoError(t, os.WriteFile(filepath.Join(outside, "movie.jpg"), []byte("external cover"), 0600))
				untouched := watchOutside(t, outside, filepath.Join(outside, "nested"))
				binary, args, ready, release := gatedFFmpeg(t)
				options.Binary = binary
				barrier := &coverWalkBarrier{Context: context.Background(), ready: make(chan struct{}), resume: make(chan struct{})}
				var ctx context.Context = context.Background()
				if phase == "before-read" {
					ctx = barrier
				}
				type outcome struct {
					result CoverResult
					err    error
				}
				done := make(chan outcome, 1)
				go func() { result, err := ExtractVideoCovers(ctx, root, options); done <- outcome{result, err} }()
				if phase == "before-read" {
					waitCoverSignal(t, barrier.ready)
				} else {
					waitCoverFile(t, ready)
				}
				moved := filepath.Join(base, "pinned")
				require.NoError(t, os.Rename(current, moved))
				require.NoError(t, os.Symlink(outside, current))
				if phase == "before-read" {
					close(barrier.resume)
				}
				waitCoverFile(t, ready)
				arguments, err := os.ReadFile(args)
				require.NoError(t, err)
				lines := strings.Split(strings.TrimSpace(string(arguments)), "\n")
				temporary := lines[len(lines)-1]
				require.False(t, strings.HasPrefix(temporary, root+string(filepath.Separator)))
				info, err := os.Stat(filepath.Dir(temporary))
				require.NoError(t, err)
				require.Equal(t, os.FileMode(0700), info.Mode().Perm())
				require.NoError(t, os.WriteFile(release, nil, 0600))
				select {
				case result := <-done:
					require.NoError(t, result.err)
					require.Equal(t, 2, result.result.Created, "must finish through the pinned directory")
				case <-time.After(6 * time.Second):
					t.Fatal("cover extraction did not finish")
				}
				untouched()
				for _, rel := range []string{"movie.jpg", "nested/episode.jpg"} {
					data, err := os.ReadFile(filepath.Join(moved, rel))
					require.NoError(t, err)
					require.Equal(t, "jpeg", string(data))
				}
				arguments, err = os.ReadFile(args)
				require.NoError(t, err)
				require.NotContains(t, string(arguments), "OUTSIDE")
				_, err = os.Stat(filepath.Dir(temporary))
				require.ErrorIs(t, err, os.ErrNotExist)
				data, err := os.ReadFile(filepath.Join(outside, "movie.jpg"))
				require.NoError(t, err)
				require.Equal(t, "external cover", string(data))
			})
		}
	}
}

func TestExtractVideoCoversRejectsConcurrentTarget(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "fifo", "directory"} {
		for _, overwrite := range []bool{false, true} {
			if kind == "regular" && overwrite {
				continue
			}
			t.Run(fmt.Sprintf("%s/overwrite=%v", kind, overwrite), func(t *testing.T) {
				root, outside := t.TempDir(), t.TempDir()
				external := filepath.Join(outside, "cover")
				require.NoError(t, os.WriteFile(external, []byte("outside"), 0600))
				untouched := watchOutside(t, outside)
				require.NoError(t, os.WriteFile(filepath.Join(root, "movie.strm"), []byte("http://media.example/stream/local?sig=x"), 0644))
				binary, _, ready, release := gatedFFmpeg(t)
				done := make(chan error, 1)
				go func() {
					_, err := ExtractVideoCovers(context.Background(), root, CoverOptions{Binary: binary, PublicURL: "http://media.example", Timeout: 5 * time.Second, Overwrite: overwrite})
					done <- err
				}()
				waitCoverFile(t, ready)
				target := filepath.Join(root, "movie.jpg")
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
				before, err := os.Lstat(target)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(release, nil, 0600))
				err = <-done
				require.Error(t, err)
				if !overwrite {
					require.ErrorIs(t, err, os.ErrExist)
				}
				untouched()
				after, err := os.Lstat(target)
				require.NoError(t, err)
				require.True(t, os.SameFile(before, after), "concurrent target was replaced")
				if kind == "regular" {
					data, err := os.ReadFile(target)
					require.NoError(t, err)
					require.Equal(t, "winner", string(data))
				}
				entries, err := os.ReadDir(root)
				require.NoError(t, err)
				require.Len(t, entries, 2, "temporary files leaked")
			})
		}
	}
}

func TestReplaceSTRMContentDirectorySwap(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	root, moved := filepath.Join(base, "task"), filepath.Join(base, "pinned")
	require.NoError(t, os.Mkdir(root, 0755))
	for i := 0; i < 32; i++ {
		name := fmt.Sprintf("%02d.strm", i)
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("old inside"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(outside, name), []byte("old OUTSIDE"), 0600))
	}
	untouched := watchOutside(t, outside)
	ready, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		var once sync.Once
		result, err := replaceSTRMContent(root, "old", "new", false, func(_ string, _, _ []byte) error {
			once.Do(func() { close(ready); <-resume })
			return nil
		})
		if err == nil && result.Changed != 32 {
			err = fmt.Errorf("only replaced %d files", result.Changed)
		}
		done <- err
	}()
	waitCoverSignal(t, ready)
	require.NoError(t, os.Rename(root, moved))
	require.NoError(t, os.Symlink(outside, root))
	close(resume)
	require.NoError(t, <-done)
	untouched()
	for i := 0; i < 32; i++ {
		name := fmt.Sprintf("%02d.strm", i)
		data, err := os.ReadFile(filepath.Join(moved, name))
		require.NoError(t, err)
		require.Equal(t, "new inside", string(data))
		data, err = os.ReadFile(filepath.Join(outside, name))
		require.NoError(t, err)
		require.Equal(t, "old OUTSIDE", string(data))
	}
}

func TestExtractVideoCoversRejectsInvalidArtifacts(t *testing.T) {
	for _, kind := range []string{"empty", "garbage", "oversize", "symlink", "fifo", "directory", "missing", "jpeg"} {
		t.Run(kind, func(t *testing.T) {
			root, outside, tmp := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("TMPDIR", tmp)
			external := filepath.Join(outside, "external")
			require.NoError(t, os.WriteFile(external, []byte("jpeg"), 0600))
			t.Setenv("COVER_EXTERNAL", external)
			untouched := watchOutside(t, outside)
			script := "#!/bin/sh\nfor last; do :; done\n"
			switch kind {
			case "empty":
				script += ": > \"$last\"\n"
			case "garbage":
				script += "printf not-jpeg > \"$last\"\n"
			case "oversize":
				script += fmt.Sprintf("truncate -s %d \"$last\"\n", maximumCoverBytes+1)
			case "symlink":
				script += "ln -s \"$COVER_EXTERNAL\" \"$last\"\n"
			case "fifo":
				script += "mkfifo \"$last\"\n"
			case "directory":
				script += "mkdir \"$last\"\n"
			case "jpeg":
				script += "printf '\\377\\330\\377\\340test\\377\\331' > \"$last\"\n"
			}
			binary := filepath.Join(t.TempDir(), "ffmpeg")
			require.NoError(t, os.WriteFile(binary, []byte(script), 0755))
			require.NoError(t, os.WriteFile(filepath.Join(root, "movie.strm"), []byte("http://media.example/stream/local?sig=x"), 0644))
			result, err := ExtractVideoCovers(context.Background(), root, CoverOptions{Binary: binary, PublicURL: "http://media.example", Timeout: time.Second})
			if kind == "jpeg" {
				require.NoError(t, err)
				require.Equal(t, 1, result.Created)
			} else {
				require.Error(t, err)
				require.Zero(t, result.Created)
				_, err = os.Lstat(filepath.Join(root, "movie.jpg"))
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			untouched()
			entries, err := os.ReadDir(tmp)
			require.NoError(t, err)
			// The executable is created in a t.TempDir below TMPDIR too.
			for _, entry := range entries {
				require.False(t, strings.HasPrefix(entry.Name(), "smartstrm-cover-"))
			}
		})
	}
}

func TestExtractVideoCoversConcurrentSubpathSwap(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	root := filepath.Join(base, "task")
	child := filepath.Join(root, "child")
	require.NoError(t, os.MkdirAll(filepath.Join(child, "deep"), 0755))
	require.NoError(t, os.Mkdir(filepath.Join(outside, "deep"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(child, "deep", "movie.strm"), []byte("http://media.example/stream/local?path=inside"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "deep", "movie.strm"), []byte("http://media.example/stream/local?path=OUTSIDE"), 0600))
	untouched := watchOutside(t, outside, filepath.Join(outside, "deep"))
	binary := filepath.Join(base, "ffmpeg")
	require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\nfor last; do :; done\nsleep 0.002\nprintf jpeg > \"$last\"\n"), 0755))
	options := CoverOptions{Binary: binary, PublicURL: "http://media.example", Subpath: "child/deep", Timeout: time.Second, Overwrite: true}
	baseline, err := ExtractVideoCovers(context.Background(), root, options)
	require.NoError(t, err)
	require.Equal(t, 1, baseline.Created)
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
				if err := unix.Renameat2(unix.AT_FDCWD, child, unix.AT_FDCWD, alternate, unix.RENAME_EXCHANGE); err != nil {
					finished <- err
					return
				}
				time.Sleep(20 * time.Microsecond)
			}
		}
	}()
	success := 0
	for i := 0; i < 80; i++ {
		result, err := ExtractVideoCovers(context.Background(), root, options)
		if err == nil {
			success += result.Created
		}
	}
	close(stop)
	require.NoError(t, <-finished)
	require.Positive(t, success, "race must exercise successful publication too")
	untouched()
	for _, subpath := range []string{"../outside", "child/../child", "child/../../outside", "//absolute"} {
		options.Subpath = subpath
		_, err := ExtractVideoCovers(context.Background(), root, options)
		require.Error(t, err)
	}
}
