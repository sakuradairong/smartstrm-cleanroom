package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFNOSManagedAPIHotReloadAndManualRefresh(t *testing.T) {
	var firstCalls, secondCalls atomic.Int32
	makeUpstream := func(calls *atomic.Int32) *httptest.Server {
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			switch r.URL.Path {
			case "/v/api/v1/login":
				var value map[string]string
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&value))
				assert.Equal(t, "private-user", value["username"])
				assert.Equal(t, "private-password", value["password"])
				_, _ = io.WriteString(w, `{"code":0,"data":{"token":"private-session"}}`)
			case "/v/api/v1/mdb/list":
				assert.Equal(t, "private-session", r.Header.Get("Authorization"))
				_, _ = io.WriteString(w, `{"code":0,"data":[{"guid":"media","dir_list":["/nas"]}]}`)
			case "/v/api/v1/mdb/scan/media":
				_, _ = io.WriteString(w, `{"code":0,"data":true}`)
			default:
				t.Errorf("unexpected route: %s", r.URL.Path)
				w.WriteHeader(404)
			}
		}))
	}
	first, second := makeUpstream(&firstCalls), makeUpstream(&secondCalls)
	defer first.Close()
	defer second.Close()
	source, destination, dataDir := t.TempDir(), t.TempDir(), t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	cfg := config.Config{PublicURL: "http://example.test", WebhookToken: "mock-webhook", Admin: config.AdminConfig{Username: "admin", Password: "admin-password"}, Storages: []config.StorageConfig{{ID: "local", Type: "local", Root: source}}, Tasks: []config.TaskConfig{{ID: "films", StorageID: "local", Source: "/", Destination: destination}}, FNOS: config.FNOSConfig{Enabled: true, Endpoint: first.URL, Username: "private-user", Password: "private-password", Token: "private-session", APIKey: "private-key", SigningSecret: "private-sign", Refresh: config.FNOSRefreshConfig{Enabled: true, PathMappings: []config.FNOSPathMapping{{From: "/", To: "/nas"}}}}}
	require.NoError(t, config.Save(configPath, cfg))
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	a, err := New(cfg)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, a.Start(ctx))
	call := func(method, target string, body any, auth bool) *httptest.ResponseRecorder {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		if body == nil {
			data = nil
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(data))
		if auth {
			request.SetBasicAuth("admin", "admin-password")
		}
		response := httptest.NewRecorder()
		a.Handler().ServeHTTP(response, request)
		return response
	}
	noSecrets := func(value string) {
		for _, secret := range []string{"private-user", "private-password", "private-session", "private-key", "private-sign"} {
			assert.NotContains(t, value, secret)
		}
	}
	for _, target := range []string{"/api/fnos/test", "/api/tasks/films/fnos-refresh"} {
		assert.Equal(t, 401, call("POST", target, nil, false).Code)
	}
	assert.Zero(t, firstCalls.Load())
	response := call("GET", "/api/config/managed", nil, true)
	require.Equal(t, 200, response.Code)
	noSecrets(response.Body.String())
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	var envelope struct {
		Managed config.ManagedConfig `json:"managed"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &envelope))
	assert.Equal(t, config.RedactedSecret, envelope.Managed.FNOS.Username)
	// TLS verification is initially strict through the actual management endpoint.
	response = call("POST", "/api/fnos/test", nil, true)
	assert.Equal(t, 502, response.Code)
	noSecrets(response.Body.String())
	assert.Zero(t, firstCalls.Load())
	managed := envelope.Managed
	managed.FNOS.InsecureSkipVerify = true
	managed.FNOS.Username = ""
	managed.FNOS.Password = ""
	managed.FNOS.Token = ""
	managed.FNOS.APIKey = ""
	managed.FNOS.SigningSecret = ""
	response = call("PUT", "/api/config/managed", managed, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	noSecrets(response.Body.String())
	assert.Contains(t, response.Body.String(), `"restart_required":false`)
	disk, err := config.LoadDisk(configPath)
	require.NoError(t, err)
	assert.Equal(t, cfg.FNOS.Password, disk.FNOS.Password)
	assert.Equal(t, cfg.FNOS.Username, disk.FNOS.Username)
	assert.Equal(t, cfg.FNOS.Token, disk.FNOS.Token)
	response = call("POST", "/api/fnos/test", nil, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	noSecrets(response.Body.String())
	response = call("POST", "/api/tasks/films/fnos-refresh", nil, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"directories":1`)
	entries, err := os.ReadDir(destination)
	require.NoError(t, err)
	assert.Empty(t, entries, "manual refresh cannot generate or delete output")
	noSecrets(call("GET", "/api/history", nil, true).Body.String())
	noSecrets(call("GET", "/api/tasks", nil, true).Body.String())
	// A draft connection test neither changes config nor replaces the active runtime.
	draft := managed.FNOS
	draft.Endpoint = second.URL
	response = call("POST", "/api/fnos/test", map[string]any{"config": draft}, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	disk, err = config.LoadDisk(configPath)
	require.NoError(t, err)
	assert.Equal(t, first.URL, disk.FNOS.Endpoint)
	before := firstCalls.Load()
	managed.FNOS.Endpoint = second.URL
	response = call("PUT", "/api/config/managed", managed, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	response = call("POST", "/api/tasks/films/fnos-refresh", nil, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	assert.Equal(t, before, firstCalls.Load())
	assert.Positive(t, secondCalls.Load())
	// Rejected endpoint errors cannot echo supplied URL credentials.
	managed.FNOS.Endpoint = "https://private-user:private-password@invalid.test"
	response = call("PUT", "/api/config/managed", managed, true)
	assert.Equal(t, 400, response.Code)
	noSecrets(response.Body.String())
}

func TestFNOSControlsRequireConfiguredBasicAuth(t *testing.T) {
	a, err := New(config.Config{PublicURL: "http://example.test", WebhookToken: "mock"})
	require.NoError(t, err)
	for _, target := range []string{"/api/fnos/test", "/api/tasks/films/fnos-refresh"} {
		response := httptest.NewRecorder()
		a.Handler().ServeHTTP(response, httptest.NewRequest("POST", target, nil))
		assert.Equal(t, 403, response.Code)
		assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	}
}
