package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdkclient "github.com/docker/docker/client"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/mcp"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func TestListTemplatesMCPTool(t *testing.T) {
	server, _, _ := newServer(t)
	text, isError := callTool(t, server, "list_templates", map[string]any{})
	if isError {
		t.Fatalf("list_templates failed: %s", text)
	}
	var result struct {
		Templates []struct {
			ID             string            `json:"id"`
			Image          string            `json:"image"`
			Port           int               `json:"port"`
			CapAdd         []string          `json:"cap_add"`
			Volumes        []string          `json:"volumes"`
			RequiredAddons []string          `json:"required_addons"`
			EnvDefaults    map[string]string `json:"env_defaults"`
		} `json:"templates"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode list_templates: %v: %s", err, text)
	}
	if len(result.Templates) != 5 {
		t.Fatalf("templates = %+v, want 5", result.Templates)
	}
	ids := map[string]bool{}
	for _, template := range result.Templates {
		ids[template.ID] = true
		if template.Image == "" || template.Port <= 0 {
			t.Fatalf("incomplete template = %+v", template)
		}
		if template.ID == "uptime-kuma" {
			if len(template.CapAdd) != 3 || !strings.Contains(strings.Join(template.CapAdd, ","), "SETUID") {
				t.Fatalf("uptime-kuma cap_add = %v", template.CapAdd)
			}
			if template.EnvDefaults["TZ"] != "UTC" || template.EnvDefaults["UPTIME_KUMA_PORT"] != "3001" {
				t.Fatalf("uptime-kuma env defaults = %v", template.EnvDefaults)
			}
		}
	}
	for _, id := range []string{"uptime-kuma", "pocketbase", "umami", "vaultwarden", "n8n"} {
		if !ids[id] {
			t.Fatalf("missing template %s in %s", id, text)
		}
	}
}

func TestListTemplatesMCPToolDoesNotOverRedactNonSecrets(t *testing.T) {
	server, database, manager := newServer(t)
	ctx := context.Background()
	project, err := database.CreateProject(ctx, "Bench", "bench", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"TZ":               "UTC",
		"UPTIME_KUMA_PORT": "3001",
		"LIVE_SECRET":      "mcp-live-secret",
	} {
		if err := manager.SetEnv(ctx, project.ID, key, value, false); err != nil {
			t.Fatal(err)
		}
	}
	text, isError := callTool(t, server, "list_templates", map[string]any{})
	if isError {
		t.Fatalf("list_templates failed: %s", text)
	}
	var result struct {
		Templates []struct {
			ID          string            `json:"id"`
			Port        int               `json:"port"`
			EnvDefaults map[string]string `json:"env_defaults"`
		} `json:"templates"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode list_templates: %v: %s", err, text)
	}
	byID := map[string]struct {
		Port        int
		EnvDefaults map[string]string
	}{}
	for _, template := range result.Templates {
		byID[template.ID] = struct {
			Port        int
			EnvDefaults map[string]string
		}{template.Port, template.EnvDefaults}
	}
	if kuma := byID["uptime-kuma"]; kuma.Port != 3001 || kuma.EnvDefaults["TZ"] != "UTC" ||
		kuma.EnvDefaults["UPTIME_KUMA_PORT"] != "3001" {
		t.Fatalf("uptime-kuma over-redacted: %+v", kuma)
	}
	if umami := byID["umami"]; umami.EnvDefaults["APP_SECRET"] != "[REDACTED]" ||
		umami.EnvDefaults["DATABASE_TYPE"] != "postgresql" || umami.EnvDefaults["TZ"] != "UTC" {
		t.Fatalf("umami template = %+v", umami)
	}
	if vault := byID["vaultwarden"]; vault.EnvDefaults["ADMIN_TOKEN"] != "[REDACTED]" ||
		vault.EnvDefaults["SIGNUPS_ALLOWED"] != "false" {
		t.Fatalf("vaultwarden template = %+v", vault)
	}
	if n8n := byID["n8n"]; n8n.EnvDefaults["N8N_ENCRYPTION_KEY"] != "[REDACTED]" ||
		n8n.EnvDefaults["N8N_HOST"] != "localhost" {
		t.Fatalf("n8n template = %+v", n8n)
	}
	if strings.Contains(text, "{{secret:") || strings.Contains(text, "mcp-live-secret") {
		t.Fatalf("list_templates leaked secret placeholder or value: %s", text)
	}
}

