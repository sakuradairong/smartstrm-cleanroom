package fnos

import (
	"context"
	"crypto/md5"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func connection(endpoint string) config.FNOSConfig {
	return config.FNOSConfig{Enabled: true, Endpoint: endpoint, Username: "mock-user", Password: "mock-password", APIKey: "mock-key", SigningSecret: "mock-sign", TimeoutSeconds: 2}
}
func reply(w http.ResponseWriter, data any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
}
func testOptions() config.FNOSRefreshConfig {
	return config.FNOSRefreshConfig{Enabled: true, PathMappings: []config.FNOSPathMapping{{From: "/source", To: "/nas"}}}
}

func TestHTTPSAuthSignatureRootAndSubdirectory(t *testing.T) {
	var calls []string
	var dirs []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		fields, err := url.ParseQuery(r.Header.Get("authx"))
		assert.NoError(t, err)
		assert.Len(t, fields.Get("nonce"), 6)
		bodyHash := fmt.Sprintf("%x", md5.Sum(body))
		material := fmt.Sprintf("mock-sign_%s_%s_%s_%s_mock-key", r.URL.Path, fields.Get("nonce"), fields.Get("timestamp"), bodyHash)
		assert.Equal(t, fmt.Sprintf("%x", md5.Sum([]byte(material))), fields.Get("sign"))
		switch r.URL.Path {
		case "/v/api/v1/login":
			var payload map[string]string
			assert.NoError(t, json.Unmarshal(body, &payload))
			assert.Equal(t, map[string]string{"username": "mock-user", "password": "mock-password", "app_name": "trimemedia-web"}, payload)
			assert.Empty(t, r.Header.Get("Authorization"))
			reply(w, map[string]string{"token": "mock-session"})
		case "/v/api/v1/mdb/list":
			assert.Equal(t, "mock-session", r.Header.Get("Authorization"))
			reply(w, []Library{{ID: "media", Directories: []string{"/nas"}}})
		case "/v/api/v1/mdb/scan/media":
			var payload struct {
				Directories []string `json:"dir_list"`
			}
			assert.NoError(t, json.Unmarshal(body, &payload))
			dirs = payload.Directories
			reply(w, true)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	cfg := connection(strings.Replace(server.URL, "https:", "http:", 1))
	cfg.ForceHTTPS = true
	client, err := New(cfg)
	require.NoError(t, err)
	defer client.Close()
	// Trust the isolated server's CA without disabling verification.
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	client.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = pool
	result := client.Refresh(context.Background(), testOptions(), "/source", []string{"/source/season", "/source/season"})
	assert.Equal(t, Result{Status: "success", Libraries: 1, Directories: 2}, result)
	assert.Equal(t, []string{"/nas", "/nas/season"}, dirs)
	assert.Equal(t, []string{"POST /v/api/v1/login", "GET /v/api/v1/mdb/list", "POST /v/api/v1/mdb/scan/media"}, calls)
}

func TestSelfSignedDefaultRejectAndExplicitAllow(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); reply(w, []Library{}) }))
	defer server.Close()
	for _, allow := range []bool{false, true} {
		cfg := connection(server.URL)
		cfg.InsecureSkipVerify = allow
		cfg.Token = "mock-token"
		c, err := New(cfg)
		require.NoError(t, err)
		_, err = c.TestConnection(context.Background())
		c.Close()
		if allow {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "TLS")
			assert.Zero(t, calls.Load())
		}
	}
	assert.EqualValues(t, 1, calls.Load())
}

