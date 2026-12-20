package db_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "drydock.db")
	d, err := db.Open(context.Background(), db.Options{Path: path})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return d
}

func TestOpenConfiguresSQLite(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	var journal string
	if err := d.Writer().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journal)
	}

	var sync int
	if err := d.Writer().QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 1 {
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", sync)
	}

	var cache int
	if err := d.Writer().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cache); err != nil {
		t.Fatal(err)
	}
	if cache != -8000 {
		t.Fatalf("cache_size = %d, want -8000", cache)
	}

	var tempStore int
	if err := d.Writer().QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatal(err)
	}
	if tempStore != 2 {
		t.Fatalf("temp_store = %d, want 2 (MEMORY)", tempStore)
	}
	var readerTempStore int
	if err := d.Reader().QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&readerTempStore); err != nil {
		t.Fatal(err)
	}
	if readerTempStore != 2 {
		t.Fatalf("reader temp_store = %d, want 2 (MEMORY)", readerTempStore)
	}

	if got := d.Writer().Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writer max conns = %d, want 1", got)
	}
	if got := d.Reader().Stats().MaxOpenConnections; got < 2 {
		t.Fatalf("reader max conns = %d, want >= 2", got)
	}

	version, err := d.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != 11 {
		t.Fatalf("schema version = %d, want 11", version)
	}

	if runtime.GOOS == "linux" {
		if !d.Tuning().OFDLocking {
			t.Error("OFD locking was not enabled on Linux")
		}
		t.Logf("fdatasync enabled: %v", d.Tuning().Fdatasync)
	}
}

func TestReaderIsReadOnly(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Reader().Exec(`INSERT INTO settings (key, value, updated_at) VALUES ('x', 'y', 'now')`)
	if err == nil {
		t.Fatal("read-only pool accepted a write")
	}
}

func TestForeignKeysCascade(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	if _, err := d.Writer().ExecContext(ctx,
		`INSERT INTO env_vars (id, project_id, key, value_enc, created_at, updated_at)
		 VALUES ('env_x', 'missing', 'A', x'01', 'now', 'now')`); err == nil {
		t.Fatal("foreign key constraint was not enforced")
	}

	p, err := d.CreateProject(ctx, "Demo", "demo", "https://example.com/repo.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutEnvVar(ctx, p.ID, "DATABASE_URL", []byte{1, 2, 3}, false); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	vars, err := d.ListEnvVars(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 0 {
		t.Fatalf("env vars survived project delete: %d", len(vars))
	}
}

