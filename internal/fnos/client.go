// Package fnos implements the publicly described fnOS media HTTP API.
// See docs/FNOS_REFRESH.md for protocol sources and compatibility limits.
package fnos

import (
	"bytes"
	"context"
	"crypto/md5" // Required by fnOS authx wire protocol; not used for local authentication.
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/urlpolicy"
)

const maximumResponseBytes = 2 << 20
const maximumDirectories = 4096

type Client struct {
	cfg     config.FNOSConfig
	base    string
	http    *http.Client
	gate    chan struct{} // Context-aware serialization also protects the token lifecycle.
	token   string
	timeout time.Duration
}

type Library struct {
	ID          string   `json:"guid"`
	Name        string   `json:"name"`
	Directories []string `json:"dir_list"`
}

// Result contains only locally generated status, counts and sanitized diagnostics.
// A successful scan means the upstream accepted the request, not that its async scan finished.
type Result struct {
	Status           string `json:"status"`
	Libraries        int    `json:"libraries"`
	Directories      int    `json:"directories"`
	CleanupRequested bool   `json:"cleanup_requested,omitempty"`
	Error            string `json:"error,omitempty"`
}

type operation struct{ renewed bool }
type apiError struct{ status, code int }

func (e *apiError) Error() string {
	if e.status != 0 {
		return fmt.Sprintf("fnos HTTP status %d", e.status)
	}
	return fmt.Sprintf("fnos API code %d", e.code)
}
func expired(err error) bool {
	var e *apiError
	return errors.As(err, &e) && (e.status == http.StatusUnauthorized || (e.status == 0 && e.code == -2))
}

func New(cfg config.FNOSConfig) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, nil
	}
	u, err := urlpolicy.ParseHTTP(cfg.Endpoint, false)
	if err != nil {
		return nil, errors.New("fnos endpoint is invalid")
	}
	if cfg.ForceHTTPS {
		u.Scheme = "https"
	}
	// A dedicated transport avoids mutating shared TLS state. Redirects are never
	// followed: neither credentials nor authx may be forwarded to another origin.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.InsecureSkipVerify} // Explicit operator opt-in only.
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 64 << 10
	transport.IdleConnTimeout = 30 * time.Second
	seconds := cfg.TimeoutSeconds
	if seconds == 0 {
		seconds = 30
	}
	timeout := time.Duration(seconds) * time.Second
	cfg.Refresh = cfg.Refresh.Clone()
	return &Client{cfg: cfg, base: strings.TrimRight(u.String(), "/"), http: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, gate: make(chan struct{}, 1), token: cfg.Token, timeout: timeout}, nil
}

func (c *Client) begin(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	select {
	case c.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-c.gate
			cancel()
			return nil, nil, err
		}
		return ctx, func() { <-c.gate; cancel() }, nil
	case <-ctx.Done():
		cancel()
		return nil, nil, ctx.Err()
	}
}

// TestConnection logs in if necessary and verifies administrator library access.
// It deliberately returns a count rather than upstream names or metadata.
func (c *Client) TestConnection(ctx context.Context) (int, error) {
	if c == nil {
		return 0, errors.New("fnos service is disabled")
	}
	ctx, done, err := c.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	libraries, err := c.libraries(ctx, &operation{})
	return len(libraries), err
}

func (c *Client) libraries(ctx context.Context, op *operation) ([]Library, error) {
	data, err := c.authenticated(ctx, op, http.MethodGet, "/v/api/v1/mdb/list", nil)
	if err != nil {
		return nil, err
	}
	var libraries []Library
	if err := json.Unmarshal(data, &libraries); err != nil || libraries == nil || len(libraries) > 1024 {
		return nil, errors.New("fnos invalid library list")
	}
	for _, library := range libraries {
		if library.ID == "" || (config.FNOSRefreshConfig{LibraryID: library.ID}).Validate() != nil || len(library.Directories) > maximumDirectories {
			return nil, errors.New("fnos invalid library metadata")
		}
		for _, directory := range library.Directories {
			if !config.FNOSPathValid(directory) {
				return nil, errors.New("fnos invalid library directory")
			}
		}
	}
	return libraries, nil
}

func (c *Client) authenticated(ctx context.Context, op *operation, method, route string, payload any) (json.RawMessage, error) {
	if c.token == "" {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
	}
	data, err := c.request(ctx, method, route, payload, c.token)
	if !expired(err) {
		return data, err
	}
	c.token = ""
	if op.renewed {
		return nil, errors.New("fnos authentication expired after one renewal")
	}
	op.renewed = true
	if err := c.login(ctx); err != nil {
		return nil, err
	}
	data, err = c.request(ctx, method, route, payload, c.token)
	if expired(err) {
		c.token = ""
		return nil, errors.New("fnos authentication expired after one renewal")
	}
	return data, err
}

func (c *Client) login(ctx context.Context) error {
	if c.cfg.Username == "" || c.cfg.Password == "" {
		return errors.New("fnos token expired; username and password are required for renewal")
	}
	data, err := c.request(ctx, http.MethodPost, "/v/api/v1/login", map[string]string{"username": c.cfg.Username, "password": c.cfg.Password, "app_name": "trimemedia-web"}, "")
	if err != nil {
		return err
	}
	var value struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &value) != nil || value.Token == "" || len(value.Token) > 8192 || strings.ContainsFunc(value.Token, unicode.IsControl) {
		return errors.New("fnos invalid login response")
	}
	c.token = value.Token
	return nil
}

func digest(data []byte) string { sum := md5.Sum(data); return hex.EncodeToString(sum[:]) }
func (c *Client) request(ctx context.Context, method, route string, payload any, token string) (json.RawMessage, error) {
	var body []byte
	var err error
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, errors.New("fnos invalid request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+route, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("fnos invalid request")
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	if c.cfg.SigningSecret != "" {
		random, err := rand.Int(rand.Reader, big.NewInt(900000))
		if err != nil {
			return nil, errors.New("fnos nonce generation failed")
		}
		nonce, stamp := strconv.FormatInt(random.Int64()+100000, 10), strconv.FormatInt(time.Now().UnixMilli(), 10)
		sign := digest([]byte(strings.Join([]string{c.cfg.SigningSecret, route, nonce, stamp, digest(body), c.cfg.APIKey}, "_")))
		req.Header.Set("authx", "nonce="+nonce+"&timestamp="+stamp+"&sign="+sign)
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return nil, errors.New("fnos request timed out")
		}
		// Never wrap net/url, TLS or upstream errors: they may contain the endpoint or credentials.
		return nil, errors.New("fnos connection failed (check address and TLS certificate)")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &apiError{status: response.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("fnos response read failed")
	}
	if len(data) > maximumResponseBytes {
		return nil, errors.New("fnos response exceeds 2 MiB limit")
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.Code == nil {
		return nil, errors.New("fnos invalid JSON response")
	}
	if *envelope.Code != 0 {
		return nil, &apiError{code: *envelope.Code}
	}
	return envelope.Data, nil
}

// Close releases idle transport connections; requests remain governed by context.
func (c *Client) Close() {
	if c != nil {
		c.http.CloseIdleConnections()
	}
}
