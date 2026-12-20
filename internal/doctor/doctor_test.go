package doctor

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

type fakeDocker struct {
	pingErr error
	version string
}

func (f fakeDocker) Ping(context.Context) error { return f.pingErr }
func (f fakeDocker) ServerVersion(context.Context) (string, string, error) {
	return "1.45", f.version, nil
}

type spaceDocker struct {
	fakeDocker
	report docker.DiskUsageReport
	err    error
}

func (f spaceDocker) DiskUsageReport(context.Context) (docker.DiskUsageReport, error) {
	return f.report, f.err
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
		ServiceUser:  currentUsername(t),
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
	for _, id := range []string{"docker.socket", "docker.daemon", "caddy.socket", "caddy.socket.access", "caddy.api", "master.key", "sqlite.integrity"} {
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

func TestBackupUploadCheck(t *testing.T) {
	check := backupUploadCheck(db.Health{})
	if check.Status != StatusInfo || check.ID != "backup.s3" {
		t.Fatalf("disabled upload check = %+v", check)
	}
	check = backupUploadCheck(db.Health{BackupConfigured: true, BackupS3Enabled: true})
	if check.Status != StatusWarn || !strings.Contains(check.Message, "no S3 upload") {
		t.Fatalf("never-uploaded check = %+v", check)
	}
	check = backupUploadCheck(db.Health{
		BackupConfigured: true, BackupS3Enabled: true,
		BackupUploadStatus: "failed", BackupUploadError: "access denied",
	})
	if check.Status != StatusWarn || !strings.Contains(check.Message, "access denied") {
		t.Fatalf("failed upload check = %+v", check)
	}
	check = backupUploadCheck(db.Health{
		BackupConfigured: true, BackupS3Enabled: true,
		BackupUploadStatus: "success", BackupRemoteKey: "drydock/latest.db",
	})
	if check.Status != StatusOK || !strings.Contains(check.Message, "drydock/latest.db") {
		t.Fatalf("successful upload check = %+v", check)
	}
}

func TestRunSurfacesBackupUploadFailure(t *testing.T) {
	opts := doctorFixture(t)
	database, err := db.Open(context.Background(), db.Options{Path: opts.Config.DBPath})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := database.SaveBackupConfig(ctx, &db.BackupConfig{
		Enabled: true, Interval: "24h", Dir: filepath.Join(opts.Config.DataDir, "backups"),
		RetentionCount: 7, IncludeServices: true, S3Enabled: true,
		S3Endpoint: "https://s3.example.com", S3Region: "us-east-1",
		S3Bucket: "backups", S3Prefix: "drydock/", S3RetentionCount: 14,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBackupRun(ctx, &db.BackupRun{
		StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
		Status: "success", SnapshotPath: "/tmp/snapshot.db",
		UploadStatus: "failed", UploadError: "S3 access denied",
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	report := Run(ctx, opts)
	found := false
	for _, check := range report.Checks {
		if check.ID == "backup.s3" {
			found = true
			if check.Status != StatusWarn || !strings.Contains(check.Message, "S3 access denied") {
				t.Fatalf("doctor backup upload check = %+v", check)
			}
		}
	}
	if !found {
		t.Fatal("backup.s3 check missing from doctor report")
	}
}

func TestDockerDiskUsageCheckWarnings(t *testing.T) {
	opts := doctorFixture(t)
	opts.Docker = spaceDocker{
		fakeDocker: fakeDocker{version: "27.0"},
		report: docker.DiskUsageReport{
			TotalImageBytes: 10 << 30, ReclaimableBytes: 100 << 20, DanglingImages: 2, Volumes: 1,
		},
	}
	opts.MinFreeDiskBytes = 1
	opts.ReclaimableCapBytes = 1 << 30
	report := Run(context.Background(), opts)
	found := false
	for _, check := range report.Checks {
		if check.ID == "disk.docker" {
			found = true
			if check.Status != StatusOK || !strings.Contains(check.Message, "100.0 MB") {
				t.Fatalf("healthy Docker disk check = %+v", check)
			}
		}
	}
	if !found {
		t.Fatal("disk.docker check missing")
	}

	opts.MinFreeDiskBytes = math.MaxUint64
	report = Run(context.Background(), opts)
	for _, check := range report.Checks {
		if check.ID == "disk.docker" {
			if check.Status != StatusWarn || !strings.Contains(check.Message, "below") {
				t.Fatalf("below free-disk threshold check = %+v", check)
			}
		}
	}

	opts.MinFreeDiskBytes = 1
	opts.ReclaimableCapBytes = 10
	report = Run(context.Background(), opts)
	for _, check := range report.Checks {
		if check.ID == "disk.docker" {
			if check.Status != StatusWarn || !strings.Contains(check.Message, "reclaimable above") {
				t.Fatalf("reclaimable cap check = %+v", check)
			}
		}
	}

	opts.Docker = spaceDocker{fakeDocker: fakeDocker{version: "27"}, err: errors.New("docker df failed")}
	report = Run(context.Background(), opts)
	for _, check := range report.Checks {
		if check.ID == "disk.docker" && (check.Status != StatusWarn || !strings.Contains(check.Message, "docker df failed")) {
			t.Fatalf("docker df error check = %+v", check)
		}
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

func currentUsername(t *testing.T) string {
	t.Helper()
	current, err := user.Current()
	if err != nil || current.Username == "" {
		t.Fatalf("current user unavailable: %v", err)
	}
	return current.Username
}

func TestCaddySocketAccessCheckRequiresServiceUserReadWrite(t *testing.T) {
	opts := doctorFixture(t)
	report := Run(context.Background(), opts)
	found := false
	for _, check := range report.Checks {
		if check.ID == "caddy.socket.access" {
			found = true
			if check.Status != StatusOK || !strings.Contains(check.Message, opts.ServiceUser) {
				t.Fatalf("healthy access check = %+v", check)
			}
		}
	}
	if !found {
		t.Fatal("caddy.socket.access check missing")
	}

	if err := os.Chmod(opts.Config.CaddySocket, 0o200); err != nil {
		t.Fatal(err)
	}
	report = Run(context.Background(), opts)
	found = false
	for _, check := range report.Checks {
		if check.ID == "caddy.socket.access" {
			found = true
			if check.Status != StatusFail || !check.Critical || !strings.Contains(check.Message, "not readable and writable") {
				t.Fatalf("write-only access check = %+v", check)
			}
		}
	}
	if !found {
		t.Fatal("caddy.socket.access check missing after chmod")
	}
	if report.OK {
		t.Fatal("doctor report stayed healthy with an unreadable Caddy socket")
	}
}

func TestModeForUserHonorsOwnerGroupAndOtherBits(t *testing.T) {
	cases := []struct {
		name     string
		mode     os.FileMode
		ownerUID uint32
		ownerGID uint32
		uid      uint32
		gids     []uint32
		wantBits os.FileMode
	}{
		{name: "owner rw", mode: 0o660, ownerUID: 100, ownerGID: 200, uid: 100, wantBits: 0o6},
		{name: "group rw", mode: 0o660, ownerUID: 101, ownerGID: 200, uid: 100, gids: []uint32{200}, wantBits: 0o6},
		{name: "group write only", mode: 0o620, ownerUID: 101, ownerGID: 200, uid: 100, gids: []uint32{200}, wantBits: 0o2},
		{name: "other rw", mode: 0o606, ownerUID: 101, ownerGID: 200, uid: 100, gids: []uint32{300}, wantBits: 0o6},
		{name: "no access", mode: 0o200, ownerUID: 100, ownerGID: 200, uid: 101, gids: []uint32{300}, wantBits: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := syntheticFileInfo{mode: tc.mode}
			if got := modeForUser(info, tc.ownerUID, tc.ownerGID, tc.uid, tc.gids); got != tc.wantBits {
				t.Fatalf("modeForUser = %o, want %o", got, tc.wantBits)
			}
			wantRW := tc.wantBits&0o6 == 0o6
			if got := modeAllowsReadWrite(info, tc.ownerUID, tc.ownerGID, tc.uid, tc.gids); got != wantRW {
				t.Fatalf("modeAllowsReadWrite = %v, want %v", got, wantRW)
			}
		})
	}
}

type syntheticFileInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (s syntheticFileInfo) Mode() os.FileMode { return s.mode }
