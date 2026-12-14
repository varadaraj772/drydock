package caddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/caddy"
)

type fakeRoute struct {
	ID       string                `json:"@id"`
	Match    []map[string][]string `json:"match"`
	Handle   []fakeHandler         `json:"handle"`
	Terminal bool                  `json:"terminal"`
}

type fakeHandler struct {
	Handler   string         `json:"handler"`
	Upstreams []fakeUpstream `json:"upstreams"`
}

type fakeUpstream struct {
	Dial string `json:"dial"`
}

type fakeCaddy struct {
	mu               sync.Mutex
	apps             bool
	httpApp          bool
	server           bool
	routes           []fakeRoute
	generation       int
	failPatchOnce    bool
	omitUpstreamETag bool
	requests         []string
	connections      int
}

func (f *fakeCaddy) connState(_ net.Conn, state http.ConnState) {
	if state != http.StateNew {
		return
	}
	f.mu.Lock()
	f.connections++
	f.mu.Unlock()
}

func (f *fakeCaddy) connectionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connections
}

func (f *fakeCaddy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)

	path := r.URL.Path
	switch {
	case path == "/config/" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"apps":{}}`)
		return
	case path == "/config/apps":
		f.handleObject(w, r, &f.apps)
		return
	case path == "/config/apps/http":
		f.handleObject(w, r, &f.httpApp)
		return
	case path == "/config/apps/http/servers/drydock":
		f.handleServer(w, r)
		return
	case path == "/config/apps/http/servers/drydock/routes":
		f.handleRoutes(w, r)
		return
	case strings.HasPrefix(path, "/id/"):
		f.handleID(w, r, strings.TrimPrefix(path, "/id/"))
		return
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeCaddy) handleObject(w http.ResponseWriter, r *http.Request, exists *bool) {
	switch r.Method {
	case http.MethodGet:
		if !*exists {
			http.NotFound(w, r)
			return
		}
		f.writeJSON(w, map[string]any{})
	case http.MethodPost:
		*exists = true
		f.writeJSON(w, map[string]any{})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeCaddy) handleServer(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if !f.server {
			http.NotFound(w, r)
			return
		}
		f.writeJSON(w, map[string]any{"listen": []string{":80", ":443"}, "routes": f.routes})
	case http.MethodPost:
		f.server = true
		f.generation++
		f.writeJSON(w, map[string]any{})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeCaddy) handleRoutes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if !f.server {
			http.NotFound(w, r)
			return
		}
		f.writeJSON(w, f.routes)
	case http.MethodPost:
		var route fakeRoute
		if err := json.NewDecoder(r.Body).Decode(&route); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, existing := range f.routes {
			if existing.ID == route.ID {
				http.Error(w, "duplicate @id", http.StatusBadRequest)
				return
			}
		}
		f.routes = append(f.routes, route)
		f.generation++
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeCaddy) handleID(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	id := parts[0]
	idx := f.routeIndex(id)
	if idx < 0 {
		http.NotFound(w, r)
		return
	}

	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		f.setETag(w)
		f.writeJSON(w, f.routes[idx])
	case len(parts) == 1 && r.Method == http.MethodPatch:
		if !f.ifMatch(r) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var route fakeRoute
		if err := json.NewDecoder(r.Body).Decode(&route); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.routes[idx] = route
		f.generation++
		w.WriteHeader(http.StatusOK)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		f.routes = append(f.routes[:idx], f.routes[idx+1:]...)
		f.generation++
		w.WriteHeader(http.StatusOK)
	case len(parts) == 4 && parts[1] == "handle" && parts[2] == "0" && parts[3] == "upstreams" && r.Method == http.MethodGet:
		if f.omitUpstreamETag {
			f.writeJSON(w, f.routes[idx].Handle[0].Upstreams)
			return
		}
		f.setETag(w)
		f.writeJSON(w, f.routes[idx].Handle[0].Upstreams)
	case len(parts) == 4 && parts[1] == "handle" && parts[2] == "0" && parts[3] == "upstreams" && r.Method == http.MethodPatch:
		if f.failPatchOnce {
			f.failPatchOnce = false
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if !f.ifMatch(r) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var ups []fakeUpstream
		if err := json.NewDecoder(r.Body).Decode(&ups); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.routes[idx].Handle[0].Upstreams = ups
		f.generation++
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeCaddy) routeIndex(id string) int {
	for i, route := range f.routes {
		if route.ID == id {
			return i
		}
	}
	return -1
}

func (f *fakeCaddy) setETag(w http.ResponseWriter) {
	w.Header().Set("Etag", fmt.Sprintf(`"cfg-%d"`, f.generation))
}

func (f *fakeCaddy) ifMatch(r *http.Request) bool {
	return r.Header.Get("If-Match") == fmt.Sprintf(`"cfg-%d"`, f.generation)
}

func (f *fakeCaddy) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeCaddy) snapshot() []fakeRoute {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRoute(nil), f.routes...)
}

func (f *fakeCaddy) requestLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func startFake(t *testing.T) (*fakeCaddy, *caddy.Client) {
	t.Helper()
	dir, err := os.MkdirTemp("", "dd-caddy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeCaddy{}
	srv := &http.Server{Handler: fake, ReadHeaderTimeout: time.Second, ConnState: fake.connState}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return fake, caddy.New(socket, caddy.WithTimeout(time.Second), caddy.WithRetries(4))
}

func TestEnsureRouteCreatesThenPatches(t *testing.T) {
	fake, client := startFake(t)
	ctx := context.Background()

	if err := client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	route := caddy.Route{ProjectID: "prj_abc123", Host: "app.example.com", Upstream: "127.0.0.1:30000"}
	if err := client.EnsureRoute(ctx, route); err != nil {
		t.Fatal(err)
	}

	routes := fake.snapshot()
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
	if routes[0].ID != "drydock_route_prj_abc123" {
		t.Fatalf("@id = %q", routes[0].ID)
	}
	if routes[0].Handle[0].Upstreams[0].Dial != "127.0.0.1:30000" {
		t.Fatalf("dial = %q", routes[0].Handle[0].Upstreams[0].Dial)
	}
	if got := routes[0].Match[0]["host"][0]; got != "app.example.com" {
		t.Fatalf("host = %q", got)
	}

	// Second ensure must update in place, not append a duplicate.
	route.Upstream = "127.0.0.1:30001"
	if err := client.EnsureRoute(ctx, route); err != nil {
		t.Fatal(err)
	}
	routes = fake.snapshot()
	if len(routes) != 1 {
		t.Fatalf("duplicate route appended: %d", len(routes))
	}
	if routes[0].Handle[0].Upstreams[0].Dial != "127.0.0.1:30001" {
		t.Fatalf("dial after update = %q", routes[0].Handle[0].Upstreams[0].Dial)
	}
}

func TestClientReusesUnixConnections(t *testing.T) {
	fake, client := startFake(t)
	ctx := context.Background()

	if err := client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureRoute(ctx, caddy.Route{
		ProjectID: "prj_pool",
		Host:      "pool.example.com",
		Upstream:  "127.0.0.1:30000",
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.SwapUpstream(ctx, "prj_pool", "127.0.0.1:30001"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CurrentUpstream(ctx, "prj_pool"); err != nil {
		t.Fatal(err)
	}
	if connections := fake.connectionCount(); connections != 1 {
		t.Fatalf("Unix connections = %d, want 1 pooled connection", connections)
	}
	client.CloseIdleConnections()
}

func TestSwapUpstreamRetriesOn412(t *testing.T) {
	fake, client := startFake(t)
	ctx := context.Background()

	if err := client.EnsureRoute(ctx, caddy.Route{
		ProjectID: "prj_swap",
		Host:      "swap.example.com",
		Upstream:  "127.0.0.1:30000",
	}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.failPatchOnce = true
	fake.mu.Unlock()

	if err := client.SwapUpstream(ctx, "prj_swap", "127.0.0.1:40000"); err != nil {
		t.Fatalf("swap did not recover from 412: %v", err)
	}
	if got, err := client.CurrentUpstream(ctx, "prj_swap"); err != nil {
		t.Fatal(err)
	} else if got != "127.0.0.1:40000" {
		t.Fatalf("upstream = %q", got)
	}

	var patches int
	for _, req := range fake.requestLog() {
		if strings.HasPrefix(req, "PATCH /id/drydock_route_prj_swap/handle/0/upstreams") {
			patches++
		}
	}
	if patches < 2 {
		t.Fatalf("expected a retried PATCH, saw %d", patches)
	}
}

func TestSwapRefusesWithoutEtag(t *testing.T) {
	fake, client := startFake(t)
	ctx := context.Background()
	if err := client.EnsureRoute(ctx, caddy.Route{
		ProjectID: "prj_noetag",
		Host:      "noetag.example.com",
		Upstream:  "127.0.0.1:30000",
	}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.omitUpstreamETag = true
	fake.mu.Unlock()

	err := client.SwapUpstream(ctx, "prj_noetag", "127.0.0.1:40000")
	if err == nil || !strings.Contains(err.Error(), "Etag") {
		t.Fatalf("error = %v, want missing Etag", err)
	}
	for _, req := range fake.requestLog() {
		if strings.HasPrefix(req, "PATCH /id/") {
			t.Fatalf("unsafe PATCH sent without Etag: %s", req)
		}
	}
}

func TestSwapMissingRoute(t *testing.T) {
	_, client := startFake(t)
	err := client.SwapUpstream(context.Background(), "prj_missing", "127.0.0.1:40000")
	if !errors.Is(err, caddy.ErrRouteNotFound) {
		t.Fatalf("error = %v, want ErrRouteNotFound", err)
	}
}

func TestDeleteRoute(t *testing.T) {
	fake, client := startFake(t)
	ctx := context.Background()
	if err := client.EnsureRoute(ctx, caddy.Route{ProjectID: "prj_del", Host: "del.example.com", Upstream: "127.0.0.1:3000"}); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteRoute(ctx, "prj_del"); err != nil {
		t.Fatal(err)
	}
	if routes := fake.snapshot(); len(routes) != 0 {
		t.Fatalf("route survived delete: %d", len(routes))
	}
	if err := client.DeleteRoute(ctx, "prj_del"); err != nil {
		t.Fatalf("idempotent delete failed: %v", err)
	}
}

func TestUpstreamDialValidation(t *testing.T) {
	_, client := startFake(t)
	ctx := context.Background()
	for _, dial := range []string{"", "no-port", "host:", ":8080"} {
		if err := client.SwapUpstream(ctx, "prj_x", dial); err == nil {
			t.Fatalf("dial %q accepted", dial)
		}
	}
}

func TestProjectIDValidation(t *testing.T) {
	_, client := startFake(t)
	ctx := context.Background()
	for _, id := range []string{"", "../etc", "has space", "a/b"} {
		if err := client.EnsureRoute(ctx, caddy.Route{ProjectID: id, Host: "x.example.com", Upstream: "127.0.0.1:3000"}); err == nil {
			t.Fatalf("project id %q accepted", id)
		}
	}
	if _, err := caddy.RouteID("ok_id-123"); err != nil {
		t.Fatal(err)
	}
}

func TestClientUsesUnixSocketOnly(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.sock")
	client := caddy.New(missing, caddy.WithTimeout(200*time.Millisecond))
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("ping succeeded without a socket")
	}
}
