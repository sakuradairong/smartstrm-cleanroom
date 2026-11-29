package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFNOSValidationDefaultsAndSecrets(t *testing.T) {
	require.NoError(t, (FNOSConfig{}).Validate())
	for _, endpoint := range []string{"ftp://example.test", "https://user:password@example.test", "https://example.test/#fragment", "https://example.test/#", "https://example.test/?token=secret", "https://example.test/?", "https://:443", "https://example.test:65536", "http://example.test:0"} {
		t.Run(endpoint, func(t *testing.T) {
			err := (FNOSConfig{Endpoint: endpoint}).Validate()
			require.Error(t, err)
			assert.NotContains(t, err.Error(), endpoint)
		})
	}
	for _, candidate := range []FNOSConfig{{Enabled: true, Endpoint: "https://example.test"}, {TimeoutSeconds: -1}, {TimeoutSeconds: 301}, {APIKey: "only-key"}, {Token: "invalid\nvalue"}} {
		require.Error(t, candidate.Validate())
	}
	cfg := Config{PublicURL: "http://example.test", WebhookToken: "mock-webhook", FNOS: FNOSConfig{Enabled: true, Endpoint: "https://example.test", Username: "private-user", Password: "private-pass", Token: "private-token", APIKey: "private-key", SigningSecret: "private-sign"}}
	redacted := cfg.Redacted()
	data, err := json.Marshal(redacted)
	require.NoError(t, err)
	for _, secret := range []string{"private-user", "private-pass", "private-token", "private-key", "private-sign"} {
		assert.NotContains(t, string(data), secret)
	}
	for _, blank := range []string{"", RedactedSecret} {
		candidate := cfg.Clone()
		candidate.FNOS.Username = blank
		candidate.FNOS.Password = blank
		candidate.FNOS.Token = blank
		candidate.FNOS.APIKey = blank
		candidate.FNOS.SigningSecret = blank
		PreserveSecrets(&candidate, cfg)
		assert.Equal(t, cfg.FNOS, candidate.FNOS)
	}
	file := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, Save(file, cfg))
	loaded, err := Load(file)
	require.NoError(t, err)
	assert.False(t, loaded.FNOS.InsecureSkipVerify)
	assert.False(t, loaded.FNOS.Refresh.Enabled)
	assert.Equal(t, cfg.FNOS, loaded.Managed().FNOS)
}
func TestFNOSPluginValidationAndClone(t *testing.T) {
	yes := true
	refresh := FNOSRefreshConfig{Enabled: true, PathMappings: []FNOSPathMapping{{From: "/cloud", To: "/nas"}}, Directories: []string{"/cloud/movies"}, ScanTaskRoot: &yes}
	plugin := PluginConfig{Type: "fnos_refresh", FNOS: &refresh}
	require.NoError(t, ValidatePlugin(plugin))
	for _, options := range []FNOSRefreshConfig{{PathSource: "url"}, {PathMappings: []FNOSPathMapping{{From: "/cloud", To: "/nas"}, {From: "/cloud", To: "/other"}}}, {PathMappings: []FNOSPathMapping{{From: "/cloud/../escape", To: "/nas"}}}, {Directories: []string{"relative"}}, {LibraryID: "../escape"}, {LibraryID: "%2f..%2fscanall"}, {LibraryID: "secret\nlog"}} {
		require.Error(t, options.Validate())
	}
	require.Error(t, ValidatePlugin(PluginConfig{Type: "fnos_refresh"}))
	require.Error(t, ValidatePlugin(PluginConfig{Type: "infuse_iso", FNOS: &refresh}))
	cfg := Config{FNOS: FNOSConfig{Refresh: refresh}, Plugins: []PluginConfig{plugin}, Tasks: []TaskConfig{{Plugins: []PluginConfig{plugin}}}}
	clone := cfg.Clone()
	clone.FNOS.Refresh.PathMappings[0].To = "/changed"
	clone.Plugins[0].FNOS.Directories[0] = "/changed"
	*clone.Tasks[0].Plugins[0].FNOS.ScanTaskRoot = false
	assert.Equal(t, "/nas", cfg.FNOS.Refresh.PathMappings[0].To)
	assert.Equal(t, "/cloud/movies", cfg.Plugins[0].FNOS.Directories[0])
	assert.True(t, *cfg.Tasks[0].Plugins[0].FNOS.ScanTaskRoot)
	// Older files contain no fnos object and retain their original behavior.
	var old Config
	require.NoError(t, json.NewDecoder(strings.NewReader(`{"public_url":"http://example.test","webhook_token":"mock"}`)).Decode(&old))
	require.NoError(t, old.Validate())
	assert.False(t, old.FNOS.Enabled)
}
