package task

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/fnos"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/history"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFNOSHookPreservesGenerationAndDeletionGuards(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	var fail atomic.Bool
	var requests atomic.Int32
	var mu sync.Mutex
	var scanned []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, "mock-token mock-password")
			return
		}
		if r.URL.Path == "/v/api/v1/mdb/list" {
			_, _ = io.WriteString(w, `{"code":0,"data":[{"guid":"media","dir_list":["/nas"]}]}`)
			return
		}
		var body struct {
			Dirs []string `json:"dir_list"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		mu.Lock()
		scanned = append(scanned, body.Dirs...)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"code":0,"data":true}`)
	}))
	defer server.Close()
	source, destination := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(source, "movies", "season"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(source, "movies", "season", "episode.mkv"), []byte("media"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(source, "movies", "root.mkv"), []byte("media"), 0600))
	local, err := storage.NewLocal(source)
	require.NoError(t, err)
	cfg := config.TaskConfig{ID: "films", StorageID: "local", Source: "/movies", Destination: destination, SyncDelete: true, Incremental: true}
	client, err := fnos.New(config.FNOSConfig{Enabled: true, Endpoint: server.URL, Token: "mock-token"})
	require.NoError(t, err)
	defer client.Close()
	defaults := config.FNOSRefreshConfig{Enabled: true, PathMappings: []config.FNOSPathMapping{{From: "/movies", To: "/nas"}}}
	manager := NewManager([]config.TaskConfig{cfg}, map[string]storage.Storage{"local": local}, NewGenerator("http://localhost", "mock-sign"))
	store, err := history.New("", 100)
	require.NoError(t, err)
	manager.SetHistory(store)
	manager.SetFNOS(client, defaults)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); manager.Wait() }()
	require.NoError(t, manager.Start(ctx))
	run := func(override *config.TaskConfig, path string) Status {
		previous := manager.Statuses()[0].EndedAt
		require.NoError(t, manager.EnqueueConfig("films", path, override))
		require.Eventually(t, func() bool { status := manager.Statuses()[0]; return !status.Running && status.EndedAt.After(previous) }, 3*time.Second, time.Millisecond)
		return manager.Statuses()[0]
	}
	first := run(nil, "/movies/season")
	require.Empty(t, first.Error)
	require.NotNil(t, first.Result.FNOSRefresh)
	assert.Equal(t, "success", first.Result.FNOSRefresh.Status)
	mu.Lock()
	assert.Equal(t, []string{"/nas", "/nas/season"}, scanned)
	mu.Unlock()
	require.FileExists(t, filepath.Join(destination, "season", "episode.strm"))
	fail.Store(true)
	second := run(nil, "")
	assert.Empty(t, second.Error)
	assert.Zero(t, second.Result.Failed)
	assert.Equal(t, "failed", second.Result.FNOSRefresh.Status)
	assert.Zero(t, second.Result.Removed)
	require.FileExists(t, filepath.Join(destination, "season", "episode.strm"))
	events := store.Snapshot("films", 100)
	require.Eventually(t, func() bool {
		for _, e := range store.Snapshot("films", 100) {
			if e.Type == "fnos_refresh_warning" {
				return true
			}
		}
		return false
	}, time.Second, time.Millisecond)
	encoded, _ := json.Marshal(events)
	assert.NotContains(t, string(encoded), "mock-token")
	assert.NotContains(t, string(encoded), "mock-password")
	// An incomplete source scan never reaches either deletion or the refresh hook.
	before := requests.Load()
	broken := cfg
	broken.Source = "/missing"
	third := run(&broken, "")
	assert.NotEmpty(t, third.Error)
	assert.Nil(t, third.Result.FNOSRefresh)
	assert.Equal(t, before, requests.Load())
	require.FileExists(t, filepath.Join(destination, "season", "episode.strm"))
	// A task can explicitly opt out of global automatic refresh.
	off := cfg
	off.Plugins = []config.PluginConfig{{Type: "fnos_refresh", FNOS: &config.FNOSRefreshConfig{Enabled: false}}}
	fourth := run(&off, "")
	assert.Empty(t, fourth.Error)
	assert.Nil(t, fourth.Result.FNOSRefresh)
	assert.Equal(t, before, requests.Load())
	require.NoError(t, os.Remove(filepath.Join(source, "movies", "root.mkv")))
	require.NoError(t, os.Remove(filepath.Join(source, "movies", "season", "episode.mkv")))
	capped := cfg
	capped.SyncDeleteMaxCount = 1
	blocked := run(&capped, "")
	assert.True(t, blocked.Result.DeleteBlocked)
	assert.Zero(t, blocked.Result.Removed)
	assert.Nil(t, blocked.Result.FNOSRefresh)
	assert.Equal(t, before, requests.Load())
	assert.Contains(t, logs.String(), "fnos refresh failed")
	assert.NotContains(t, logs.String(), "mock-token")
	assert.NotContains(t, logs.String(), "mock-password")
	require.FileExists(t, filepath.Join(destination, "root.strm"))
	require.FileExists(t, filepath.Join(destination, "season", "episode.strm"))
}

