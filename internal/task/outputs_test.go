package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/manifest"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSyncDeleteCapPreflightBoundaries(t *testing.T) {
	for _, cap := range []int{0, 2, 1} {
		t.Run(fmt.Sprintf("cap_%d", cap), func(t *testing.T) {
			src, dst, state := t.TempDir(), t.TempDir(), t.TempDir()
			reviewWrite(t, filepath.Join(src, "one.mkv"), "video")
			reviewWrite(t, filepath.Join(src, "two.mkv"), "video")
			cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, SyncDelete: true, SyncDeleteMaxCount: cap}
			g := NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
			source := reviewLocal(t, src)
			first, err := g.Run(context.Background(), cfg, source, "")
			require.NoError(t, err)
			assert.Equal(t, 2, first.Created)
			require.NoError(t, os.Remove(filepath.Join(src, "one.mkv")))
			require.NoError(t, os.Remove(filepath.Join(src, "two.mkv")))
			// Simulate process restart as well as a completely empty source.
			g = NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
			result, err := g.Run(context.Background(), cfg, source, "")
			assert.Equal(t, 2, result.DeletePlanned)
			if cap == 1 {
				var capErr *DeletionCapError
				require.ErrorAs(t, err, &capErr)
				assert.Equal(t, 2, capErr.Planned)
				assert.Equal(t, 1, capErr.Limit)
				assert.True(t, result.DeleteBlocked)
				assert.Zero(t, result.Removed)
				assert.FileExists(t, filepath.Join(dst, "one.strm"))
				assert.FileExists(t, filepath.Join(dst, "two.strm"))
				files, err := os.ReadDir(dst)
				require.NoError(t, err)
				assert.Len(t, files, 2, "preflight must not even create capture directories")
			} else {
				require.NoError(t, err)
				assert.Equal(t, 2, result.Removed)
				assert.NoFileExists(t, filepath.Join(dst, "one.strm"))
				assert.NoFileExists(t, filepath.Join(dst, "two.strm"))
			}
			doc, err := manifest.New(state).Load(cfg.ID, dst)
			require.NoError(t, err)
			if cap == 1 {
				assert.Len(t, doc.Entries, 2)
			} else {
				assert.Empty(t, doc.Entries)
			}
		})
	}
}