func TestProjectBuildConfigDefaults(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	p, err := d.CreateProject(ctx, "Demo", "demo", "https://example.com/repo.git", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Branch != "main" {
		t.Fatalf("branch = %q, want main", p.Branch)
	}
	cfg, err := d.GetBuildConfig(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BuildMode != db.BuildModeRemote || cfg.HealthPath != "/" ||
		cfg.ContainerPort != 3000 || cfg.MemoryBytes != 512<<20 || cfg.NanoCPUs != 1_000_000_000 ||
		cfg.BuildMemoryLimitMB != 0 || len(cfg.CapAdd) != 0 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	cfg.InstallCmd = "npm ci"
	cfg.HealthPath = "/health"
	cfg.MemoryBytes = 1 << 30
	cfg.CapAdd = []string{"CHOWN", "SETUID", "SETGID"}
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetBuildConfig(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.InstallCmd != "npm ci" || got.HealthPath != "/health" || got.MemoryBytes != 1<<30 ||
		len(got.CapAdd) != 3 || got.CapAdd[0] != "CHOWN" || got.CapAdd[2] != "SETGID" {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	if err := d.SetProjectTemplateInitialPending(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}
	pending, err := d.GetProject(ctx, p.ID)
	if err != nil || !pending.TemplateInitialPending {
		t.Fatalf("template pending flag = %+v err=%v", pending, err)
	}
	if err := d.SetProjectTemplateInitialPending(ctx, p.ID, false); err != nil {
		t.Fatal(err)
	}
	cleared, err := d.GetProject(ctx, p.ID)
	if err != nil || cleared.TemplateInitialPending {
		t.Fatalf("cleared template pending flag = %+v err=%v", cleared, err)
	}

	if _, err := d.GetBuildConfig(ctx, "prj_missing"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("missing build config error = %v, want ErrNotFound", err)
	}
}

func TestOpenIsIdempotentAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	ctx := context.Background()

	first, err := db.Open(ctx, db.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	project, err := first.CreateProject(ctx, "Persisted", "persisted", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := db.Open(ctx, db.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	got, err := second.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Persisted" {
		t.Fatalf("name = %q", got.Name)
	}
	version, err := second.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != 11 {
		t.Fatalf("version after reopen = %d, want 11", version)
	}
}

func TestReadsDoNotBlockDuringWrite(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.PutSetting(ctx, "counter", []byte("1")); err != nil {
		t.Fatal(err)
	}

	tx, err := d.Writer().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = '2' WHERE key = 'counter'`); err != nil {
		t.Fatal(err)
	}

	// The read pool must still serve the last committed snapshot while the
	// writer transaction is open (WAL).
	done := make(chan error, 1)
	go func() {
		var value []byte
		done <- d.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'counter'`).Scan(&value)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reader during write: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reader blocked behind writer")
	}

	var committed []byte
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := d.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'counter'`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if string(committed) != "2" {
		t.Fatalf("value after commit = %q, want 2", committed)
	}
}

func TestConcurrentWritesAreSerialised(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, err := d.CreateProject(ctx, "Concurrent", "concurrent", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := "KEY_" + string(rune('A'+i))
			errs <- d.PutEnvVar(ctx, p.ID, key, []byte{byte(i)}, false)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent write: %v", err)
		}
	}
	vars, err := d.ListEnvVars(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 16 {
		t.Fatalf("got %d vars, want 16", len(vars))
	}
}

func TestConcurrentReadWriteDoesNotReturnBusy(t *testing.T) {
	d := openTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, err := d.CreateProject(ctx, "Mixed", "mixed", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: p.ID, Status: db.DeployActive}
	if err := d.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}

	const writers = 8
	const readers = 8
	const iterations = 50
	var wg sync.WaitGroup
	errs := make(chan error, writers*iterations+readers*iterations)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				key := fmt.Sprintf("KEY_%d_%d", i, j)
				if err := d.PutEnvVar(ctx, p.ID, key, []byte{byte(j)}, false); err != nil {
					errs <- err
					return
				}
				if _, err := d.AppendLog(ctx, dep.ID, "stdout", fmt.Sprintf("writer %d line %d", i, j)); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				if _, err := d.GetProject(ctx, p.ID); err != nil {
					errs <- err
					return
				}
				if _, err := d.ListEnvVars(ctx, p.ID); err != nil {
					errs <- err
					return
				}
				if _, err := d.ListLogs(ctx, dep.ID, 0, 100); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent read/write: %v", err)
		}
	}
	logs, err := d.ListLogs(ctx, dep.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != writers*iterations {
		t.Fatalf("logs = %d, want %d", len(logs), writers*iterations)
	}
}

func TestSettingsAndSecretMaterial(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	if err := d.PutSetting(ctx, "setup_token", []byte("hash")); err != nil {
		t.Fatal(err)
	}
	value, err := d.GetSetting(ctx, "setup_token")
	if err != nil {
		t.Fatal(err)
	}
	if string(value) != "hash" {
		t.Fatalf("setting = %q", value)
	}
	if _, err := d.GetSetting(ctx, "missing"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("missing setting error = %v", err)
	}

	if err := d.PutSecretMaterial(ctx, "github_pem", "pem", []byte("cipher")); err != nil {
		t.Fatal(err)
	}
	mat, err := d.GetSecretMaterial(ctx, "github_pem")
	if err != nil {
		t.Fatal(err)
	}
	if mat.Kind != "pem" || string(mat.Ciphertext) != "cipher" {
		t.Fatalf("material mismatch: %+v", mat)
	}
	if err := d.PutSecretMaterial(ctx, "github_pem", "pem", []byte("cipher2")); err != nil {
		t.Fatal(err)
	}
	mat, err = d.GetSecretMaterial(ctx, "github_pem")
	if err != nil {
		t.Fatal(err)
	}
	if string(mat.Ciphertext) != "cipher2" {
		t.Fatalf("upsert failed: %q", mat.Ciphertext)
	}
	if err := d.DeleteSecretMaterial(ctx, "github_pem"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSecretMaterial(ctx, "github_pem"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted secret error = %v", err)
	}
}

func TestNewID(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for i := 0; i < 100; i++ {
		id := db.NewID("prj")
		if len(id) < 10 || id[:4] != "prj_" {
			t.Fatalf("unexpected id %q", id)
		}
		if _, ok := seen[id]; ok {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
}
