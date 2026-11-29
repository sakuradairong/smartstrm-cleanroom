package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	valid := Config{
		PublicURL: "http://localhost:8024", WebhookToken: "secret",
		Storages: []StorageConfig{{ID: "media", Type: "local", Root: "/media"}},
		Tasks:    []TaskConfig{{ID: "movies", StorageID: "media", Destination: "/strm"}},
	}
	tests := []struct {
		name   string
		mutate func(*Config)
		match  string
	}{
		{name: "valid"},
		{name: "empty token", mutate: func(c *Config) { c.WebhookToken = "" }, match: "webhook_token"},
		{name: "relative public URL", mutate: func(c *Config) { c.PublicURL = "/stream" }, match: "public_url"},
		{name: "unsafe storage id", mutate: func(c *Config) { c.Storages[0].ID = "../media" }, match: "storage id"},
		{name: "empty local root", mutate: func(c *Config) { c.Storages[0].Root = "" }, match: "root"},
		{name: "relative local root", mutate: func(c *Config) { c.Storages[0].Root = "media" }, match: "absolute"},
		{name: "filesystem local root", mutate: func(c *Config) { c.Storages[0].Root = "/" }, match: "filesystem root"},
		{name: "unsupported storage type", mutate: func(c *Config) { c.Storages[0].Type = "mystery" }, match: "unsupported type"},
		{name: "storage endpoint scheme", mutate: func(c *Config) {
			c.Storages[0].Type, c.Storages[0].Endpoint = "openlist", "ftp://example.test"
		}, match: "HTTP(S)"},
		{name: "storage endpoint credentials", mutate: func(c *Config) {
			c.Storages[0].Type, c.Storages[0].Endpoint = "webdav", "https://user:pass@example.test/dav"
		}, match: "credentials"},
		{name: "storage endpoint query", mutate: func(c *Config) {
			c.Storages[0].Type, c.Storages[0].Endpoint = "openlist", "https://example.test/api?token=x"
		}, match: "query"},
		{name: "storage endpoint fragment", mutate: func(c *Config) {
			c.Storages[0].Type, c.Storages[0].Endpoint = "webdav", "https://example.test/dav#fragment"
		}, match: "fragment"},
		{name: "123 open missing client id", mutate: func(c *Config) {
			c.Storages[0] = StorageConfig{ID: "pan", Type: "123_open", ClientSecret: "secret", RootFileID: "0"}
		}, match: "client_id"},
		{name: "123 open missing client secret", mutate: func(c *Config) {
			c.Storages[0] = StorageConfig{ID: "pan", Type: "123_open", ClientID: "id", RootFileID: "0"}
		}, match: "client_secret"},
		{name: "123 open invalid root file id", mutate: func(c *Config) {
			c.Storages[0] = StorageConfig{ID: "pan", Type: "123_open", ClientID: "id", ClientSecret: "secret", RootFileID: "not-a-number"}
		}, match: "root_file_id"},
		{name: "unknown storage", mutate: func(c *Config) { c.Tasks[0].StorageID = "missing" }, match: "unknown storage"},
		{name: "negative sync delete cap", mutate: func(c *Config) { c.Tasks[0].SyncDeleteMaxCount = -1 }, match: "sync_delete_max_count"},
		{name: "zero sync delete cap", mutate: func(c *Config) { c.Tasks[0].SyncDeleteMaxCount = 0 }},
		{name: "positive sync delete cap", mutate: func(c *Config) { c.Tasks[0].SyncDeleteMaxCount = 50 }},
		{name: "empty filename skip", mutate: func(c *Config) { c.Tasks[0].Plugins = []PluginConfig{{Type: "filename_skip"}} }, match: "pattern"},
		{name: "invalid match mode", mutate: func(c *Config) {
			c.Tasks[0].Plugins = []PluginConfig{{Type: "filename_skip", Pattern: "x", MatchMode: "glob"}}
		}, match: "match_mode"},
		{name: "invalid filter mode", mutate: func(c *Config) { c.Plugins = []PluginConfig{{Type: "filename_skip", Pattern: "x", FilterMode: "keep"}} }, match: "filter_mode"},
		{name: "invalid skip regex", mutate: func(c *Config) {
			c.Tasks[0].Plugins = []PluginConfig{{Type: "filename_skip", Pattern: "[", MatchMode: "regex"}}
		}, match: "pattern"},
		{name: "invalid schedule", mutate: func(c *Config) { c.Tasks[0].Schedule = "60 * * * *" }, match: "schedule"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := valid
			cfg.Storages = append([]StorageConfig(nil), valid.Storages...)
			cfg.Tasks = append([]TaskConfig(nil), valid.Tasks...)
			if test.mutate != nil {
				test.mutate(&cfg)
			}
			err := cfg.Validate()
			if test.match == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), test.match)
		})
	}
}

