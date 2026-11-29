package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/cronexpr"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/jsonio"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/pathpolicy"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/urlpolicy"
)

const CurrentVersion = 1
const maximumConfigBytes = 2 << 20

var RedactedSecret = strings.Repeat("*", 8)

type Config struct {
	Version      int               `json:"version"`
	Listen       string            `json:"listen"`
	PublicURL    string            `json:"public_url"`
	WebhookToken string            `json:"webhook_token"`
	Admin        AdminConfig       `json:"admin"`
	Storages     []StorageConfig   `json:"storages"`
	Tasks        []TaskConfig      `json:"tasks"`
	Plugins      []PluginConfig    `json:"plugins"`
	Integrations IntegrationConfig `json:"integrations"`
	TMDB         TMDBConfig        `json:"tmdb"`
	MediaTools   MediaToolsConfig  `json:"media_tools"`
	History      HistoryConfig     `json:"history"`
	MediaProxy   MediaProxyConfig  `json:"media_proxy"`
	FNOS         FNOSConfig        `json:"fnos"`
	Path         string            `json:"-"`
}

// ManagedConfig contains settings that are edited through the management UI.
// Bootstrap settings such as listen addresses and administrator credentials are
// intentionally excluded so this value cannot overwrite them.
type ManagedConfig struct {
	Storages     []StorageConfig   `json:"storages"`
	Tasks        []TaskConfig      `json:"tasks"`
	Plugins      []PluginConfig    `json:"plugins"`
	Integrations IntegrationConfig `json:"integrations"`
	TMDB         TMDBConfig        `json:"tmdb"`
	MediaTools   MediaToolsConfig  `json:"media_tools"`
	History      HistoryConfig     `json:"history"`
	MediaProxy   MediaProxyConfig  `json:"media_proxy"`
	FNOS         FNOSConfig        `json:"fnos"`
}

type MediaProxyConfig struct {
	Enabled             bool   `json:"enabled"`
	Listen              string `json:"listen"`
	Upstream            string `json:"upstream"`
	ServerType          string `json:"server_type"`
	RewritePlaybackInfo bool   `json:"rewrite_playback_info"`
}

type HistoryConfig struct {
	Path       string `json:"path"`
	MaxEntries int    `json:"max_entries"`
}

