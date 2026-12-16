package doctor

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

type fakeDocker struct {
	pingErr error
	version string
}

func (f fakeDocker) Ping(context.Context) error { return f.pingErr }
func (f fakeDocker) ServerVersion(context.Context) (string, string, error) {
	return "1.45", f.version, nil
}

type fakeCaddy struct{ err error }

func (f fakeCaddy) Ping(context.Context) error { return f.err }

func makeSocket(t *testing.T, path string) {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func doctorFixture(t *testing.T) Options {
	t.Helper()
	t.Setenv("DOCKER_HOST", "")
	dir, err := os.MkdirTemp("/tmp", "doctor-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dockerSocket := filepath.Join(dir, "docker.sock")
	caddySocket := filepath.Join(dir, "caddy.sock")
	makeSocket(t, dockerSocket)
	makeSocket(t, caddySocket)
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return Options{
		Config: config.Config{
			DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath, CaddySocket: caddySocket,
		},
		Docker:       fakeDocker{version: "27.0"},
		Caddy:        fakeCaddy{},
		DockerSocket: dockerSocket,
		Version:      "test",
	}
}

func TestRunReportsHealthyHost(t *testing.T) {
	opts := doctorFixture(t)
	report := Run(context.Background(), opts)
	if !report.OK || report.CriticalFailures != 0 {
		t.Fatalf("report not healthy: %+v", report)
	}
	statuses := map[string]string{}
	for _, check := range report.Checks {
		statuses[check.ID] = check.Status
	}
	for _, id := range []string{"docker.socket", "docker.daemon", "caddy.socket", "caddy.api", "master.key", "sqlite.integrity"} {
		if statuses[id] != StatusOK {
			t.Errorf("%s status = %q", id, statuses[id])
		}
	}
	if statuses["sqlite.wal"] == StatusFail {
		t.Error("SQLite WAL check failed")
	}
}

func TestBackupCheck(t *testing.T) {
	if check := backupCheck(db.Health{}); check.Status != StatusInfo {
		t.Fatalf("unconfigured backup check = %+v", check)
	}
	check := backupCheck(db.Health{BackupConfigured: true, BackupEnabled: true, BackupLastStatus: "success", BackupLastRunAt: "2026-12-16T08:00:00Z"})
	if check.Status != StatusOK {
		t.Fatalf("success backup check = %+v", check)
	}
	check = backupCheck(db.Health{BackupConfigured: true, BackupEnabled: true, BackupLastStatus: "failed", BackupLastError: "disk full"})
	if check.Status != StatusWarn || !strings.Contains(check.Message, "disk full") {
		t.Fatalf("failed backup check = %+v", check)
	}
	check = backupCheck(db.Health{BackupConfigured: true, BackupEnabled: true})
	if check.Status != StatusWarn {
		t.Fatalf("never-run backup check = %+v", check)
	}
}

func TestRunBlocksOnCriticalFailures(t *testing.T) {
	opts := doctorFixture(t)
	opts.Docker = fakeDocker{pingErr: context.DeadlineExceeded}
	if err := os.WriteFile(opts.Config.MasterKeyPath, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Run(context.Background(), opts)
	if report.OK || report.CriticalFailures < 2 {
		t.Fatalf("expected blocking failures: %+v", report)
	}
	if report.Checks[0].Status == "" {
		t.Fatal("checks missing")
	}
}