func TestListServersMCPToolRedactsSecrets(t *testing.T) {
	server, database, _ := newServer(t)
	seen := time.Date(2026, 12, 20, 8, 30, 0, 0, time.UTC)
	if err := database.CreateServer(context.Background(), &db.Server{
		ID: "srv_edge", Name: "edge-ssh", Mode: db.ServerModeSSH, Host: "10.0.0.9",
		SSHPort: 2222, SSHUser: "root", SSHKeyEnc: []byte("MCP-SECRET-SSH-KEY"),
		Status: db.ServerStatusOnline, LastSeenAt: seen,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateServer(context.Background(), &db.Server{
		ID: "srv_agent", Name: "edge-agent", Mode: db.ServerModeAgent,
		AgentTokenHash: []byte("MCP-SECRET-TOKEN-HASH"), Status: db.ServerStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	text, isError := callTool(t, server, "list_servers", map[string]any{})
	if isError {
		t.Fatalf("list_servers failed: %s", text)
	}
	for _, secret := range []string{"MCP-SECRET-SSH-KEY", "MCP-SECRET-TOKEN-HASH", "SSHKeyEnc", "AgentTokenHash"} {
		if strings.Contains(text, secret) {
			t.Fatalf("list_servers leaked %q: %s", secret, text)
		}
	}
	var result struct {
		Servers []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Mode       string `json:"mode"`
			Status     string `json:"status"`
			LastSeenAt string `json:"last_seen_at"`
		} `json:"servers"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode list_servers: %v: %s", err, text)
	}
	if len(result.Servers) != 3 {
		t.Fatalf("servers = %+v, want local plus two remote", result.Servers)
	}
	foundLocal, foundSSH := false, false
	for _, srv := range result.Servers {
		if srv.ID == "local" && srv.Mode == db.ServerModeLocal && srv.Status == db.ServerStatusOnline {
			foundLocal = true
		}
		if srv.Name == "edge-ssh" {
			foundSSH = true
			if srv.Mode != db.ServerModeSSH || srv.Status != db.ServerStatusOnline ||
				!strings.HasPrefix(srv.LastSeenAt, "2026-12-20T08:30:00") {
				t.Fatalf("edge-ssh server summary = %+v", srv)
			}
		}
	}
	if !foundLocal || !foundSSH {
		t.Fatalf("missing expected server summaries: %+v", result.Servers)
	}
}

func TestPrunePreviewIsReadOnlyDryRun(t *testing.T) {
	var mu sync.Mutex
	var nonGet []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			nonGet = append(nonGet, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/images/json"):
			_, _ = io.WriteString(w, `[{"Id":"sha256:old","RepoTags":[],"RepoDigests":[],"Size":1234}]`)
		case strings.Contains(r.URL.Path, "/containers/json"):
			_, _ = io.WriteString(w, `[]`)
		case strings.Contains(r.URL.Path, "/system/df"):
			_, _ = io.WriteString(w, `{"LayersSize":0,"Images":[],"Containers":[],"Volumes":[],"BuildCache":[{"ID":"cache1","InUse":false,"Size":321}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	sdk, err := sdkclient.NewClientWithOpts(
		sdkclient.WithHost(server.URL), sdkclient.WithVersion("1.45"),
		sdkclient.WithHTTPClient(server.Client()),
	)
	if err != nil {
		t.Fatal(err)
	}
	dockerClient := docker.NewWithClient(sdk)

	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	mcpServer := mcp.New(mcp.Deps{
		DB: database, Docker: dockerClient, Secrets: secretManager,
		Config: config.Config{}, Version: "test",
	})
	text, isError := callTool(t, mcpServer, "prune_preview", map[string]any{
		"include_build_cache": true, "dry_run": false,
	})
	if isError {
		t.Fatalf("prune_preview failed: %s", text)
	}
	var report struct {
		DryRun                     bool   `json:"dry_run"`
		IncludeBuildCache          bool   `json:"include_build_cache"`
		DanglingImages             int    `json:"dangling_images"`
		ImagesRemoved              int    `json:"images_removed"`
		ReclaimableBytes           int64  `json:"reclaimable_bytes"`
		ReclaimedBytes             int64  `json:"reclaimed_bytes"`
		BuildCacheReclaimableBytes int64  `json:"build_cache_reclaimable_bytes"`
		Message                    string `json:"message"`
	}
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("decode report: %v: %s", err, text)
	}
	if !report.DryRun || !report.IncludeBuildCache || report.DanglingImages != 1 ||
		report.ImagesRemoved != 0 || report.ReclaimableBytes != 1234+321 ||
		report.ReclaimedBytes != 0 || report.BuildCacheReclaimableBytes != 321 {
		t.Fatalf("unexpected prune_preview report: %+v", report)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(nonGet) != 0 {
		t.Fatalf("prune_preview issued mutating Docker requests: %v", nonGet)
	}
}