type MediaToolsConfig struct {
	FFmpeg         string `json:"ffmpeg"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

type TMDBConfig struct {
	APIKey       string `json:"api_key"`
	Language     string `json:"language"`
	CacheMinutes int    `json:"cache_minutes,omitempty"`
	BaseURL      string `json:"base_url,omitempty"`
	ImageBaseURL string `json:"image_base_url,omitempty"`
	ProxyURL     string `json:"proxy_url,omitempty"`
}

type IntegrationConfig struct {
	CloudDrive2 map[string]string `json:"clouddrive2"`
	MoviePilot  map[string]string `json:"moviepilot"`
}

type AdminConfig struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type StorageConfig struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Root         string `json:"root"`
	Endpoint     string `json:"endpoint"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	Token        string `json:"token"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	RootFileID   string `json:"root_file_id,omitempty"`
}

type TaskConfig struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	StorageID          string         `json:"storage_id"`
	Source             string         `json:"source"`
	Destination        string         `json:"destination"`
	Schedule           string         `json:"schedule"`
	FileIDMode         bool           `json:"file_id_mode"`
	DirTimeCheck       bool           `json:"dir_time_check"`
	Watch              bool           `json:"watch"`
	Incremental        bool           `json:"incremental"`
	SyncDelete         bool           `json:"sync_delete"`
	SyncDeleteMaxCount int            `json:"sync_delete_max_count,omitempty"`
	MediaExt           []string       `json:"media_ext"`
	CopyExt            []string       `json:"copy_ext"`
	MinSize            int64          `json:"min_size"`
	MaxSize            int64          `json:"max_size"`
	Plugins            []PluginConfig `json:"plugins"`
	KeepLocal          []string       `json:"keep_local"`
}

type PluginConfig struct {
	FNOS          *FNOSRefreshConfig `json:"fnos,omitempty"`
	Type          string             `json:"type"`
	Pattern       string             `json:"pattern"`
	Replacement   string             `json:"replacement"`
	Template      string             `json:"template,omitempty"`
	MatchMode     string             `json:"match_mode,omitempty"`
	FilterMode    string             `json:"filter_mode,omitempty"`
	DirectoryOnly bool               `json:"directory_only,omitempty"`
	CaseSensitive bool               `json:"case_sensitive,omitempty"`
	DelayMS       int                `json:"delay_ms,omitempty"`
	MaxBytes      int                `json:"max_bytes,omitempty"`
}

// Clone returns a deep copy suitable for transactional edits.
func (c Config) Clone() Config {
	clone := c
	clone.Storages = append([]StorageConfig(nil), c.Storages...)
	clone.Tasks = make([]TaskConfig, len(c.Tasks))
	for index, task := range c.Tasks {
		clone.Tasks[index] = task
		clone.Tasks[index].MediaExt = append([]string(nil), task.MediaExt...)
		clone.Tasks[index].CopyExt = append([]string(nil), task.CopyExt...)
		clone.Tasks[index].Plugins = ClonePlugins(task.Plugins)
		clone.Tasks[index].KeepLocal = append([]string(nil), task.KeepLocal...)
	}
	clone.Plugins = ClonePlugins(c.Plugins)
	clone.FNOS.Refresh = c.FNOS.Refresh.Clone()
	return clone
}

func Load(path string) (Config, error) {
	cfg, err := LoadDisk(path)
	if err != nil {
		return Config{}, err
	}
	data, err := readConfigFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var metadata struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return Config{}, err
	}
	if metadata.Version == nil {
		if err := Save(path, cfg); err != nil {
			return Config{}, fmt.Errorf("migrate config to version %d: %w", CurrentVersion, err)
		}
		cfg.Path = path
	}
	applyEnv(&cfg)
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

func LoadDisk(path string) (Config, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := jsonio.DecodeObject(bytes.NewReader(data), &cfg, maximumConfigBytes); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = CurrentVersion
	}
	if cfg.Version != CurrentVersion {
		return Config{}, fmt.Errorf("unsupported config version %d (current %d)", cfg.Version, CurrentVersion)
	}
	cfg.Path = path
	if cfg.Listen == "" {
		cfg.Listen = ":8024"
	}
	for index := range cfg.Tasks {
		if absolute, absErr := filepath.Abs(cfg.Tasks[index].Destination); absErr == nil {
			cfg.Tasks[index].Destination = absolute
		}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func readConfigFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximumConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maximumConfigBytes {
		return nil, fmt.Errorf("configuration exceeds %d bytes", maximumConfigBytes)
	}
	return data, nil
}

func Save(path string, cfg Config) error {
	return save(path, cfg, true)
}

// RestoreBackup atomically restores the last-known-good file while preserving
// that backup for another recovery attempt.
func RestoreBackup(path string) error {
	backup, err := readConfigFile(path + ".bak")
	if err != nil {
		return fmt.Errorf("read backup: %w", err)
	}
	var cfg Config
	if err := jsonio.DecodeObject(bytes.NewReader(backup), &cfg, maximumConfigBytes); err != nil {
		return fmt.Errorf("decode backup: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = CurrentVersion
	}
	cfg.Path = path
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate backup: %w", err)
	}
	return writeAtomic(path, backup, false)
}

// RewritePermissions reapplies the private file mode after an external editor
// replaces the configuration file.
func RewritePermissions(path string) error {
	return os.Chmod(path, 0o600)
}

func save(path string, cfg Config, backup bool) error {
	if path == "" {
		return errors.New("configuration path is not available")
	}
	cfg.Version, cfg.Path = CurrentVersion, ""
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate configuration: %w", err)
	}
	data, err := encodeConfig(cfg)
	if err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	if err := writeAtomic(path, data, backup); err != nil {
		return fmt.Errorf("write configuration: %w", err)
	}
	return nil
}

// BeginRestore replaces the active file with its backup and returns a rollback
// that restores the exact previous bytes without modifying the backup.
func BeginRestore(path string) (Config, func() error, error) {
	// The previous file is an opaque rollback snapshot. It may itself be
	// malformed, oversized, or absent when an operator needs backup recovery.
	previous, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, nil, fmt.Errorf("read active configuration: %w", err)
	}
	cfg, err := Restore(path)
	if err != nil {
		return Config{}, nil, err
	}
	return cfg, func() error {
		if existed {
			return writeAtomic(path, previous, false)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, nil
}

func Restore(path string) (Config, error) {
	backup := path + ".bak"
	cfg, err := LoadDisk(backup)
	if err != nil {
		return Config{}, fmt.Errorf("validate backup: %w", err)
	}
	cfg.Version, cfg.Path = CurrentVersion, ""
	data, err := encodeConfig(cfg)
	if err != nil {
		return Config{}, err
	}
	if err := writeAtomic(path, data, false); err != nil {
		return Config{}, err
	}
	cfg.Path = path
	return cfg, nil
}

func encodeConfig(cfg Config) ([]byte, error) {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if len(data) > maximumConfigBytes {
		return nil, fmt.Errorf("configuration exceeds %d bytes", maximumConfigBytes)
	}
	return data, nil
}

func writeAtomic(path string, data []byte, backup bool) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	if backup {
		if current, err := os.ReadFile(path); err == nil {
			if err := os.WriteFile(path+".bak.tmp", current, 0o600); err != nil {
				return err
			}
			if err := os.Chmod(path+".bak.tmp", 0o600); err != nil {
				return err
			}
			if err := os.Rename(path+".bak.tmp", path+".bak"); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	temporary, err := os.CreateTemp(directory, ".smartstrm-config-*")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryName, path); err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err == nil {
		defer dir.Close()
		err = dir.Sync()
	}
	return err
}

func (c Config) Redacted() Config {
	c.FNOS = c.FNOS.Redacted()
	c.Path = ""
	c.Storages = append([]StorageConfig(nil), c.Storages...)
	if c.WebhookToken != "" {
		c.WebhookToken = RedactedSecret
	}
	if c.Admin.Password != "" {
		c.Admin.Password = RedactedSecret
	}
	if c.TMDB.APIKey != "" {
		c.TMDB.APIKey = RedactedSecret
	}
	for index := range c.Storages {
		if c.Storages[index].Password != "" {
			c.Storages[index].Password = RedactedSecret
		}
		if c.Storages[index].Token != "" {
			c.Storages[index].Token = RedactedSecret
		}
		if c.Storages[index].ClientSecret != "" {
			c.Storages[index].ClientSecret = RedactedSecret
		}
	}
	return c
}

func (c Config) Managed() ManagedConfig {
	return ManagedConfig{
		Storages:     c.Storages,
		Tasks:        c.Tasks,
		Plugins:      c.Plugins,
		Integrations: c.Integrations,
		TMDB:         c.TMDB,
		MediaTools:   c.MediaTools,
		History:      c.History,
		MediaProxy:   c.MediaProxy,
		FNOS:         c.FNOS,
	}
}

func (c *Config) ApplyManaged(managed ManagedConfig) {
	c.Storages = managed.Storages
	c.Tasks = managed.Tasks
	c.Plugins = managed.Plugins
	c.Integrations = managed.Integrations
	c.TMDB = managed.TMDB
	c.MediaTools = managed.MediaTools
	c.History = managed.History
	c.MediaProxy = managed.MediaProxy
	c.FNOS = managed.FNOS
}

func PreserveSecrets(candidate *Config, current Config) {
	PreserveFNOSSecrets(&candidate.FNOS, current.FNOS)
	if candidate.WebhookToken == "" || candidate.WebhookToken == RedactedSecret {
		candidate.WebhookToken = current.WebhookToken
	}
	if candidate.Admin.Password == "" || candidate.Admin.Password == RedactedSecret {
		candidate.Admin.Password = current.Admin.Password
	}
	if candidate.TMDB.APIKey == "" || candidate.TMDB.APIKey == RedactedSecret {
		candidate.TMDB.APIKey = current.TMDB.APIKey
	}
	existing := make(map[string]StorageConfig, len(current.Storages))
	for _, item := range current.Storages {
		existing[item.ID] = item
	}
	for index := range candidate.Storages {
		previous := existing[candidate.Storages[index].ID]
		if candidate.Storages[index].Password == "" || candidate.Storages[index].Password == RedactedSecret {
			candidate.Storages[index].Password = previous.Password
		}
		if candidate.Storages[index].Token == "" || candidate.Storages[index].Token == RedactedSecret {
			candidate.Storages[index].Token = previous.Token
		}
		if candidate.Storages[index].ClientSecret == "" || candidate.Storages[index].ClientSecret == RedactedSecret {
			candidate.Storages[index].ClientSecret = previous.ClientSecret
		}
	}
}

func (c Config) Validate() error {
	if err := c.FNOS.Validate(); err != nil {
		return err
	}
	if c.Version != 0 && c.Version != CurrentVersion {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	if c.WebhookToken == "" {
		return errors.New("webhook_token must not be empty")
	}
	if c.PublicURL == "" {
		return errors.New("public_url must not be empty")
	}
	publicURL, err := url.Parse(c.PublicURL)
	if err != nil || (publicURL.Scheme != "http" && publicURL.Scheme != "https") || publicURL.Host == "" || publicURL.User != nil || publicURL.RawQuery != "" || publicURL.Fragment != "" {
		return errors.New("public_url must be an absolute HTTP(S) URL")
	}
	if c.Admin.Username != "" && c.Admin.Password == "" {
		return errors.New("admin.password must not be empty when admin.username is set")
	}
	if c.History.Path != "" {
		cleaned := filepath.Clean(c.History.Path)
		if !filepath.IsAbs(cleaned) || cleaned == string(filepath.Separator) {
			return errors.New("history.path must be an absolute non-root path")
		}
	}
	if c.History.MaxEntries < 0 || c.History.MaxEntries > 100000 {
		return errors.New("history.max_entries must be between 0 and 100000")
	}
	if c.MediaProxy.Enabled {
		if c.MediaProxy.Listen == "" {
			return errors.New("media_proxy.listen must not be empty when enabled")
		}
		if _, err := net.ResolveTCPAddr("tcp", c.MediaProxy.Listen); err != nil {
			return fmt.Errorf("media_proxy.listen is invalid: %w", err)
		}
		upstream, err := url.Parse(c.MediaProxy.Upstream)
		if err != nil || (upstream.Scheme != "http" && upstream.Scheme != "https") || upstream.Host == "" || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
			return errors.New("media_proxy.upstream must be an HTTP(S) URL without credentials, query, or fragment")
		}
		if c.MediaProxy.ServerType != "" && c.MediaProxy.ServerType != "emby" && c.MediaProxy.ServerType != "jellyfin" {
			return errors.New("media_proxy.server_type must be emby or jellyfin")
		}
		if c.MediaProxy.RewritePlaybackInfo && c.MediaProxy.ServerType == "" {
			return errors.New("media_proxy.server_type is required when rewrite_playback_info is enabled")
		}
	}
	storageIDs := make(map[string]struct{}, len(c.Storages))
	for _, storage := range c.Storages {
		if storage.ID == "" || storage.Type == "" {
			return errors.New("every storage needs id and type")
		}
		if !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(storage.ID) {
			return fmt.Errorf("storage id %q may only contain letters, numbers, _ and -", storage.ID)
		}
		if _, exists := storageIDs[storage.ID]; exists {
			return fmt.Errorf("duplicate storage id %q", storage.ID)
		}
		switch strings.ToLower(storage.Type) {
		case "local":
			if _, err := pathpolicy.AbsoluteNonRoot(storage.Root); err != nil {
				return fmt.Errorf("storage %q root: %w", storage.ID, err)
			}
		case "webdav", "openlist", "quark", "115", "189", "123":
			if _, err := urlpolicy.ParseHTTP(storage.Endpoint, false); err != nil {
				return fmt.Errorf("storage %q endpoint: %w", storage.ID, err)
			}
		case "123_open", "123-open":
			if storage.ClientID == "" {
				return fmt.Errorf("storage %q client_id must not be empty", storage.ID)
			}
			if storage.ClientSecret == "" {
				return fmt.Errorf("storage %q client_secret must not be empty", storage.ID)
			}
			if storage.Endpoint != "" {
				return fmt.Errorf("storage %q endpoint must be empty for 123_open", storage.ID)
			}
			if storage.RootFileID != "" {
				rootFileID, err := strconv.ParseInt(storage.RootFileID, 10, 64)
				if err != nil || rootFileID < 0 {
					return fmt.Errorf("storage %q root_file_id must be a non-negative integer", storage.ID)
				}
			}
		case "ani_open", "ani-open":
			if storage.Endpoint != "" {
				if _, err := urlpolicy.ParseHTTP(storage.Endpoint, true); err != nil {
					return fmt.Errorf("storage %q endpoint: %w", storage.ID, err)
				}
			}
		default:
			return fmt.Errorf("storage %q has unsupported type %q", storage.ID, storage.Type)
		}
		storageIDs[storage.ID] = struct{}{}
	}
	taskIDs := make(map[string]struct{}, len(c.Tasks))
	if err := validatePlugins("global", c.Plugins); err != nil {
		return err
	}
	for _, task := range c.Tasks {
		if task.SyncDeleteMaxCount < 0 {
			return fmt.Errorf("task %q sync_delete_max_count must not be negative", task.ID)
		}
		if task.ID == "" || task.StorageID == "" || task.Destination == "" {
			return errors.New("every task needs id, storage_id and destination")
		}
		if _, exists := taskIDs[task.ID]; exists {
			return fmt.Errorf("duplicate task id %q", task.ID)
		}
		taskIDs[task.ID] = struct{}{}
		if _, exists := storageIDs[task.StorageID]; !exists {
			return fmt.Errorf("task %q references unknown storage %q", task.ID, task.StorageID)
		}
		destination := filepath.Clean(task.Destination)
		if !filepath.IsAbs(destination) || destination == string(filepath.Separator) {
			return fmt.Errorf("task %q destination must be an absolute non-root path", task.ID)
		}
		if err := validatePlugins("task "+task.ID, task.Plugins); err != nil {
			return err
		}
		if task.Schedule != "" {
			if _, err := cronexpr.Parse(task.Schedule); err != nil {
				return fmt.Errorf("task %q schedule: %w", task.ID, err)
			}
		}
	}
	// Output directories are exclusive. Comparing canonical ancestors also
	// catches aliases through symlinks before a destination has been created.
	destinations := make([]string, len(c.Tasks))
	for i, task := range c.Tasks {
		canonical, err := pathpolicy.Canonical(task.Destination)
		if err != nil {
			return fmt.Errorf("task %q destination: %w", task.ID, err)
		}
		destinations[i] = canonical
		for j := 0; j < i; j++ {
			if pathpolicy.Overlap(canonical, destinations[j]) {
				return fmt.Errorf("task %q destination overlaps task %q", task.ID, c.Tasks[j].ID)
			}
		}
		for _, local := range c.Storages {
			if !strings.EqualFold(local.Type, "local") {
				continue
			}
			root, err := pathpolicy.Canonical(local.Root)
			if err != nil {
				return err
			}
			if pathpolicy.Overlap(root, canonical) {
				return fmt.Errorf("task %q destination overlaps local storage %q", task.ID, local.ID)
			}
		}
	}
	return nil
}

func validatePlugins(scope string, plugins []PluginConfig) error {
	for _, plugin := range plugins {
		if err := ValidatePlugin(plugin); err != nil {
			return fmt.Errorf("%s: %w", scope, err)
		}
	}
	return nil
}

func ValidatePlugin(plugin PluginConfig) error {
	if plugin.FNOS != nil && plugin.Type != "fnos_refresh" {
		return errors.New("fnos settings require fnos_refresh plugin")
	}
	switch plugin.Type {
	case "fnos_refresh":
		if plugin.FNOS == nil {
			return errors.New("fnos_refresh requires fnos settings")
		}
		return plugin.FNOS.Validate()
	case "filename_skip":
	case "skip_regex", "replace_regex", "filename", "strm_replace":
		if plugin.Pattern == "" {
			return fmt.Errorf("%s pattern must not be empty", plugin.Type)
		}
		if _, err := regexp.Compile(plugin.Pattern); err != nil {
			return fmt.Errorf("%s pattern: %w", plugin.Type, err)
		}
		return nil
	case "request_delay":
		if plugin.DelayMS < 0 || plugin.DelayMS > 60000 {
			return fmt.Errorf("request_delay must be between 0 and 60000ms")
		}
		return nil
	case "illegal_filename":
		if plugin.MaxBytes < 0 || plugin.MaxBytes > 255 {
			return fmt.Errorf("illegal_filename max_bytes must be between 0 and 255")
		}
		return nil
	case "custom_strm_filename":
		if strings.TrimSpace(plugin.Template) == "" || plugin.Template == "." || plugin.Template == ".." || strings.ContainsAny(plugin.Template, "/\\\\\x00\r\n") {
			return fmt.Errorf("custom_strm_filename template must be a filename")
		}
		return nil
	case "infuse_iso":
		return nil
	default:
		return fmt.Errorf("unsupported plugin %q", plugin.Type)
	}
	if plugin.Pattern == "" {
		return fmt.Errorf("filename_skip pattern must not be empty")
	}
	if plugin.MatchMode != "" && plugin.MatchMode != "literal" && plugin.MatchMode != "regex" {
		return fmt.Errorf("filename_skip match_mode must be literal or regex")
	}
	if plugin.FilterMode != "" && plugin.FilterMode != "exclude" && plugin.FilterMode != "include" {
		return fmt.Errorf("filename_skip filter_mode must be exclude or include")
	}
	if plugin.MatchMode == "regex" {
		pattern := plugin.Pattern
		if !plugin.CaseSensitive {
			pattern = "(?i)" + pattern
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("filename_skip pattern: %w", err)
		}
	}
	return nil
}

func applyEnv(cfg *Config) {
	if value := os.Getenv("PORT"); value != "" {
		cfg.Listen = ":" + strings.TrimPrefix(value, ":")
	}
	if value := os.Getenv("ADMIN_USERNAME"); value != "" {
		cfg.Admin.Username = value
	}
	if value := os.Getenv("ADMIN_PASSWORD"); value != "" {
		cfg.Admin.Password = value
	}
	if value := os.Getenv("WEBHOOK_TOKEN"); value != "" {
		cfg.WebhookToken = value
	}
}

// Effective applies process environment overrides to a detached runtime copy.
// Persist the disk candidate, never this value, so environment secrets stay out
// of configuration files and backups.
func Effective(cfg Config) Config { cfg = cfg.Clone(); applyEnv(&cfg); return cfg }
