package manifest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testEntry(name string) Entry {
	digest := sha256.Sum256([]byte(name))
	return Entry{RelativePath: name, StorageID: "local", SourcePath: "/films/" + name + ".mkv", Kind: "strm", Size: int64(len(name)), SHA256: hex.EncodeToString(digest[:]), UpdatedAt: time.Now().UTC()}
}

func TestAtomicPersistenceReloadAndFailedUpdate(t *testing.T) {
	directory, destination := t.TempDir(), t.TempDir()
	store := New(directory)
	require.NoError(t, store.Record(context.Background(), "../unsafe/id", destination, testEntry("one.strm")))
	files, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.Len(t, files, 1)
	info, err := files[0].Info()
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	before, err := os.ReadFile(filepath.Join(directory, files[0].Name()))
	require.NoError(t, err)
	wantErr := errors.New("abort update")
	err = store.Update(context.Background(), "../unsafe/id", destination, func(doc *Document) error {
		doc.Entries["two.strm"] = testEntry("two.strm")
		return wantErr
	})
	require.ErrorIs(t, err, wantErr)
	ctx, cancel := context.WithCancel(context.Background())
	err = store.Update(ctx, "../unsafe/id", destination, func(doc *Document) error {
		doc.Entries["two.strm"] = testEntry("two.strm")
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	after, err := os.ReadFile(filepath.Join(directory, files[0].Name()))
	require.NoError(t, err)
	assert.Equal(t, before, after)
	reloaded, err := New(directory).Load("../unsafe/id", destination)
	require.NoError(t, err)
	assert.True(t, reloaded.Exists)
	require.Len(t, reloaded.Entries, 1)
	assert.Equal(t, "/films/one.strm.mkv", reloaded.Entries["one.strm"].SourcePath)
	// Caller edits cannot mutate the store, including its in-memory mode.
	for _, store := range []*Store{store, New("")} {
		require.NoError(t, store.Record(context.Background(), "task", destination, testEntry("one.strm")))
		doc, err := store.Load("task", destination)
		require.NoError(t, err)
		delete(doc.Entries, "one.strm")
		doc, err = store.Load("task", destination)
		require.NoError(t, err)
		require.Len(t, doc.Entries, 1)
	}
}

func TestConcurrentRecordsAndAtomicReaders(t *testing.T) {
	directory, destination := t.TempDir(), t.TempDir()
	store := New(directory)
	require.NoError(t, store.Record(context.Background(), "task", destination, testEntry("initial.strm")))
	var workers sync.WaitGroup
	errors := make(chan error, 20)
	for i := 0; i < 20; i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			if i%2 == 0 {
				errors <- store.Record(context.Background(), "task", destination, testEntry(fmt.Sprintf("%d.strm", i)))
			} else {
				_, err := New(directory).Load("task", destination)
				errors <- err
			}
		}(i)
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	doc, err := New(directory).Load("task", destination)
	require.NoError(t, err)
	assert.Len(t, doc.Entries, 11)
}

func TestManifestRejectsSymlinksCorruptionAndUnsafeEntries(t *testing.T) {
	for _, mode := range []string{"parent link", "file link", "corrupt", "escape"} {
		t.Run(mode, func(t *testing.T) {
			directory, outside, destination := t.TempDir(), t.TempDir(), t.TempDir()
			store := New(directory)
			name := filepath.Join(directory, fileName("task", destination))
			switch mode {
			case "parent link":
				require.NoError(t, os.Symlink(outside, filepath.Join(directory, "linked")))
				store = New(filepath.Join(directory, "linked"))
			case "file link":
				require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("private"), 0600))
				require.NoError(t, os.Symlink(filepath.Join(outside, "keep"), name))
			case "corrupt":
				require.NoError(t, os.WriteFile(name, []byte(`{"version":1`), 0600))
			case "escape":
				entry := testEntry("../escape.strm")
				data, err := json.Marshal(Document{Version: 1, TaskID: "task", Destination: destination, Entries: map[string]Entry{entry.RelativePath: entry}})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(name, data, 0600))
			}
			_, err := store.Load("task", destination)
			require.Error(t, err)
			require.Error(t, store.Record(context.Background(), "task", destination, testEntry("one.strm")))
			if mode == "file link" {
				data, err := os.ReadFile(filepath.Join(outside, "keep"))
				require.NoError(t, err)
				assert.Equal(t, "private", string(data))
			}
		})
	}
}
