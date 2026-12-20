// Package caddy manages reverse proxy routes through Caddy's Admin API.
//
// The client deliberately has no TCP transport: every request is dialled over
// the restricted Unix socket shared with the Caddy process. Caddy's TCP admin
// endpoint is never used and should stay disabled.
package caddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultSocketPath is the admin API socket created by the installer.
	DefaultSocketPath = "/run/caddy/admin.sock"
	// DefaultServerName is the HTTP server Caddy exposes on :80/:443.
	DefaultServerName = "drydock"
	// routePrefix is the deterministic @id prefix for project routes.
	routePrefix = "drydock_route_"
)

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ErrRouteNotFound means no Caddy route exists for the project.
var ErrRouteNotFound = errors.New("caddy: route not found")

// APIError describes a non-2xx Admin API response.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 300 {
		body = body[:300] + "..."
	}
	return fmt.Sprintf("caddy: %s %s returned %d: %s", e.Method, e.Path, e.Status, body)
}

// Client talks to the Caddy Admin API over a Unix socket.
type Client struct {
	http   *http.Client
	socket string
	server string
	retry  int
}

// Option customises a Client.
type Option func(*Client)

// WithServer selects the Caddy HTTP server name. Defaults to "drydock".
func WithServer(name string) Option {
	return func(c *Client) {
		if name != "" {
			c.server = name
		}
	}
}

// WithTimeout sets the per-request timeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.http.Timeout = d
		}
	}
}

// WithRetries sets how many optimistic-concurrency retries are attempted.
func WithRetries(n int) Option {
	return func(c *Client) {
		if n > 0 {
			c.retry = n
		}
	}
}

// New creates a client. The socket path is the only way to reach Caddy.
func New(socket string, opts ...Option) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		MaxConnsPerHost:       8,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
	}
	httpClient := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	c := NewWithHTTPClient(httpClient, opts...)
	c.socket = socket
	return c
}

// NewWithHTTPClient creates a client using an existing HTTP client, such as
// an SSH or agent tunnel transport. The client still targets the Caddy Admin
// API paths and never opens a TCP listener or admin port.
func NewWithHTTPClient(httpClient *http.Client, opts ...Option) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	c := &Client{
		http:   httpClient,
		server: DefaultServerName,
		retry:  8,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// HTTPClient returns the underlying HTTP client used for Admin API requests.
func (c *Client) HTTPClient() *http.Client {
	if c == nil {
		return nil
	}
	return c.http
}

// SocketPath reports the admin socket in use.
func (c *Client) SocketPath() string { return c.socket }

// CloseIdleConnections releases pooled Unix socket connections during shutdown.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// RouteID returns the deterministic Caddy @id for a project.
func RouteID(projectID string) (string, error) {
	if !namePattern.MatchString(projectID) {
		return "", fmt.Errorf("caddy: invalid project id %q", projectID)
	}
	return routePrefix + projectID, nil
}

// Route describes a reverse proxy entry.
type Route struct {
	ProjectID string
	Host      string
	// Upstream is a dial address such as 127.0.0.1:49152.
	Upstream string
}

type upstream struct {
	Dial string `json:"dial"`
}

type reverseProxy struct {
	Handler   string     `json:"handler"`
	Upstreams []upstream `json:"upstreams"`
}

type routeDoc struct {
	ID       string                `json:"@id"`
	Match    []map[string][]string `json:"match,omitempty"`
	Handle   []reverseProxy        `json:"handle"`
	Terminal bool                  `json:"terminal,omitempty"`
}

type serverDoc struct {
	Listen []string `json:"listen"`
	Routes []any    `json:"routes"`
}

// Ping verifies the admin API is reachable.
func (c *Client) Ping(ctx context.Context) error {
	status, _, _, err := c.do(ctx, http.MethodGet, "/config/", nil, "")
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &APIError{Method: http.MethodGet, Path: "/config/", Status: status}
	}
	return nil
}

