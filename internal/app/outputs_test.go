package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/history"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/manifest"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/task"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoteEmptyListingCapAPIHistoryAndRestart(t *testing.T) {
	var empty atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/fs/list", r.URL.Path)
		content := []map[string]any{}
		if !empty.Load() {
			for _, name := range []string{"one.mkv", "two.mkv", "three.mkv"} {
				content = append(content, map[string]any{"name": name, "size": 5, "is_dir": false})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"content": content, "total": len(content)}})
	}))
	defer remote.Close()
	dst, dataDir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	cfg := config.Config{
		PublicURL: "http://example.test", WebhookToken: "secret", Admin: config.AdminConfig{Username: "admin", Password: "password"},
		Storages: []config.StorageConfig{{ID: "cloud", Type: "openlist", Endpoint: remote.URL, Root: "/"}},
		Tasks:    []config.TaskConfig{{ID: "films", StorageID: "cloud", Source: "/", Destination: dst, Incremental: true, SyncDelete: true, SyncDeleteMaxCount: 2}},
	}
	require.NoError(t, config.Save(configPath, cfg))
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	a, err := New(cfg)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, a.Start(ctx))
	call := func(method, target string, body any, authenticated bool) *httptest.ResponseRecorder {
		var data []byte
		if body != nil {
			data, err = json.Marshal(body)
			require.NoError(t, err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(data))
		if authenticated {
			request.SetBasicAuth("admin", "password")
		}
		response := httptest.NewRecorder()
		a.Handler().ServeHTTP(response, request)
		return response
	}
	assert.Equal(t, http.StatusUnauthorized, call("GET", "/api/tasks/films/manifest", nil, false).Code)
	managedResponse := call("GET", "/api/config/managed", nil, true)
	require.Equal(t, http.StatusOK, managedResponse.Code)
	var envelope struct {
		Managed config.ManagedConfig `json:"managed"`
	}
	require.NoError(t, json.Unmarshal(managedResponse.Body.Bytes(), &envelope))
	managed := envelope.Managed
	require.Len(t, managed.Tasks, 1)
	assert.Equal(t, 2, managed.Tasks[0].SyncDeleteMaxCount)
	managed.Tasks[0].SyncDeleteMaxCount = -1
	response := call("PUT", "/api/config/managed", managed, true)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "sync_delete_max_count")
	managed.Tasks[0].SyncDeleteMaxCount = 3
	response = call("PUT", "/api/config/managed", managed, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	disk, err := config.LoadDisk(configPath)
	require.NoError(t, err)
	assert.Equal(t, 3, disk.Tasks[0].SyncDeleteMaxCount)
	managed.Tasks[0].SyncDeleteMaxCount = 2
	response = call("PUT", "/api/config/managed", managed, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	run := func() task.Status {
		previous := a.manager.Statuses()[0].EndedAt
		response := call("POST", "/api/tasks/films/run", map[string]any{}, true)
		require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
		require.Eventually(t, func() bool {
			status := a.manager.Statuses()[0]
			return !status.Running && status.EndedAt.After(previous)
		}, 3*time.Second, time.Millisecond)
		return a.manager.Statuses()[0]
	}
	first := run()
	assert.Empty(t, first.Error)
	assert.Equal(t, 3, first.Result.Created)
	originals := make(map[string][]byte)
	for _, name := range []string{"one.strm", "two.strm", "three.strm"} {
		originals[name], err = os.ReadFile(filepath.Join(dst, name))
		require.NoError(t, err)
	}
	response = call("GET", "/api/tasks/films/manifest", nil, true)
	require.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	var doc manifest.Document
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &doc))
	require.Len(t, doc.Entries, 3)
	assert.Equal(t, "cloud", doc.Entries["one.strm"].StorageID)
	assert.Equal(t, "/one.mkv", doc.Entries["one.strm"].SourcePath)
	files, err := os.ReadDir(filepath.Join(dataDir, "manifests"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	info, err := files[0].Info()
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	// A provider returns HTTP success with an empty list: no scan error can
	// protect us here, so the full deletion plan must trip the cap.
	empty.Store(true)
	blocked := run()
	assert.True(t, blocked.Result.DeleteBlocked)
	assert.Equal(t, 3, blocked.Result.DeletePlanned)
	assert.Equal(t, 2, blocked.Result.DeleteLimit)
	assert.Zero(t, blocked.Result.Removed)
	assert.Contains(t, blocked.Error, "计划删除 3")
	for name, original := range originals {
		data, err := os.ReadFile(filepath.Join(dst, name))
		require.NoError(t, err)
		assert.Equal(t, original, data)
	}
	require.Eventually(t, func() bool {
		for _, e := range a.history.Snapshot("films", 20) {
			if e.Type == "sync_delete_blocked" {
				return e.DeletePlanned == 3 && e.DeleteLimit == 2 && e.Removed == 0 && e.DeleteBlocked
			}
		}
		return false
	}, time.Second, time.Millisecond)
	response = call("GET", "/api/history?task_id=films", nil, true)
	var events []history.Event
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &events))
	assert.True(t, events[0].DeleteBlocked)
	// Reload both the manifest and structured warning from durable state.
	cancel()
	a.manager.Wait()
	disk, err = config.Load(configPath)
	require.NoError(t, err)
	a, err = New(disk)
	require.NoError(t, err)
	response = call("GET", "/api/tasks/films/manifest", nil, true)
	require.Equal(t, http.StatusOK, response.Code)
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &doc))
	assert.Len(t, doc.Entries, 3)
	reloadedEvents := a.history.Snapshot("films", 20)
	require.NotEmpty(t, reloadedEvents)
	assert.True(t, reloadedEvents[0].DeleteBlocked)
	response = call("GET", "/api/tasks/films/generated", nil, true)
	require.Equal(t, http.StatusOK, response.Code)
	var preview task.ClearResult
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &preview))
	assert.Equal(t, 3, preview.ManagedSTRM)
	assert.Equal(t, 3, preview.Planned, "manual toolbox clear is independently confirmed and is not limited by automatic cap")
}
