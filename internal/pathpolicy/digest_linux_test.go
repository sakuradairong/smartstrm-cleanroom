package pathpolicy

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivateAtomicFilePinsParentAndPreservesCanceledState(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	parent := filepath.Join(root, "manifests")
	require.NoError(t, os.Mkdir(parent, 0700))
	target := filepath.Join(parent, "task.json")
	require.NoError(t, os.WriteFile(target, []byte("previous"), 0600))
	ctx, cancel := context.WithCancel(context.Background())
	err := AtomicPrivateFile(ctx, target, func(w io.Writer) error {
		_, err := io.WriteString(w, "partial")
		cancel()
		return err
	})
	require.ErrorIs(t, err, context.Canceled)
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "previous", string(data))
	pinned := filepath.Join(root, "pinned")
	err = AtomicPrivateFile(context.Background(), target, func(w io.Writer) error {
		require.NoError(t, os.Rename(parent, pinned))
		require.NoError(t, os.Symlink(outside, parent))
		_, err := io.WriteString(w, "complete")
		return err
	})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(outside, "task.json"))
	info, err := os.Stat(filepath.Join(pinned, "task.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	files, err := os.ReadDir(pinned)
	require.NoError(t, err)
	assert.Len(t, files, 1)
}

func TestCapturedDigestPreservesReplacement(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "asset"), []byte("managed"), 0600))
	parent, err := OpenDirectory(root, false)
	require.NoError(t, err)
	defer parent.Close()
	digest, size, err := DigestFileAt(context.Background(), parent, "asset")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "asset"), []byte("user replacement"), 0600))
	capture, err := CaptureFileAt(parent, "asset")
	require.NoError(t, err)
	removed, err := capture.RemoveIfDigest(context.Background(), digest, size)
	require.NoError(t, err)
	assert.False(t, removed)
	require.NoError(t, capture.Close())
	data, err := os.ReadFile(filepath.Join(root, "asset"))
	require.NoError(t, err)
	assert.Equal(t, "user replacement", string(data))
}