func TestManifestIncrementalLegacyAndUserFiles(t *testing.T) {
	src, dst, state, outside := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	source := reviewLocal(t, src)
	cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/films", Destination: dst, Incremental: true, CopyExt: []string{".nfo"}}
	g := NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
	reviewWrite(t, filepath.Join(src, "films", "old.mkv"), "video")
	reviewWrite(t, filepath.Join(src, "films", "new.mkv"), "video")
	reviewWrite(t, filepath.Join(src, "films", "new.nfo"), "metadata")
	legacy := g.streamURL("local", "/films/old.mkv") + "\n"
	reviewWrite(t, filepath.Join(dst, "old.strm"), legacy)
	reviewWrite(t, filepath.Join(dst, "foreign.strm"), g.streamURL("local", "/other/keep.mkv"))
	reviewWrite(t, filepath.Join(dst, "user.strm"), "https://user.test/keep")
	reviewWrite(t, filepath.Join(dst, "poster.nfo"), "user metadata")
	reviewWrite(t, filepath.Join(outside, "keep.strm"), "outside")
	require.NoError(t, os.Symlink(outside, filepath.Join(dst, "linked")))
	result, err := g.Run(context.Background(), cfg, source, "")
	require.NoError(t, err)
	assert.Equal(t, 1, result.Created)
	assert.Equal(t, 1, result.Copied)
	assert.Equal(t, 1, result.Skipped)
	doc, err := manifest.New(state).Load(cfg.ID, dst)
	require.NoError(t, err)
	require.Len(t, doc.Entries, 3)
	assert.Equal(t, "/films/old.mkv", doc.Entries["old.strm"].SourcePath)
	assert.Equal(t, "asset", doc.Entries["new.mkv.nfo"].Kind)
	assert.Equal(t, "/films/new.nfo", doc.Entries["new.mkv.nfo"].SourcePath)
	// A partial run must merge into the ledger rather than dropping siblings.
	require.NoError(t, os.Mkdir(filepath.Join(src, "films", "extra"), 0755))
	reviewWrite(t, filepath.Join(src, "films", "extra", "third.mkv"), "video")
	g = NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
	_, err = g.Run(context.Background(), cfg, source, "/films/extra")
	require.NoError(t, err)
	doc, err = manifest.New(state).Load(cfg.ID, dst)
	require.NoError(t, err)
	require.Len(t, doc.Entries, 4)
	// Replacing an owned output invalidates its proof; user files survive clear.
	reviewWrite(t, filepath.Join(dst, "old.strm"), "manual replacement")
	m := NewManager([]config.TaskConfig{cfg}, map[string]storage.Storage{"local": source}, g)
	preview, err := m.Clear("task", true)
	require.NoError(t, err)
	assert.Equal(t, 2, preview.ManagedSTRM)
	assert.Equal(t, 1, preview.ManagedAssets)
	assert.Equal(t, 3, preview.Planned)
	assert.Equal(t, 3, preview.Kept)
	resultClear, err := m.Clear("task", false)
	require.NoError(t, err)
	assert.Equal(t, 3, resultClear.Removed)
	for name, want := range map[string]string{"old.strm": "manual replacement", "user.strm": "https://user.test/keep", "poster.nfo": "user metadata"} {
		got, err := os.ReadFile(filepath.Join(dst, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
	assert.FileExists(t, filepath.Join(dst, "foreign.strm"))
	got, err := os.ReadFile(filepath.Join(outside, "keep.strm"))
	require.NoError(t, err)
	assert.Equal(t, "outside", string(got))
}

func TestSyncDeleteCountsAssetsAndPreservesUnmanagedFiles(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	reviewWrite(t, filepath.Join(src, "film.mkv"), "video")
	reviewWrite(t, filepath.Join(src, "film.nfo"), "metadata")
	cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, SyncDelete: true, SyncDeleteMaxCount: 1, CopyExt: []string{".nfo"}}
	g := NewGenerator("http://example.test", "secret")
	_, err := g.Run(context.Background(), cfg, reviewLocal(t, src), "")
	require.NoError(t, err)
	reviewWrite(t, filepath.Join(dst, "user.strm"), "unsigned")
	reviewWrite(t, filepath.Join(dst, "user.nfo"), "keep")
	require.NoError(t, os.Remove(filepath.Join(src, "film.mkv")))
	require.NoError(t, os.Remove(filepath.Join(src, "film.nfo")))
	result, err := g.Run(context.Background(), cfg, reviewLocal(t, src), "")
	require.Error(t, err)
	assert.Equal(t, 2, result.DeletePlanned)
	assert.Zero(t, result.Removed)
	assert.FileExists(t, filepath.Join(dst, "film.mkv.nfo"))
	cfg.SyncDeleteMaxCount = 2
	result, err = g.Run(context.Background(), cfg, reviewLocal(t, src), "")
	require.NoError(t, err)
	assert.Equal(t, 2, result.Removed)
	assert.FileExists(t, filepath.Join(dst, "user.strm"))
	assert.FileExists(t, filepath.Join(dst, "user.nfo"))
}

func TestManifestRetainsProvenBytesAfterKeyAndPluginChanges(t *testing.T) {
	src, dst, state := t.TempDir(), t.TempDir(), t.TempDir()
	reviewWrite(t, filepath.Join(src, "film.mkv"), "video")
	cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, Plugins: []config.PluginConfig{{Type: "strm_replace", Pattern: "example.test", Replacement: "cdn.test"}}}
	g := NewGenerator("http://example.test", "old-key").WithManifestStore(manifest.New(state))
	_, err := g.Run(context.Background(), cfg, reviewLocal(t, src), "")
	require.NoError(t, err)
	// Intentional toolbox replacement keeps the ledger aligned with its writes.
	m := NewManager([]config.TaskConfig{cfg}, map[string]storage.Storage{"local": reviewLocal(t, src)}, g)
	_, err = m.ReplaceContent("task", "cdn.test", "new-cdn.test", false)
	require.NoError(t, err)
	g = NewGenerator("http://new-origin.test", "new-key").WithManifestStore(manifest.New(state))
	m = NewManager([]config.TaskConfig{cfg}, map[string]storage.Storage{"local": reviewLocal(t, src)}, g)
	result, err := m.Clear("task", false)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Removed)
}

func TestOutputPlanRevalidatesReplacementAndParentSymlink(t *testing.T) {
	for _, mode := range []string{"file replacement", "parent symlink"} {
		t.Run(mode, func(t *testing.T) {
			src, dst, outside := t.TempDir(), t.TempDir(), t.TempDir()
			reviewWrite(t, filepath.Join(src, "sub", "film.mkv"), "video")
			cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst}
			g := NewGenerator("http://example.test", "secret")
			source := reviewLocal(t, src)
			_, err := g.Run(context.Background(), cfg, source, "")
			require.NoError(t, err)
			doc, err := g.manifests.Load(cfg.ID, dst)
			require.NoError(t, err)
			_, plan, err := g.planOutputs(context.Background(), cfg, source, doc, nil, false)
			require.NoError(t, err)
			require.Len(t, plan, 1)
			if mode == "file replacement" {
				reviewWrite(t, filepath.Join(dst, "sub", "film.strm"), "user replacement")
			} else {
				reviewWrite(t, filepath.Join(outside, "film.strm"), "outside")
				require.NoError(t, os.Rename(filepath.Join(dst, "sub"), filepath.Join(dst, "pinned")))
				require.NoError(t, os.Symlink(outside, filepath.Join(dst, "sub")))
			}
			removed, err := g.executeOutputPlan(context.Background(), cfg, plan)
			assert.Zero(t, removed)
			if mode == "file replacement" {
				require.NoError(t, err)
				assert.FileExists(t, filepath.Join(dst, "sub", "film.strm"))
			} else {
				require.Error(t, err)
				data, err := os.ReadFile(filepath.Join(outside, "film.strm"))
				require.NoError(t, err)
				assert.Equal(t, "outside", string(data))
			}
		})
	}
}

