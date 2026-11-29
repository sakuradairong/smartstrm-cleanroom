package config

import (
	"errors"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/urlpolicy"
)

// FNOSConfig holds service credentials separately from task-visible plugin settings.
// Zero values keep old configurations offline and preserve normal TLS verification.
type FNOSConfig struct {
	Enabled            bool              `json:"enabled"`
	Endpoint           string            `json:"endpoint"`
	ForceHTTPS         bool              `json:"force_https"`
	InsecureSkipVerify bool              `json:"insecure_skip_verify"`
	Username           string            `json:"username"`
	Password           string            `json:"password"`
	Token              string            `json:"token"`
	APIKey             string            `json:"api_key"`
	SigningSecret      string            `json:"signing_secret"`
	TimeoutSeconds     int               `json:"timeout_seconds"`
	Refresh            FNOSRefreshConfig `json:"refresh"`
}

type FNOSPathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type FNOSRefreshConfig struct {
	Enabled         bool              `json:"enabled"`
	PathSource      string            `json:"path_source,omitempty"` // source (mounted cloud) or destination (STRM)
	PathMappings    []FNOSPathMapping `json:"path_mappings,omitempty"`
	LibraryID       string            `json:"library_id,omitempty"`
	ScanTaskRoot    *bool             `json:"scan_task_root,omitempty"`    // nil means true
	ScanChangedDirs *bool             `json:"scan_changed_dirs,omitempty"` // nil means true
	Directories     []string          `json:"directories,omitempty"`       // absolute paths within the selected task root
	RemoveMissing   bool              `json:"remove_missing"`
}

func (c FNOSConfig) Validate() error {
	if c.Endpoint != "" || c.Enabled {
		parsed, err := urlpolicy.ParseHTTP(c.Endpoint, false)
		if err != nil || parsed.Hostname() == "" {
			return errors.New("fnos.endpoint must be an HTTP(S) base URL without credentials, query or fragment")
		}
		if parsed.Port() != "" {
			port, err := strconv.Atoi(parsed.Port())
			if err != nil || port < 1 || port > 65535 {
				return errors.New("fnos.endpoint port must be between 1 and 65535")
			}
		}
		// ParseHTTP is shared; reject empty fragments/queries as well for this credential endpoint.
		if strings.ContainsAny(c.Endpoint, "?#") {
			return errors.New("fnos.endpoint must not contain query or fragment delimiters")
		}
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 300 {
		return errors.New("fnos.timeout_seconds must be between 0 and 300 (0 uses 30 seconds)")
	}
	if c.Enabled && c.Token == "" && (c.Username == "" || c.Password == "") {
		return errors.New("fnos requires a token or username and password")
	}
	if (c.APIKey == "") != (c.SigningSecret == "") {
		return errors.New("fnos.api_key and signing_secret must be supplied together")
	}
	for _, value := range []string{c.Username, c.Password, c.Token, c.APIKey, c.SigningSecret} {
		if len(value) > 8192 || strings.ContainsFunc(value, unicode.IsControl) {
			return errors.New("fnos credential contains control characters or exceeds the size limit")
		}
	}
	return c.Refresh.Validate()
}

func (c FNOSRefreshConfig) Validate() error {
	if c.PathSource != "" && c.PathSource != "source" && c.PathSource != "destination" {
		return errors.New("fnos.path_source must be source or destination")
	}
	if len(c.PathMappings) > 256 || len(c.Directories) > 256 {
		return errors.New("fnos allows at most 256 mappings and directories")
	}
	seen := map[string]bool{}
	for _, mapping := range c.PathMappings {
		if !FNOSPathValid(mapping.From) || !FNOSPathValid(mapping.To) {
			return errors.New("fnos path mappings require clean absolute paths")
		}
		if seen[mapping.From] {
			return errors.New("fnos path mapping source must be unique")
		}
		seen[mapping.From] = true
	}
	for _, directory := range c.Directories {
		if !FNOSPathValid(directory) {
			return errors.New("fnos directories require clean absolute paths")
		}
	}
	if len(c.LibraryID) > 256 || strings.ContainsFunc(c.LibraryID, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) {
		return errors.New("fnos.library_id must contain only letters, numbers, _ and -")
	}

	if c.Enabled && !FNOSScanEnabled(c.ScanTaskRoot) && !FNOSScanEnabled(c.ScanChangedDirs) && len(c.Directories) == 0 {
		return errors.New("fnos requires at least one scan scope")
	}
	return nil
}

func FNOSPathValid(value string) bool {
	return len(value) <= 4096 && strings.HasPrefix(value, "/") && path.Clean(value) == value && !strings.ContainsAny(value, "\\") && !strings.ContainsFunc(value, unicode.IsControl)
}
func FNOSScanEnabled(value *bool) bool { return value == nil || *value }
func (c FNOSRefreshConfig) Clone() FNOSRefreshConfig {
	c.PathMappings = append([]FNOSPathMapping(nil), c.PathMappings...)
	c.Directories = append([]string(nil), c.Directories...)
	if c.ScanTaskRoot != nil {
		value := *c.ScanTaskRoot
		c.ScanTaskRoot = &value
	}
	if c.ScanChangedDirs != nil {
		value := *c.ScanChangedDirs
		c.ScanChangedDirs = &value
	}
	return c
}
func ClonePlugins(plugins []PluginConfig) []PluginConfig {
	result := append([]PluginConfig(nil), plugins...)
	for i := range result {
		if result[i].FNOS != nil {
			value := result[i].FNOS.Clone()
			result[i].FNOS = &value
		}
	}
	return result
}
func (c FNOSConfig) Redacted() FNOSConfig {
	for _, value := range []*string{&c.Username, &c.Password, &c.Token, &c.APIKey, &c.SigningSecret} {
		if *value != "" {
			*value = RedactedSecret
		}
	}
	return c
}
func PreserveFNOSSecrets(candidate *FNOSConfig, current FNOSConfig) {
	for _, pair := range [][2]*string{{&candidate.Username, &current.Username}, {&candidate.Password, &current.Password}, {&candidate.Token, &current.Token}, {&candidate.APIKey, &current.APIKey}, {&candidate.SigningSecret, &current.SigningSecret}} {
		if *pair[0] == "" || *pair[0] == RedactedSecret {
			*pair[0] = *pair[1]
		}
	}
}