func TestFNOSStopDuringHookKeepsCompletedSTRM(t *testing.T) {
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- struct{}{}; <-r.Context().Done() }))
	defer server.Close()
	source, destination := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "movie.mkv"), []byte("media"), 0600))
	local, err := storage.NewLocal(source)
	require.NoError(t, err)
	cfg := config.TaskConfig{ID: "films", StorageID: "local", Source: "/", Destination: destination}
	client, err := fnos.New(config.FNOSConfig{Enabled: true, Endpoint: server.URL, Token: "mock-token"})
	require.NoError(t, err)
	defer client.Close()
	manager := NewManager([]config.TaskConfig{cfg}, map[string]storage.Storage{"local": local}, NewGenerator("http://localhost", "mock-sign"))
	manager.SetFNOS(client, config.FNOSRefreshConfig{Enabled: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); manager.Wait() }()
	require.NoError(t, manager.Start(ctx))
	require.NoError(t, manager.Enqueue("films", ""))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("hook did not run")
	}
	_, err = manager.FreezeIdle()
	require.Error(t, err)
	_, err = manager.RefreshFNOS(context.Background(), "films")
	require.ErrorContains(t, err, "busy")
	require.NoError(t, manager.Stop("films"))
	require.Eventually(t, func() bool { return !manager.Statuses()[0].Running }, time.Second, time.Millisecond)
	status := manager.Statuses()[0]
	assert.Empty(t, status.Error)
	assert.False(t, status.Stopped)
	assert.Equal(t, 1, status.Result.Created)
	assert.Contains(t, status.Result.FNOSRefresh.Error, "canceled")
	require.FileExists(t, filepath.Join(destination, "movie.strm"))
}

func TestFNOSDestinationMappingUsesTaskCoordinates(t *testing.T) {
	var directories []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `{"code":0,"data":[{"guid":"media","dir_list":["/nas"]}]}`)
			return
		}
		var body struct {
			Dirs []string `json:"dir_list"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		directories = body.Dirs
		_, _ = io.WriteString(w, `{"code":0,"data":true}`)
	}))
	defer server.Close()
	destination := t.TempDir()
	cfg := config.TaskConfig{ID: "films", Source: "/movies", Destination: destination}
	c, err := fnos.New(config.FNOSConfig{Enabled: true, Endpoint: server.URL, Token: "mock"})
	require.NoError(t, err)
	defer c.Close()
	m := NewManager(nil, nil, NewGenerator("http://localhost", "mock"))
	options := config.FNOSRefreshConfig{Enabled: true, PathSource: "destination", PathMappings: []config.FNOSPathMapping{{From: destination, To: "/nas"}}, Directories: []string{filepath.Join(destination, "specific")}}
	m.SetFNOS(c, options)
	result := m.refreshFNOS(context.Background(), cfg, options, []string{"/movies/season"})
	assert.Equal(t, "success", result.Status)
	assert.Equal(t, []string{"/nas", "/nas/season", "/nas/specific"}, directories)
}