func TestValidateAllowsANiEndpointQuery(t *testing.T) {
	cfg := Config{
		PublicURL: "http://localhost:8024", WebhookToken: "secret",
		Storages: []StorageConfig{{ID: "ani", Type: "ani_open", Endpoint: "https://example.test/feed.xml?mirror=1"}},
	}
	require.NoError(t, cfg.Validate())
}

func TestLoadMigratesLegacyAndCreatesBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"public_url":"http://localhost:8024","webhook_token":"secret","storages":[],"tasks":[]}`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0o644))
	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentVersion, cfg.Version)
	assert.Equal(t, path, cfg.Path)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"version": 1`)
	backup, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	assert.JSONEq(t, legacy, string(backup))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestSaveRestoreAndPreserveSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	first := Config{Version: CurrentVersion, PublicURL: "http://localhost:8024", WebhookToken: "first", Admin: AdminConfig{Username: "admin", Password: "password"}, TMDB: TMDBConfig{APIKey: "key"}, Storages: []StorageConfig{{ID: "media", Type: "local", Root: "/media", Password: "storage-pass", Token: "storage-token"}}}
	require.NoError(t, Save(path, first))
	second := first
	second.WebhookToken = "second"
	require.NoError(t, Save(path, second))
	restored, err := Restore(path)
	require.NoError(t, err)
	assert.Equal(t, "first", restored.WebhookToken)
	assert.Equal(t, CurrentVersion, restored.Version)
	loaded, err := LoadDisk(path)
	require.NoError(t, err)
	assert.Equal(t, "first", loaded.WebhookToken)
	backup, err := LoadDisk(path + ".bak")
	require.NoError(t, err)
	assert.Equal(t, "first", backup.WebhookToken)
	redacted := first.Redacted()
	assert.Equal(t, RedactedSecret, redacted.WebhookToken)
	assert.Equal(t, RedactedSecret, redacted.Storages[0].Token)
	PreserveSecrets(&redacted, first)
	assert.Equal(t, "first", redacted.WebhookToken)
	assert.Equal(t, "storage-token", redacted.Storages[0].Token)
	blank := first
	blank.Storages = append([]StorageConfig(nil), first.Storages...)
	blank.TMDB.APIKey = ""
	blank.Storages[0].Password = ""
	PreserveSecrets(&blank, first)
	assert.Equal(t, "key", blank.TMDB.APIKey)
	assert.Equal(t, "storage-pass", blank.Storages[0].Password)
}

func TestSaveRejectsEncodedOutputOverLimitWithoutChangingFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	current := Config{Version: CurrentVersion, PublicURL: "http://localhost", WebhookToken: "current"}
	previous := current
	previous.WebhookToken = "previous"
	require.NoError(t, Save(path, previous))
	require.NoError(t, Save(path, current))
	activeBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	backupBytes, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	candidate := current
	candidate.Tasks = []TaskConfig{{ID: "movies", Name: strings.Repeat("<", 350000), StorageID: "media", Destination: "/strm"}}
	candidate.Storages = []StorageConfig{{ID: "media", Type: "local", Root: "/media"}}

	err = Save(path, candidate)

	require.ErrorContains(t, err, "configuration exceeds")
	afterActive, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, activeBytes, afterActive)
	afterBackup, readErr := os.ReadFile(path + ".bak")
	require.NoError(t, readErr)
	require.Equal(t, backupBytes, afterBackup)
}

