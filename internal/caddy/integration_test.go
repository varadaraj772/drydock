//go:build integration

package caddy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/caddy"
)

// TestRealCaddy runs against a live Caddy Admin API on a Unix socket.
// Provide DRYDOCK_TEST_CADDY_SOCKET to enable it.
func TestRealCaddy(t *testing.T) {
	socket := os.Getenv("DRYDOCK_TEST_CADDY_SOCKET")
	if socket == "" {
		t.Skip("DRYDOCK_TEST_CADDY_SOCKET not set")
	}
	client := caddy.New(socket, caddy.WithTimeout(3*time.Second), caddy.WithRetries(8))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}

	projectID := fmt.Sprintf("prj_it_%d", time.Now().UnixNano())
	route := caddy.Route{ProjectID: projectID, Host: "drydock-it.example.com", Upstream: "127.0.0.1:19090"}
	if err := client.EnsureRoute(ctx, route); err != nil {
		t.Fatalf("create route: %v", err)
	}
	t.Cleanup(func() { _ = client.DeleteRoute(context.Background(), projectID) })

	if got, err := client.CurrentUpstream(ctx, projectID); err != nil || got != "127.0.0.1:19090" {
		t.Fatalf("current upstream = %q, err = %v", got, err)
	}

	// Idempotent update must not duplicate the route and must survive Etag
	// concurrency checks.
	route.Upstream = "127.0.0.1:19091"
	if err := client.EnsureRoute(ctx, route); err != nil {
		t.Fatalf("update route: %v", err)
	}
	if err := client.SwapUpstream(ctx, projectID, "127.0.0.1:19092"); err != nil {
		t.Fatalf("swap upstream: %v", err)
	}
	if got, err := client.CurrentUpstream(ctx, projectID); err != nil || got != "127.0.0.1:19092" {
		t.Fatalf("upstream after swap = %q, err = %v", got, err)
	}

	raw := fetchConfig(t, socket, "/config/apps/http/servers/drydock/routes")
	var routes []map[string]any
	if err := json.Unmarshal(raw, &routes); err != nil {
		t.Fatalf("decode routes: %v", err)
	}
	wantID := "drydock_route_" + projectID
	found := 0
	for _, r := range routes {
		if r["@id"] == wantID {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("route %s appears %d times: %s", wantID, found, raw)
	}

	if err := client.DeleteRoute(ctx, projectID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := client.DeleteRoute(ctx, projectID); err != nil {
		t.Fatalf("idempotent delete: %v", err)
	}
}

func fetchConfig(t *testing.T, socket, path string) []byte {
	t.Helper()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodGet, "http://caddy"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", path, resp.StatusCode)
	}
	return mustReadAll(t, resp.Body)
}

func mustReadAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
