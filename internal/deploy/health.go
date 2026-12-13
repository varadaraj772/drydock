package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Prober checks whether a candidate accepts traffic on its loopback port.
type Prober interface {
	Probe(ctx context.Context, port int) error
}

// DefaultProber builds the production HTTP or TCP probe.
func DefaultProber(mode HealthMode, path string) Prober {
	if mode == HealthTCP {
		return TCPProber{Timeout: 2 * time.Second}
	}
	return &HTTPProber{
		Path:   path,
		Client: &http.Client{Timeout: 2 * time.Second},
	}
}

// HTTPProber expects exactly HTTP 200 from the health path.
type HTTPProber struct {
	Path   string
	Client *http.Client
}

// Probe implements Prober.
func (p *HTTPProber) Probe(ctx context.Context, port int) error {
	if port <= 0 {
		return errors.New("invalid candidate port")
	}
	path := p.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "drydock-healthcheck/1")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned %d", resp.StatusCode)
	}
	return nil
}

// TCPProber succeeds when the candidate port accepts a connection.
type TCPProber struct {
	Timeout time.Duration
}

// Probe implements Prober.
func (p TCPProber) Probe(ctx context.Context, port int) error {
	if port <= 0 {
		return errors.New("invalid candidate port")
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	return conn.Close()
}