func TestExpiredTokenRenewsAtMostOncePerOperation(t *testing.T) {
	for _, scenario := range []string{"business-expired", "http-expired", "repeated-expired", "later-expired", "login-failure", "no-login-credentials"} {
		t.Run(scenario, func(t *testing.T) {
			var logins, lists, scans atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v/api/v1/login":
					logins.Add(1)
					if scenario == "login-failure" {
						_, _ = io.WriteString(w, `{"code":-2,"msg":"mock-password"}`)
						return
					}
					reply(w, map[string]string{"token": "new-token"})
				case "/v/api/v1/mdb/list":
					n := lists.Add(1)
					if n == 1 || scenario == "repeated-expired" {
						if scenario == "http-expired" {
							w.WriteHeader(401)
						} else {
							_, _ = io.WriteString(w, `{"code":-2,"msg":"mock-password"}`)
						}
						return
					}
					reply(w, []Library{{ID: "one", Directories: []string{"/nas"}}})
				default:
					scans.Add(1)
					if scenario == "later-expired" {
						_, _ = io.WriteString(w, `{"code":-2}`)
						return
					}
					reply(w, true)
				}
			}))
			defer server.Close()
			cfg := connection(server.URL)
			cfg.Token = "old-token"
			if scenario == "no-login-credentials" {
				cfg.Username = ""
				cfg.Password = ""
			}
			c, err := New(cfg)
			require.NoError(t, err)
			defer c.Close()
			result := c.Refresh(context.Background(), testOptions(), "/source", nil)
			if scenario == "business-expired" || scenario == "http-expired" {
				assert.Equal(t, "success", result.Status)
				assert.EqualValues(t, 1, scans.Load())
			} else {
				assert.Equal(t, "failed", result.Status)
				assert.NotContains(t, result.Error, "mock-password")
			}
			assert.LessOrEqual(t, logins.Load(), int32(1))
			assert.LessOrEqual(t, lists.Load(), int32(2))
			if scenario == "later-expired" {
				assert.EqualValues(t, 1, scans.Load())
			}
		})
	}
}

func TestBoundedResponsesRedactionAndNoRedirect(t *testing.T) {
	var destinationCalls atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { destinationCalls.Add(1) }))
	defer destination.Close()
	for _, scenario := range []string{"http-error", "business-error", "malformed", "trailing", "oversized", "redirect", "missing-code", "invalid-token", "unsafe-guid"} {
		t.Run(scenario, func(t *testing.T) {
			secret := "mock-password old-token mock-key mock-sign"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch scenario {
				case "http-error":
					w.WriteHeader(500)
					_, _ = io.WriteString(w, secret)
				case "business-error":
					_, _ = io.WriteString(w, `{"code":42,"msg":"`+secret+`"}`)
				case "malformed":
					_, _ = io.WriteString(w, secret)
				case "trailing":
					_, _ = io.WriteString(w, `{"code":0,"data":[]} `+secret)
				case "oversized":
					_, _ = io.WriteString(w, `{"code":0,"data":[],"msg":"`+strings.Repeat("x", maximumResponseBytes)+`"}`)
				case "redirect":
					http.Redirect(w, r, destination.URL, 307)
				case "missing-code":
					_, _ = io.WriteString(w, `{"data":[]}`)
				case "invalid-token":
					reply(w, map[string]string{"token": "bad\n" + secret})
				case "unsafe-guid":
					reply(w, []Library{{ID: "../" + secret, Directories: []string{"/nas"}}})
				}
			}))
			defer server.Close()
			cfg := connection(server.URL)
			if scenario != "invalid-token" {
				cfg.Token = "old-token"
			}
			c, err := New(cfg)
			require.NoError(t, err)
			defer c.Close()
			_, err = c.TestConnection(context.Background())
			require.Error(t, err)
			for _, part := range strings.Fields(secret) {
				assert.NotContains(t, err.Error(), part)
			}
			assert.NotContains(t, err.Error(), server.URL)
		})
	}
	assert.Zero(t, destinationCalls.Load())
}

func TestCancellationTimeoutAndConcurrentTokenUse(t *testing.T) {
	t.Run("cancellation and waiting callers", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- struct{}{}; <-r.Context().Done() }))
		defer server.Close()
		cfg := connection(server.URL)
		cfg.Token = "mock-token"
		c, err := New(cfg)
		require.NoError(t, err)
		defer c.Close()
		ctx, cancel := context.WithCancel(context.Background())
		finished := make(chan error, 1)
		go func() { _, err := c.TestConnection(ctx); finished <- err }()
		<-entered
		waiter, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer stop()
		_, err = c.TestConnection(waiter)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		cancel()
		select {
		case err := <-finished:
			assert.ErrorIs(t, err, context.Canceled)
		case <-time.After(time.Second):
			t.Fatal("cancellation blocked")
		}
	})
	t.Run("overall timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		defer server.Close()
		cfg := connection(server.URL)
		cfg.TimeoutSeconds = 1
		cfg.Token = "token"
		c, err := New(cfg)
		require.NoError(t, err)
		defer c.Close()
		start := time.Now()
		_, err = c.TestConnection(context.Background())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 2*time.Second)
	})
	t.Run("shared lifecycle", func(t *testing.T) {
		var logins atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v/api/v1/login" {
				logins.Add(1)
				reply(w, map[string]string{"token": "shared"})
				return
			}
			assert.Equal(t, "shared", r.Header.Get("Authorization"))
			reply(w, []Library{})
		}))
		defer server.Close()
		c, err := New(connection(server.URL))
		require.NoError(t, err)
		defer c.Close()
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); _, err := c.TestConnection(context.Background()); assert.NoError(t, err) }()
		}
		wg.Wait()
		assert.EqualValues(t, 1, logins.Load())
	})
}

