package main

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func cliMockS3(t *testing.T) (*httptest.Server, map[string][]byte, *sync.Mutex, *[]string) {
	t.Helper()
	var mu sync.Mutex
	objects := map[string][]byte{}
	var mutations []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			objects[key] = data
			mutations = append(mutations, "PUT "+key)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			if r.URL.Query().Get("list-type") == "2" {
				prefix := r.URL.Query().Get("prefix")
				type entry struct {
					Key          string `xml:"Key"`
					LastModified string `xml:"LastModified"`
					Size         int    `xml:"Size"`
				}
				var result struct {
					XMLName  xml.Name `xml:"ListBucketResult"`
					Contents []entry  `xml:"Contents"`
				}
				keys := make([]string, 0, len(objects))
				for k := range objects {
					if strings.HasPrefix(k, prefix) {
						keys = append(keys, k)
					}
				}
				sort.Strings(keys)
				for _, k := range keys {
					result.Contents = append(result.Contents, entry{Key: k, LastModified: "2026-12-16T08:00:00Z", Size: len(objects[k])})
				}
				w.Header().Set("Content-Type", "application/xml")
				_ = xml.NewEncoder(w).Encode(result)
				return
			}
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
				return
			}
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	return server, objects, &mu, &mutations
}

func TestBackupTestS3AndPullCLI(t *testing.T) {
	s3Server, _, _, _ := cliMockS3(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, make([]byte, crypto.KeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cipher, err := crypto.NewCipher(make([]byte, crypto.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	cfg := config.Config{
		DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath,
		BackupDir: filepath.Join(dir, "backups"), BackupRetention: 5, BackupInterval: "24h",
		S3Enabled: true, S3Endpoint: s3Server.URL, S3Region: "us-east-1",
		S3Bucket: "bucket", S3Prefix: "drydock/", S3Retention: 5,
		S3AccessKey: "AKTEST", S3SecretKey: "secret",
	}
	manager := backup.New(database, nil, cfg, nil)
	manager.SetSecrets(secretManager)
	result, err := manager.RunScheduled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Run.UploadStatus != backup.UploadStatusSuccess {
		t.Fatalf("upload status = %q error = %q", result.Run.UploadStatus, result.Run.UploadError)
	}
	// Close before CLI opens its own connection.
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	if err := backupTestS3Cmd(cfg, []string{"--db", dbPath}); err != nil {
		t.Fatalf("backup test-s3: %v", err)
	}
	out := filepath.Join(t.TempDir(), "pulled.db")
	if err := backupPullCmd(cfg, []string{"latest", "--out", out}); err != nil {
		t.Fatalf("backup pull latest: %v", err)
	}
	if err := db.ValidateBackup(ctx, out); err != nil {
		t.Fatalf("pulled snapshot invalid: %v", err)
	}
	if err := backupPullCmd(cfg, []string{result.Run.RemoteKey, "--out", filepath.Join(t.TempDir(), "explicit.db")}); err != nil {
		t.Fatalf("backup pull explicit: %v", err)
	}
	if err := backupPullCmd(cfg, []string{"missing.db"}); err == nil {
		t.Fatal("backup pull missing object succeeded")
	}
}

func TestPruneCommandDryRun(t *testing.T) {
	var mu sync.Mutex
	var mutations []string
	imageExists := true
	dockerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "_ping") {
			w.Header().Set("API-Version", "1.45")
			w.Header().Set("Docker-Experimental", "false")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "OK")
			return
		}
		if r.Method != http.MethodGet {
			mu.Lock()
			mutations = append(mutations, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/images/"):
			mu.Lock()
			imageExists = false
			mu.Unlock()
			_, _ = io.WriteString(w, `[{"Untagged":"app:latest"}]`)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/build/prune"):
			_, _ = io.WriteString(w, `{"CachesDeleted":["cache1"],"SpaceReclaimed":321}`)
		case strings.Contains(r.URL.Path, "/system/df"):
			_, _ = io.WriteString(w, `{"LayersSize":999,"Images":[],"Containers":[],"Volumes":[{"Name":"persistent_data"}],"BuildCache":[{"ID":"cache1","InUse":false,"Size":321}]}`)
		case strings.Contains(r.URL.Path, "/images/json"):
			mu.Lock()
			exists := imageExists
			mu.Unlock()
			if exists {
				_, _ = io.WriteString(w, `[{"Id":"sha256:old","RepoTags":[],"RepoDigests":[],"Size":999}]`)
			} else {
				_, _ = io.WriteString(w, `[]`)
			}
		case strings.Contains(r.URL.Path, "/containers/json"):
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dockerServer.Close()
	t.Setenv("DOCKER_HOST", dockerServer.URL)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pruneCmd(config.Config{DataDir: dir, DBPath: dbPath}, []string{"--dry-run", "--include-build-cache"}); err != nil {
		t.Fatalf("prune --dry-run: %v", err)
	}
	mu.Lock()
	if len(mutations) != 0 {
		t.Fatalf("prune --dry-run sent mutating Docker requests: %v", mutations)
	}
	mu.Unlock()

	if err := pruneCmd(config.Config{DataDir: dir, DBPath: dbPath}, []string{"--include-build-cache"}); err != nil {
		t.Fatalf("prune: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	sawImageDelete := false
	sawCachePrune := false
	for _, request := range mutations {
		if strings.Contains(strings.ToLower(request), "volume") {
			t.Fatalf("prune touched persistent volumes: %v", mutations)
		}
		if strings.HasPrefix(request, "DELETE ") && strings.Contains(request, "/images/") {
			sawImageDelete = true
		}
		if strings.HasPrefix(request, "POST ") && strings.Contains(request, "/build/prune") {
			sawCachePrune = true
		}
	}
	if !sawImageDelete || !sawCachePrune {
		t.Fatalf("prune mutations = %v, want image delete and build cache prune", mutations)
	}
}
