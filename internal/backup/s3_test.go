package backup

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
	"time"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/s3"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type mockS3Server struct {
	mu         sync.Mutex
	objects    map[string][]byte
	failPut    bool
	failList   bool
	failDelete bool
	puts       []string
	deletes    []string
	authSeen   bool
}

func newMockS3Server(t *testing.T) (*mockS3Server, *httptest.Server) {
	t.Helper()
	mock := &mockS3Server{objects: map[string][]byte{}}
	server := httptest.NewServer(mock)
	t.Cleanup(server.Close)
	return mock, server
}

func (m *mockS3Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKTEST/") {
		m.authSeen = true
	}
	switch r.Method {
	case http.MethodPut:
		if m.failPut {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `<Error><Code>InternalError</Code><Message>injected upload failure</Message></Error>`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		m.objects[key] = body
		m.puts = append(m.puts, key)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		m.deletes = append(m.deletes, key)
		if m.failDelete {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `<Error><Code>InternalError</Code><Message>injected delete failure</Message></Error>`)
			return
		}
		delete(m.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if r.URL.Query().Get("list-type") == "2" {
			if m.failList {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>injected list failure</Message></Error>`)
				return
			}
			m.list(w, r)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		data, ok := m.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
			return
		}
		_, _ = w.Write(data)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (m *mockS3Server) list(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	type entry struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		Size         int    `xml:"Size"`
	}
	keys := make([]string, 0, len(m.objects))
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	result := struct {
		XMLName     xml.Name `xml:"ListBucketResult"`
		Contents    []entry  `xml:"Contents"`
		IsTruncated bool     `xml:"IsTruncated"`
	}{IsTruncated: false}
	for _, key := range keys {
		result.Contents = append(result.Contents, entry{
			Key: key, LastModified: "2026-12-16T08:00:00Z", Size: len(m.objects[key]),
		})
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(result)
}

func (m *mockS3Server) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for key := range m.objects {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func (m *mockS3Server) snapshot() (deletes []string, authSeen bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.deletes...), m.authSeen
}

type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (n *recordingNotifier) Enqueue(event notify.Event) {
	n.mu.Lock()
	n.events = append(n.events, event)
	n.mu.Unlock()
}

func testSecrets(t *testing.T, d *db.DB) *secrets.Manager {
	t.Helper()
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	manager := secrets.New(d, cipher)
	t.Cleanup(func() { _ = manager.Refresh(context.Background()) })
	return manager
}

func s3TestManager(t *testing.T, d *db.DB, sm *secrets.Manager, server *httptest.Server, services ServiceProvider) *Manager {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		DataDir: dir, BackupDir: filepath.Join(dir, "backups"),
		BackupInterval: "24h", BackupRetention: 10, BackupIncludeServices: services != nil,
		S3Enabled: true, S3Endpoint: server.URL, S3Region: "us-east-1",
		S3Bucket: "bucket", S3Prefix: "drydock/", S3Retention: 2,
		S3AccessKey: "AKTEST", S3SecretKey: "super-secret-s3-key",
	}
	manager := New(d, services, cfg, nil)
	manager.SetSecrets(sm)
	manager.HTTPClient = server.Client()
	if _, err := manager.EnsureConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestRunScheduledUploadsAndPrunesRemote(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.CreateProject(ctx, "App", "app", "", "main", ""); err != nil {
		t.Fatal(err)
	}
	mock, server := newMockS3Server(t)
	sm := testSecrets(t, d)
	services := &fakeServices{services: []db.Service{{ID: "svc_1", Name: "primary", Engine: db.ServicePostgres}}}
	manager := s3TestManager(t, d, sm, server, services)
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	manager.Now = func() time.Time { return now }
	// Start with two older remote sets so the first upload has something to prune.
	oldPrefix := "drydock/"
	mock.mu.Lock()
	mock.objects[oldPrefix+"drydock-20261214T080000.000000000Z.db"] = []byte("old")
	mock.objects[oldPrefix+"drydock-20261215T080000.000000000Z.db"] = []byte("older")
	mock.objects[oldPrefix+"notes.txt"] = []byte("unrelated")
	mock.mu.Unlock()

	for i := 0; i < 2; i++ {
		now = now.Add(time.Hour)
		result, err := manager.RunScheduled(ctx)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if result.Run.Status != "success" || result.Run.UploadStatus != UploadStatusSuccess {
			t.Fatalf("run %d result = %+v", i, result.Run)
		}
		if !strings.HasPrefix(result.Run.RemoteKey, "drydock/drydock-") ||
			!strings.HasSuffix(result.Run.RemoteKey, ".db") {
			t.Fatalf("remote key = %q", result.Run.RemoteKey)
		}
		if result.Run.UploadError != "" || result.Run.Error != "" {
			t.Fatalf("run %d errors = %+v", i, result.Run)
		}
	}
	keys := mock.keys()
	// Keep the newest 2 sets: the two data sets from Dec 14/15 plus unrelated
	// file are pruned to the two new runs (each with sqlite + service dump).
	if len(keys) != 5 {
		t.Fatalf("remote keys = %v, want 4 backup files + notes.txt", keys)
	}
	if _, ok := mock.objects["drydock/notes.txt"]; !ok {
		t.Fatal("unrelated remote object was deleted")
	}
	for _, key := range keys {
		if strings.Contains(key, "20261214") || strings.Contains(key, "20261215") {
			t.Fatalf("old remote set survived retention: %v", keys)
		}
	}
	if !mock.authSeen {
		t.Fatal("S3 requests were not signed with SigV4")
	}
	runs, err := d.ListBackupRuns(ctx, 5)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	for _, run := range runs {
		if run.UploadStatus != UploadStatusSuccess || run.RemoteKey == "" {
			t.Fatalf("run upload fields = %+v", run)
		}
	}
	cfg, err := d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg.S3AccessKeyEnc), "AKTEST") ||
		strings.Contains(string(cfg.S3SecretKeyEnc), "super-secret-s3-key") {
		t.Fatal("S3 credentials stored in plaintext")
	}
	if got := sm.Redactor().RedactString("bad key AKTEST and super-secret-s3-key"); strings.Contains(got, "AKTEST") ||
		strings.Contains(got, "super-secret-s3-key") {
		t.Fatalf("redactor did not mask S3 credentials: %q", got)
	}
}

func TestUploadFailurePreservesLocalSnapshotAndNotifies(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	mock, server := newMockS3Server(t)
	mock.failPut = true
	sm := testSecrets(t, d)
	manager := s3TestManager(t, d, sm, server, nil)
	notifier := &recordingNotifier{}
	manager.Notifier = notifier
	manager.Now = func() time.Time { return time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC) }

	result, err := manager.RunScheduled(ctx)
	if err != nil {
		t.Fatalf("local backup should still succeed: %v", err)
	}
	if result.Run.Status != "success" || result.Run.UploadStatus != UploadStatusFailed {
		t.Fatalf("run = %+v", result.Run)
	}
	if !strings.Contains(result.Run.UploadError, "injected upload failure") {
		t.Fatalf("upload error = %q", result.Run.UploadError)
	}
	if _, err := os.Stat(result.SnapshotPath); err != nil {
		t.Fatalf("local snapshot was removed: %v", err)
	}
	if err := db.ValidateBackup(ctx, result.SnapshotPath); err != nil {
		t.Fatalf("local snapshot invalid: %v", err)
	}
	runs, err := d.ListBackupRuns(ctx, 3)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v err=%v", runs, err)
	}
	if runs[0].UploadStatus != UploadStatusFailed || !strings.Contains(runs[0].UploadError, "injected upload failure") {
		t.Fatalf("recorded run = %+v", runs[0])
	}
	if len(notifier.events) != 1 || notifier.events[0].Name != notify.EventBackupFailed ||
		notifier.events[0].Diagnostics == nil ||
		!strings.Contains(notifier.events[0].Diagnostics.Error, "injected upload failure") {
		t.Fatalf("notifications = %+v", notifier.events)
	}
	health, err := db.Inspect(ctx, d.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !health.BackupS3Enabled || health.BackupUploadStatus != UploadStatusFailed ||
		!strings.Contains(health.BackupUploadError, "injected upload failure") {
		t.Fatalf("health upload fields = %+v", health)
	}
}

func TestPullLatestAndExplicitKey(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	_, server := newMockS3Server(t)
	sm := testSecrets(t, d)
	manager := s3TestManager(t, d, sm, server, nil)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	manager.Now = func() time.Time { return now }
	first, err := manager.RunScheduled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	second, err := manager.RunScheduled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "pulled.db")
	pulled, err := manager.Pull(ctx, "latest", out)
	if err != nil {
		t.Fatalf("pull latest: %v", err)
	}
	if pulled.Key != second.Run.RemoteKey || pulled.OutPath != out || pulled.Bytes != second.SnapshotSize {
		t.Fatalf("pull result = %+v, want key %s", pulled, second.Run.RemoteKey)
	}
	if err := db.ValidateBackup(ctx, out); err != nil {
		t.Fatalf("pulled snapshot invalid: %v", err)
	}
	if first.Run.RemoteKey == second.Run.RemoteKey {
		t.Fatal("runs shared a remote key")
	}

	explicitOut := filepath.Join(t.TempDir(), "explicit.db")
	pulledAgain, err := manager.Pull(ctx, second.Run.RemoteKey, explicitOut)
	if err != nil || pulledAgain.Key != second.Run.RemoteKey {
		t.Fatalf("pull explicit = %+v, %v", pulledAgain, err)
	}
	bareOut := filepath.Join(t.TempDir(), "bare.db")
	bareName := strings.TrimPrefix(second.Run.RemoteKey, "drydock/")
	if _, err := manager.Pull(ctx, bareName, bareOut); err != nil {
		t.Fatalf("pull bare filename: %v", err)
	}
	if _, err := manager.Pull(ctx, "drydock/missing.db", filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("pull missing object succeeded")
	}
}

func TestPlanRemotePruneOrderingAndEdges(t *testing.T) {
	objects := []s3.Object{
		{Key: "drydock/drydock-20261214T080000.000000000Z.db"},
		{Key: "drydock/drydock-20261214T080000.000000000Z-primary.dump"},
		{Key: "drydock/drydock-20261215T080000.000000000Z.db"},
		{Key: "drydock/drydock-20261216T080000.000000000Z.db"},
		{Key: "drydock/readme.txt"},
		{Key: "drydock/nested/drydock-20261214T080000.000000000Z.db"},
		{Key: "other/drydock-20261214T080000.000000000Z.db"},
		{Key: "drydock/drydock-bad.db"},
	}
	plan := planRemotePrune(objects, "drydock", 2)
	if len(plan) != 2 {
		t.Fatalf("plan = %+v, want 2 oldest set files", plan)
	}
	if plan[0].Key != "drydock/drydock-20261214T080000.000000000Z-primary.dump" ||
		plan[1].Key != "drydock/drydock-20261214T080000.000000000Z.db" {
		t.Fatalf("plan ordering = %+v", plan)
	}
	if got := planRemotePrune(objects, "drydock/", 10); len(got) != 0 {
		t.Fatalf("keep > sets planned deletes: %+v", got)
	}
	if got := planRemotePrune(objects, "drydock/", 0); len(got) != 0 {
		t.Fatalf("keep=0 planned deletes: %+v", got)
	}
	// Edges: a set with only one key and keep=1 should not delete newest set.
	onlyOld := []s3.Object{
		{Key: "drydock/drydock-20261214T080000.000000000Z.db"},
		{Key: "drydock/drydock-20261215T080000.000000000Z.db"},
	}
	if got := planRemotePrune(onlyOld, "", 1); len(got) != 1 || got[0].Key != onlyOld[0].Key {
		t.Fatalf("keep=1 plan = %+v", got)
	}
}

func TestTestS3AndUpdateScheduleSecrets(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	mock, server := newMockS3Server(t)
	sm := testSecrets(t, d)
	manager := s3TestManager(t, d, sm, server, nil)
	result, err := manager.TestS3(ctx)
	if err != nil {
		t.Fatalf("test s3: %v", err)
	}
	if !result.OK || result.Bucket != "bucket" || result.Prefix != "drydock/" || result.Addressing != "path" {
		t.Fatalf("test result = %+v", result)
	}
	cfg, err := d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	originalAccess := append([]byte(nil), cfg.S3AccessKeyEnc...)
	originalSecret := append([]byte(nil), cfg.S3SecretKeyEnc...)

	// Omitting or masking credentials preserves the encrypted values.
	bucket := "updated-bucket"
	masked := MaskedSecret
	if _, err := manager.UpdateSchedule(ctx, ScheduleInput{
		S3Bucket: &bucket, S3AccessKey: &masked,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err = d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.S3Bucket != bucket || string(cfg.S3AccessKeyEnc) != string(originalAccess) ||
		string(cfg.S3SecretKeyEnc) != string(originalSecret) {
		t.Fatalf("credentials were not preserved: %+v", cfg)
	}

	// Updating only a credential replaces that secret and keeps the other.
	newSecret := "rotated-secret"
	if _, err := manager.UpdateSchedule(ctx, ScheduleInput{S3SecretKey: &newSecret}); err != nil {
		t.Fatal(err)
	}
	cfg, err = d.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.S3AccessKeyEnc) != string(originalAccess) || string(cfg.S3SecretKeyEnc) == string(originalSecret) {
		t.Fatal("partial credential rotation changed the wrong secret")
	}
	if _, err := manager.UpdateSchedule(ctx, ScheduleInput{S3RetentionCount: intPtr(0)}); err == nil {
		t.Fatal("s3_retention_count=0 accepted")
	}
	badEndpoint := "ftp://example.com"
	if _, err := manager.UpdateSchedule(ctx, ScheduleInput{S3Endpoint: &badEndpoint}); err == nil {
		t.Fatal("invalid S3 endpoint accepted")
	}
	mock.failList = true
	if _, err := manager.TestS3(ctx); err == nil || !strings.Contains(err.Error(), "injected list failure") {
		t.Fatalf("failing test s3 error = %v", err)
	}
}

func TestDeleteFailureDuringRemotePruneIsRecorded(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	mock, server := newMockS3Server(t)
	mock.objects["drydock/drydock-20261214T000000.000000000Z.db"] = []byte("old")
	mock.objects["drydock/drydock-20261215T000000.000000000Z.db"] = []byte("older")
	mock.failDelete = true
	sm := testSecrets(t, d)
	manager := s3TestManager(t, d, sm, server, nil)
	manager.Now = func() time.Time { return time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC) }
	result, err := manager.RunScheduled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Run.UploadStatus != UploadStatusFailed || result.Run.RemoteKey == "" ||
		!strings.Contains(result.Run.UploadError, "injected delete failure") {
		t.Fatalf("run = %+v", result.Run)
	}
	if _, err := os.Stat(result.SnapshotPath); err != nil {
		t.Fatalf("local snapshot missing: %v", err)
	}
	if err := db.ValidateBackup(ctx, result.SnapshotPath); err != nil {
		t.Fatal(err)
	}
	deletes, _ := mock.snapshot()
	if len(deletes) == 0 {
		t.Fatal("remote prune delete was not attempted")
	}
}

func intPtr(value int) *int { return &value }