// EnsureServer creates the Drydock HTTP server if it is absent. Existing
// configuration is left untouched.
func (c *Client) EnsureServer(ctx context.Context) error {
	if err := c.validateServer(); err != nil {
		return err
	}
	path := "/config/apps/http/servers/" + c.server
	status, _, _, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status != http.StatusNotFound {
		return &APIError{Method: http.MethodGet, Path: path, Status: status}
	}

	for _, parent := range []string{"/config/apps", "/config/apps/http"} {
		if err := c.ensureObject(ctx, parent); err != nil {
			return err
		}
	}
	body, err := json.Marshal(serverDoc{
		Listen: []string{":80", ":443"},
		Routes: []any{},
	})
	if err != nil {
		return err
	}
	status, _, _, err = c.do(ctx, http.MethodPost, path, body, "")
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return &APIError{Method: http.MethodPost, Path: path, Status: status}
	}
	return nil
}

func (c *Client) ensureObject(ctx context.Context, path string) error {
	status, _, _, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		status, _, _, err = c.do(ctx, http.MethodPost, path, []byte(`{}`), "")
		if err != nil {
			return err
		}
		if status != http.StatusOK && status != http.StatusCreated {
			return &APIError{Method: http.MethodPost, Path: path, Status: status}
		}
		return nil
	default:
		return &APIError{Method: http.MethodGet, Path: path, Status: status}
	}
}

// EnsureRoute idempotently creates or updates a route. New routes are appended
// with POST; existing routes are replaced with an If-Match PATCH.
func (c *Client) EnsureRoute(ctx context.Context, r Route) error {
	id, err := RouteID(r.ProjectID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(r.Host) == "" {
		return errors.New("caddy: route host is required")
	}
	if err := validateDial(r.Upstream); err != nil {
		return err
	}
	if err := c.EnsureServer(ctx); err != nil {
		return err
	}

	doc, err := routeJSON(id, r)
	if err != nil {
		return err
	}

	idPath := "/id/" + id
	status, _, _, err := c.do(ctx, http.MethodGet, idPath, nil, "")
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return c.patchWithRetry(ctx, idPath, doc)
	case http.StatusNotFound:
		// fall through to append
	default:
		return &APIError{Method: http.MethodGet, Path: idPath, Status: status}
	}

	routesPath := "/config/apps/http/servers/" + c.server + "/routes"
	if err := c.ensureArray(ctx, routesPath); err != nil {
		return err
	}
	status, body, _, err := c.do(ctx, http.MethodPost, routesPath, doc, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusCreated || status == http.StatusNoContent {
		return nil
	}
	// A concurrent creator may have won the race for the same @id.
	if status == http.StatusBadRequest || status == http.StatusConflict {
		status2, _, _, err2 := c.do(ctx, http.MethodGet, idPath, nil, "")
		if err2 == nil && status2 == http.StatusOK {
			return nil
		}
	}
	return &APIError{Method: http.MethodPost, Path: routesPath, Status: status, Body: string(body)}
}

func (c *Client) ensureArray(ctx context.Context, path string) error {
	status, body, _, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		var arr []json.RawMessage
		if err := json.Unmarshal(body, &arr); err != nil {
			return fmt.Errorf("caddy: %s is not an array: %w", path, err)
		}
		return nil
	case http.StatusNotFound:
		status, _, _, err = c.do(ctx, http.MethodPost, path, []byte(`[]`), "")
		if err != nil {
			return err
		}
		if status != http.StatusOK && status != http.StatusCreated {
			return &APIError{Method: http.MethodPost, Path: path, Status: status}
		}
		return nil
	default:
		return &APIError{Method: http.MethodGet, Path: path, Status: status}
	}
}

// SwapUpstream atomically repoints a route's first reverse_proxy handler.
// It reads the current ETag, then PATCHes with If-Match, retrying on 412.
func (c *Client) SwapUpstream(ctx context.Context, projectID, dial string) error {
	id, err := RouteID(projectID)
	if err != nil {
		return err
	}
	if err := validateDial(dial); err != nil {
		return err
	}
	path := "/id/" + id + "/handle/0/upstreams"
	payload, err := json.Marshal([]upstream{{Dial: dial}})
	if err != nil {
		return err
	}

	var lastStatus int
	for attempt := 0; attempt < c.retry; attempt++ {
		status, _, header, err := c.do(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return err
		}
		if status == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ErrRouteNotFound, projectID)
		}
		if status != http.StatusOK {
			return &APIError{Method: http.MethodGet, Path: path, Status: status}
		}
		etag := header.Get("Etag")
		if etag == "" {
			return errors.New("caddy: upstreams response is missing Etag; refusing unsafe PATCH")
		}
		status, body, _, err := c.do(ctx, http.MethodPatch, path, payload, etag)
		if err != nil {
			return err
		}
		switch status {
		case http.StatusOK, http.StatusNoContent:
			return nil
		case http.StatusPreconditionFailed:
			lastStatus = status
			if err := sleepContext(ctx, backoff(attempt)); err != nil {
				return err
			}
			continue
		default:
			return &APIError{Method: http.MethodPatch, Path: path, Status: status, Body: string(body)}
		}
	}
	return fmt.Errorf("caddy: upstream swap for %s kept losing the ETag race (last status %d)", projectID, lastStatus)
}