func TestRestoreRejectsEncodedOutputOverLimitWithoutChangingFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	active := Config{Version: CurrentVersion, PublicURL: "http://localhost", WebhookToken: "active"}
	require.NoError(t, Save(path, active))
	activeBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	backup := active
	backup.WebhookToken = "backup"
	backup.Storages = []StorageConfig{{ID: "media", Type: "local", Root: "/media"}}
	backup.Tasks = []TaskConfig{{ID: "movies", Name: strings.Repeat("<", 350000), StorageID: "media", Destination: "/strm"}}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(backup))
	require.Less(t, encoded.Len(), maximumConfigBytes)
	require.NoError(t, os.WriteFile(path+".bak", encoded.Bytes(), 0o600))
	backupBytes := append([]byte(nil), encoded.Bytes()...)

	_, err = Restore(path)

	require.ErrorContains(t, err, "configuration exceeds")
	afterActive, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, activeBytes, afterActive)
	afterBackup, readErr := os.ReadFile(path + ".bak")
	require.NoError(t, readErr)
	require.Equal(t, backupBytes, afterBackup)
}

func TestBeginRestorePreservesUnreadableOrMissingActiveFile(t *testing.T) {
	for _, state := range []string{"invalid JSON", "oversize", "missing"} {
		t.Run(state, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			backup := Config{Version: CurrentVersion, PublicURL: "http://localhost", WebhookToken: "backup"}
			require.NoError(t, Save(path+".bak", backup))
			backupBytes, err := os.ReadFile(path + ".bak")
			require.NoError(t, err)
			previous := []byte("invalid JSON\n")
			if state == "oversize" {
				previous = bytes.Repeat([]byte("x"), maximumConfigBytes+1)
			}
			if state != "missing" {
				require.NoError(t, os.WriteFile(path, previous, 0o600))
			}

			restored, rollback, err := BeginRestore(path)

			require.NoError(t, err, "a valid backup must remain usable for recovery")
			require.Equal(t, "backup", restored.WebhookToken)
			loaded, err := LoadDisk(path)
			require.NoError(t, err)
			require.Equal(t, "backup", loaded.WebhookToken)
			require.NoError(t, rollback())
			after, err := os.ReadFile(path)
			if state == "missing" {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.NoError(t, err)
				require.Equal(t, previous, after)
			}
			afterBackup, err := os.ReadFile(path + ".bak")
			require.NoError(t, err)
			require.Equal(t, backupBytes, afterBackup)
		})
	}
}

func TestPan123OpenSecretIsRedactedAndPreserved(t *testing.T) {
	current := Config{Storages: []StorageConfig{{ID: "pan", Type: "123_open", ClientID: "client-id", ClientSecret: "client-secret", RootFileID: "777"}}}
	redacted := current.Redacted()
	require.Len(t, redacted.Storages, 1)
	assert.Equal(t, RedactedSecret, redacted.Storages[0].ClientSecret)
	assert.Equal(t, "client-id", redacted.Storages[0].ClientID)
	assert.Equal(t, "777", redacted.Storages[0].RootFileID)

	PreserveSecrets(&redacted, current)
	assert.Equal(t, "client-secret", redacted.Storages[0].ClientSecret)
	redacted.Storages[0].ClientSecret = ""
	PreserveSecrets(&redacted, current)
	assert.Equal(t, "client-secret", redacted.Storages[0].ClientSecret)
}

