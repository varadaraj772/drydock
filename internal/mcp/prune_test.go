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

	sdkclient "github.com/docker/docker/client"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/mcp"
	"github.com/varadaraj772/drydock/internal/secrets"
)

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