// CurrentUpstream returns the first dial address configured for a project.
func (c *Client) CurrentUpstream(ctx context.Context, projectID string) (string, error) {
	id, err := RouteID(projectID)
	if err != nil {
		return "", err
	}
	path := "/id/" + id + "/handle/0/upstreams"
	status, body, _, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return "", err
	}
	if status == http.StatusNotFound {
		return "", fmt.Errorf("%w: %s", ErrRouteNotFound, projectID)
	}
	if status != http.StatusOK {
		return "", &APIError{Method: http.MethodGet, Path: path, Status: status}
	}
	var ups []upstream
	if err := json.Unmarshal(body, &ups); err != nil {
		return "", fmt.Errorf("caddy: decode upstreams: %w", err)
	}
	if len(ups) == 0 || ups[0].Dial == "" {
		return "", fmt.Errorf("%w: %s has no upstream", ErrRouteNotFound, projectID)
	}
	return ups[0].Dial, nil
}

// DeleteRoute removes a project route. A missing route is not an error.
func (c *Client) DeleteRoute(ctx context.Context, projectID string) error {
	id, err := RouteID(projectID)
	if err != nil {
		return err
	}
	path := "/id/" + id
	status, _, _, err := c.do(ctx, http.MethodDelete, path, nil, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	return &APIError{Method: http.MethodDelete, Path: path, Status: status}
}

func (c *Client) patchWithRetry(ctx context.Context, path string, payload []byte) error {
	var lastStatus int
	for attempt := 0; attempt < c.retry; attempt++ {
		status, _, header, err := c.do(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return &APIError{Method: http.MethodGet, Path: path, Status: status}
		}
		etag := header.Get("Etag")
		if etag == "" {
			return errors.New("caddy: config response is missing Etag; refusing unsafe PATCH")
		}
		status, body, _, err := c.do(ctx, http.MethodPatch, path, payload, etag)
		if err != nil {
			return err
		}
		switch status {
		case http.StatusOK, http.StatusNoContent:
			return nil
		case http.StatusPreconditionFailed:
			lastStatus = status
			if err := sleepContext(ctx, backoff(attempt)); err != nil {
				return err
			}
			continue
		default:
			return &APIError{Method: http.MethodPatch, Path: path, Status: status, Body: string(body)}
		}
	}
	return fmt.Errorf("caddy: PATCH %s kept losing the ETag race (last status %d)", path, lastStatus)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, ifMatch string) (int, []byte, http.Header, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://caddy"+path, rdr)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("caddy: build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("caddy: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	const maxBody = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return resp.StatusCode, nil, resp.Header, fmt.Errorf("caddy: read response: %w", err)
	}
	return resp.StatusCode, data, resp.Header, nil
}

func (c *Client) validateServer() error {
	if !namePattern.MatchString(c.server) {
		return fmt.Errorf("caddy: invalid server name %q", c.server)
	}
	return nil
}

func routeJSON(id string, r Route) ([]byte, error) {
	doc := routeDoc{
		ID:       id,
		Match:    []map[string][]string{{"host": {r.Host}}},
		Handle:   []reverseProxy{{Handler: "reverse_proxy", Upstreams: []upstream{{Dial: r.Upstream}}}},
		Terminal: true,
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("caddy: encode route: %w", err)
	}
	return b, nil
}

func validateDial(dial string) error {
	host, port, err := net.SplitHostPort(dial)
	if err != nil {
		return fmt.Errorf("caddy: invalid upstream dial %q: %w", dial, err)
	}
	if host == "" || port == "" {
		return fmt.Errorf("caddy: upstream dial %q needs host and port", dial)
	}
	return nil
}

func backoff(attempt int) time.Duration {
	d := 20 * time.Millisecond << attempt
	if d > 250*time.Millisecond || d <= 0 {
		d = 250 * time.Millisecond
	}
	return d
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
