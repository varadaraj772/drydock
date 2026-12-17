package api_test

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

	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func mockS3Endpoint(t *testing.T) (*httptest.Server, *bool) {
	t.Helper()
	var mu sync.Mutex
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		failNow := fail
		mu.Unlock()
		if failNow {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>bad credentials</Message></Error>`)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>missing sigv4</Message></Error>`)
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	return server, &fail
}

func TestBackupS3ConfigMaskingPreservationAndTestEndpoint(t *testing.T) {
	s3Server, failS3 := mockS3Endpoint(t)
	dir := t.TempDir()
	var manager *backup.Manager
	env := newEnv(t, func(database *db.DB, _ *secrets.Manager, opts *api.Options) {
		manager = backup.New(database, nil, config.Config{
			DataDir: dir, BackupDir: filepath.Join(dir, "backups"),
		}, nil)
		opts.Backups = manager
	})

	rec := env.request(t, http.MethodPut, "/api/backups/config", map[string]any{
		"backup_enabled": true, "backup_interval": "24h",
		"backup_dir": filepath.Join(dir, "backups"), "backup_retention_count": 5,
		"backup_include_services": true,
		"s3_enabled":              true, "s3_endpoint": s3Server.URL,
		"s3_region": "us-east-1", "s3_bucket": "bucket", "s3_prefix": "drydock/",
		"s3_retention_count": 14, "s3_force_path_style": false,
		"s3_access_key": "AKIAPLAINTEXT", "s3_secret_key": "plaintext-secret-key",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put s3 config = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "AKIAPLAINTEXT") || strings.Contains(body, "plaintext-secret-key") {
		t.Fatalf("PUT response leaked S3 credentials: %s", body)
	}
	if !strings.Contains(body, `"s3_access_key_configured":true`) ||
		!strings.Contains(body, `"s3_secret_key_configured":true`) ||
		!strings.Contains(body, backup.MaskedSecret) {
		t.Fatalf("PUT response did not mask credentials: %s", body)
	}

	rec = env.request(t, http.MethodGet, "/api/backups/config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get s3 config = %d %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "AKIAPLAINTEXT") ||
		strings.Contains(body, "plaintext-secret-key") || !strings.Contains(body, `"s3_bucket":"bucket"`) {
		t.Fatalf("GET config leaked or lost fields: %s", body)
	}
	first, err := env.db.GetBackupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.S3AccessKeyEnc) == 0 || len(first.S3SecretKeyEnc) == 0 ||
		strings.Contains(string(first.S3AccessKeyEnc), "AKIAPLAINTEXT") ||
		strings.Contains(string(first.S3SecretKeyEnc), "plaintext-secret-key") {
		t.Fatal("S3 credentials not encrypted at rest")
	}
	firstAccess := append([]byte(nil), first.S3AccessKeyEnc...)
	firstSecret := append([]byte(nil), first.S3SecretKeyEnc...)

	// Omitted credentials preserve the stored encrypted values.
	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{
		"backup_interval": "24h", "backup_dir": filepath.Join(dir, "backups"),
		"backup_retention_count": 5, "s3_bucket": "bucket-two",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update bucket = %d %s", rec.Code, rec.Body.String())
	}
	second, err := env.db.GetBackupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.S3Bucket != "bucket-two" || string(second.S3AccessKeyEnc) != string(firstAccess) ||
		string(second.S3SecretKeyEnc) != string(firstSecret) {
		t.Fatal("omitted S3 credentials were not preserved")
	}

	// Masked placeholder returned by GET also preserves existing secrets.
	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{
		"s3_access_key": backup.MaskedSecret, "s3_secret_key": backup.MaskedSecret,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update with masked creds = %d %s", rec.Code, rec.Body.String())
	}
	third, err := env.db.GetBackupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(third.S3AccessKeyEnc) != string(firstAccess) || string(third.S3SecretKeyEnc) != string(firstSecret) {
		t.Fatal("masked placeholder overwrote S3 credentials")
	}

	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{"s3_retention_count": 0})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("s3_retention_count=0 = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPut, "/api/backups/config", map[string]any{"s3_endpoint": "ftp://example.com"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid s3 endpoint = %d %s", rec.Code, rec.Body.String())
	}

	rec = env.request(t, http.MethodPost, "/api/backups/test-s3", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("test-s3 = %d %s", rec.Code, rec.Body.String())
	}
	var probe struct {
		OK         bool   `json:"ok"`
		Bucket     string `json:"bucket"`
		Addressing string `json:"addressing"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	if !probe.OK || probe.Bucket != "bucket-two" || probe.Addressing != "path" {
		t.Fatalf("test-s3 result = %+v", probe)
	}
	*failS3 = true
	rec = env.request(t, http.MethodPost, "/api/backups/test-s3", nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "bad credentials") {
		t.Fatalf("failing test-s3 = %d %s", rec.Code, rec.Body.String())
	}
}

func TestBackupRunUploadFailureSurfacesInAPI(t *testing.T) {
	s3Server, failS3 := mockS3Endpoint(t)
	*failS3 = true
	dir := t.TempDir()
	var manager *backup.Manager
	env := newEnv(t, func(database *db.DB, _ *secrets.Manager, opts *api.Options) {
		manager = backup.New(database, nil, config.Config{
			DataDir: dir, BackupDir: filepath.Join(dir, "backups"),
		}, nil)
		opts.Backups = manager
	})
	rec := env.request(t, http.MethodPut, "/api/backups/config", map[string]any{
		"backup_enabled": true, "backup_interval": "24h",
		"backup_dir": filepath.Join(dir, "backups"), "backup_retention_count": 3,
		"s3_enabled": true, "s3_endpoint": s3Server.URL, "s3_region": "us-east-1",
		"s3_bucket": "bucket", "s3_prefix": "drydock/", "s3_retention_count": 2,
		"s3_access_key": "AKTEST", "s3_secret_key": "secret-key",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update config = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.request(t, http.MethodPost, "/api/backups/run", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("run backup with upload failure = %d %s", rec.Code, rec.Body.String())
	}
	var runResp struct {
		Result struct {
			SnapshotPath string `json:"snapshot_path"`
			Run          struct {
				Status       string `json:"status"`
				UploadStatus string `json:"upload_status"`
				UploadError  string `json:"upload_error"`
			} `json:"run"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &runResp); err != nil {
		t.Fatal(err)
	}
	if runResp.Result.Run.Status != "success" || runResp.Result.Run.UploadStatus != "failed" ||
		!strings.Contains(runResp.Result.Run.UploadError, "bad credentials") {
		t.Fatalf("run response = %+v", runResp.Result)
	}
	if err := db.ValidateBackup(context.Background(), runResp.Result.SnapshotPath); err != nil {
		t.Fatalf("local snapshot invalid after upload failure: %v", err)
	}
	rec = env.request(t, http.MethodGet, "/api/backups", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"upload_status":"failed"`) {
		t.Fatalf("list backups = %d %s", rec.Code, rec.Body.String())
	}
}

func newMockDocker(t *testing.T, handler http.HandlerFunc) *docker.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	sdk, err := sdkclient.NewClientWithOpts(
		sdkclient.WithHost(server.URL), sdkclient.WithVersion("1.45"),
		sdkclient.WithHTTPClient(server.Client()),
	)
	if err != nil {
		t.Fatal(err)
	}
	return docker.NewWithClient(sdk)
}

func TestSystemPruneDryRunEndpoint(t *testing.T) {
	var mu sync.Mutex
	var nonGetRequests []string
	client := newMockDocker(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			nonGetRequests = append(nonGetRequests, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/images/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"Id":"sha256:old","RepoTags":[],"RepoDigests":[],"Size":1234},{"Id":"sha256:tagged","RepoTags":["app:latest"],"RepoDigests":[],"Size":500}]`)
		case strings.Contains(r.URL.Path, "/containers/json"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	env := newEnv(t, func(_ *db.DB, _ *secrets.Manager, opts *api.Options) {
		opts.Docker = client
	})
	rec := env.request(t, http.MethodPost, "/api/system/prune", map[string]any{
		"dry_run": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("prune dry run = %d %s", rec.Code, rec.Body.String())
	}
	var report struct {
		DryRun           bool  `json:"dry_run"`
		DanglingImages   int   `json:"dangling_images"`
		ImagesRemoved    int   `json:"images_removed"`
		ReclaimableBytes int64 `json:"reclaimable_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.DryRun || report.DanglingImages != 1 || report.ImagesRemoved != 0 || report.ReclaimableBytes != 1234 {
		t.Fatalf("prune report = %+v", report)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(nonGetRequests) != 0 {
		t.Fatalf("dry run sent mutating Docker requests: %v", nonGetRequests)
	}
}