func TestForceHTTPSNeverSendsPlaintextCredentials(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	cfg := connection(server.URL)
	cfg.ForceHTTPS = true
	c, err := New(cfg)
	require.NoError(t, err)
	defer c.Close()
	_, err = c.TestConnection(context.Background())
	require.Error(t, err)
	assert.Zero(t, calls.Load())
	assert.False(t, c.http.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify)
	assert.Equal(t, uint16(tls.VersionTLS12), c.http.Transport.(*http.Transport).TLSClientConfig.MinVersion)
}

func TestScanExpirationRetriesSameScope(t *testing.T) {
	var scans, logins atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v/api/v1/login":
			logins.Add(1)
			reply(w, map[string]string{"token": "new-token"})
		case "/v/api/v1/mdb/list":
			reply(w, []Library{{ID: "one", Directories: []string{"/nas"}}})
		default:
			var payload struct {
				Directories []string `json:"dir_list"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			assert.Equal(t, []string{"/nas", "/nas/changed"}, payload.Directories)
			if scans.Add(1) == 1 {
				_, _ = io.WriteString(w, `{"code":-2}`)
				return
			}
			assert.Equal(t, "new-token", r.Header.Get("Authorization"))
			reply(w, true)
		}
	}))
	defer server.Close()
	cfg := connection(server.URL)
	cfg.Token = "old-token"
	c, err := New(cfg)
	require.NoError(t, err)
	defer c.Close()
	result := c.Refresh(context.Background(), testOptions(), "/source", []string{"/source/changed"})
	assert.Equal(t, "success", result.Status)
	assert.EqualValues(t, 2, scans.Load())
	assert.EqualValues(t, 1, logins.Load())
}
func TestUnmatchedDirectoryPreventsAllScanMutations(t *testing.T) {
	var scans atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reply(w, []Library{{ID: "one", Directories: []string{"/nas"}}})
			return
		}
		scans.Add(1)
		reply(w, true)
	}))
	defer server.Close()
	cfg := connection(server.URL)
	cfg.Token = "token"
	c, err := New(cfg)
	require.NoError(t, err)
	defer c.Close()
	options := testOptions()
	options.PathMappings = append(options.PathMappings, config.FNOSPathMapping{From: "/source/unknown", To: "/unmatched"})
	result := c.Refresh(context.Background(), options, "/source", []string{"/source/unknown"})
	assert.Equal(t, "failed", result.Status)
	assert.Zero(t, scans.Load())
}
func TestUnknownMissingCleanupContractCannotMutateMedia(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		if r.Method == http.MethodGet {
			reply(w, []Library{{ID: "one", Directories: []string{"/nas"}}})
			return
		}
		reply(w, true)
	}))
	defer server.Close()
	cfg := connection(server.URL)
	cfg.Token = "token"
	c, err := New(cfg)
	require.NoError(t, err)
	defer c.Close()
	options := testOptions()
	options.RemoveMissing = true
	result := c.Refresh(context.Background(), options, "/source", nil)
	assert.Equal(t, "failed", result.Status)
	assert.Equal(t, 1, result.Directories)
	assert.Contains(t, result.Error, "cleanup requires a verified API contract")
	assert.False(t, result.CleanupRequested)
	assert.Equal(t, []string{"/v/api/v1/mdb/list", "/v/api/v1/mdb/scan/one"}, routes)
}