func TestLoadRejectsUnknownAndFutureVersion(t *testing.T) {
	for name, content := range map[string]string{
		"unknown": `{"version":1,"public_url":"http://localhost","webhook_token":"x","surprise":true}`,
		"future":  `{"version":99,"public_url":"http://localhost","webhook_token":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			_, err := LoadDisk(path)
			require.Error(t, err)
		})
	}
}

func TestRedactedConfigIsJSONSafe(t *testing.T) {
	cfg := Config{WebhookToken: "secret-value", Admin: AdminConfig{Password: "admin-password"}, TMDB: TMDBConfig{APIKey: "tmdb-key"}}
	data, err := json.Marshal(cfg.Redacted())
	require.NoError(t, err)
	text := string(data)
	assert.NotContains(t, text, "secret-value")
	assert.NotContains(t, text, "admin-password")
	assert.NotContains(t, text, "tmdb-key")
}

func TestManagedConfigExcludesAndPreservesBootstrapSettings(t *testing.T) {
	cfg := Config{
		Listen:       ":8024",
		PublicURL:    "http://localhost:8024",
		WebhookToken: "webhook-secret",
		Admin:        AdminConfig{Username: "admin", Password: "admin-secret"},
		Storages:     []StorageConfig{{ID: "media", Type: "local", Root: "/media"}},
	}
	managed := cfg.Managed()
	managed.Storages = append(managed.Storages, StorageConfig{ID: "dav", Type: "webdav", Endpoint: "https://dav.example", Root: "/media"})
	cfg.ApplyManaged(managed)

	assert.Equal(t, ":8024", cfg.Listen)
	assert.Equal(t, "http://localhost:8024", cfg.PublicURL)
	assert.Equal(t, "webhook-secret", cfg.WebhookToken)
	assert.Equal(t, AdminConfig{Username: "admin", Password: "admin-secret"}, cfg.Admin)
	assert.Len(t, cfg.Storages, 2)
	require.NoError(t, cfg.Validate())
}

func TestMediaProxyValidation(t *testing.T) {
	base := Config{PublicURL: "http://localhost", WebhookToken: "secret"}
	base.MediaProxy = MediaProxyConfig{Enabled: true, Listen: ":8097", Upstream: "http://emby:8096", ServerType: "emby", RewritePlaybackInfo: true}
	require.NoError(t, base.Validate())
	base.MediaProxy.Listen = "bad address"
	require.ErrorContains(t, base.Validate(), "media_proxy.listen")
	base.MediaProxy.Listen = ":8097"
	base.MediaProxy.Upstream = "http://user:pass@emby:8096"
	require.ErrorContains(t, base.Validate(), "media_proxy.upstream")
	base.MediaProxy.Upstream = "http://emby:8096"
	base.MediaProxy.ServerType = "plex"
	require.ErrorContains(t, base.Validate(), "media_proxy.server_type")
	base.MediaProxy.ServerType = ""
	require.ErrorContains(t, base.Validate(), "media_proxy.server_type")
	base.MediaProxy = MediaProxyConfig{Enabled: false, Listen: "bad address", Upstream: "file:///tmp"}
	require.NoError(t, base.Validate(), "disabled proxy settings are inert")
}

func TestCloneDeepCopiesMutableSlices(t *testing.T) {
	original := Config{
		Storages: []StorageConfig{{ID: "one", Type: "local", Root: "/media"}},
		Tasks:    []TaskConfig{{ID: "task", MediaExt: []string{"mkv"}, CopyExt: []string{"srt"}, KeepLocal: []string{"poster.jpg"}, Plugins: []PluginConfig{{Type: "plugin"}}}},
		Plugins:  []PluginConfig{{Type: "global"}},
	}
	clone := original.Clone()
	clone.Storages[0].Root = "/changed"
	clone.Tasks[0].MediaExt[0] = "mp4"
	clone.Tasks[0].CopyExt[0] = "ass"
	clone.Tasks[0].KeepLocal[0] = "fanart.jpg"
	clone.Tasks[0].Plugins[0].Type = "changed"
	clone.Plugins[0].Type = "changed-global"
	assert.Equal(t, "/media", original.Storages[0].Root)
	assert.Equal(t, "mkv", original.Tasks[0].MediaExt[0])
	assert.Equal(t, "srt", original.Tasks[0].CopyExt[0])
	assert.Equal(t, "poster.jpg", original.Tasks[0].KeepLocal[0])
	assert.Equal(t, "plugin", original.Tasks[0].Plugins[0].Type)
	assert.Equal(t, "global", original.Plugins[0].Type)
}