func TestLegacyManifestImportAppliesCapBeforeAnyDelete(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, SyncDelete: true, SyncDeleteMaxCount: 1}
	g := NewGenerator("http://example.test", "secret")
	for _, name := range []string{"one", "two"} {
		reviewWrite(t, filepath.Join(dst, name+".strm"), g.streamURL("local", "/"+name+".mkv"))
	}
	result, err := g.Run(context.Background(), cfg, reviewLocal(t, src), "")
	var capErr *DeletionCapError
	require.True(t, errors.As(err, &capErr))
	assert.Zero(t, result.Removed)
	assert.Equal(t, 2, capErr.Planned)
	assert.FileExists(t, filepath.Join(dst, "one.strm"))
	assert.FileExists(t, filepath.Join(dst, "two.strm"))
}

type failingOutputListStorage struct{ storage.Storage }

func (s failingOutputListStorage) List(ctx context.Context, remote string) ([]storage.Entry, error) {
	if remote == "/broken" {
		return nil, errors.New("incomplete remote scan")
	}
	return s.Storage.List(ctx, remote)
}

func TestPartialFailuresKeepPreviouslyRecordedOutputs(t *testing.T) {
	for _, failure := range []string{"generation", "scan"} {
		t.Run(failure, func(t *testing.T) {
			src, dst, state := t.TempDir(), t.TempDir(), t.TempDir()
			reviewWrite(t, filepath.Join(src, "stale.mp4"), "video")
			cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, SyncDelete: true, FileIDMode: true}
			g := NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
			local := reviewLocal(t, src)
			_, err := g.Run(context.Background(), cfg, selectiveFileIDTestStorage{Storage: local}, "")
			require.NoError(t, err)
			require.NoError(t, os.Remove(filepath.Join(src, "stale.mp4")))
			reviewWrite(t, filepath.Join(src, "good.mp4"), "video")
			var source storage.Storage
			if failure == "generation" {
				reviewWrite(t, filepath.Join(src, "bad.mp4"), "video")
				source = selectiveFileIDTestStorage{Storage: local, failures: map[string]error{"/bad.mp4": errors.New("ID lookup failed")}}
			} else {
				require.NoError(t, os.Mkdir(filepath.Join(src, "broken"), 0755))
				source = selectiveFileIDTestStorage{Storage: failingOutputListStorage{local}}
			}
			result, err := g.Run(context.Background(), cfg, source, "")
			require.Error(t, err)
			assert.Equal(t, 1, result.Failed)
			assert.Equal(t, 1, result.Created)
			assert.Zero(t, result.Removed)
			assert.Zero(t, result.DeletePlanned, "partial failure must skip even deletion planning")
			assert.FileExists(t, filepath.Join(dst, "stale.strm"))
			doc, err := manifest.New(state).Load(cfg.ID, dst)
			require.NoError(t, err)
			assert.Len(t, doc.Entries, 2, "successful siblings must be durable despite the partial failure")
		})
	}
}

func TestManifestIdentityAndChangedAssetStayProtected(t *testing.T) {
	src, dst, state := t.TempDir(), t.TempDir(), t.TempDir()
	reviewWrite(t, filepath.Join(src, "film.nfo"), "metadata")
	cfg := config.TaskConfig{ID: "task", StorageID: "local", Source: "/", Destination: dst, CopyExt: []string{".nfo"}}
	g := NewGenerator("http://example.test", "secret").WithManifestStore(manifest.New(state))
	source := reviewLocal(t, src)
	_, err := g.Run(context.Background(), cfg, source, "")
	require.NoError(t, err)
	reviewWrite(t, filepath.Join(dst, "film.nfo"), "user metadata")
	result, err := g.clearOutputs(context.Background(), cfg, source, false)
	require.NoError(t, err)
	assert.Zero(t, result.Removed)
	assert.Equal(t, 1, result.Kept)
	// Historical records from a different task or output root confer no rights.
	other := cfg
	other.ID = "other"
	doc, err := g.manifests.Load(other.ID, dst)
	require.NoError(t, err)
	assert.False(t, doc.Exists)
	doc, err = g.manifests.Load(cfg.ID, t.TempDir())
	require.NoError(t, err)
	assert.False(t, doc.Exists)
	data, err := os.ReadFile(filepath.Join(dst, "film.nfo"))
	require.NoError(t, err)
	assert.Equal(t, "user metadata", string(data))
}
