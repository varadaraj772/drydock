package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestMigrationsFromV1 builds a genuine version 1 database, applies the v2
// backfill, then lets Open run the v3 auth and v4 service migrations.
func TestMigrationsFromV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	run := func(stmts []string) {
		for _, stmt := range stmts {
			if _, err := raw.Exec(stmt); err != nil {
				t.Fatalf("exec migration statement: %v", err)
			}
		}
	}
	run(migrations[0])
	now := "2026-01-01T00:00:00Z"
	if _, err := raw.Exec(`INSERT INTO projects (id,name,slug,repo_url,branch,repo_dir,owner_id,created_at,updated_at)
		VALUES ('prj_legacy','Legacy','legacy','','main','',NULL,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO env_vars (id,project_id,key,value_enc,is_build_time,created_at,updated_at)
		VALUES ('env_legacy','prj_legacy','LEGACY_KEY',x'0102',1,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	run(migrations[1])
	if _, err := raw.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	database, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer database.Close()
	version, _ := database.SchemaVersion(context.Background())
	if version != 11 {
		t.Fatalf("schema version = %d, want 11", version)
	}
	keys, err := database.ListEnvKeys(context.Background(), "prj_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "LEGACY_KEY" || !keys[0].IsBuildTime {
		t.Fatalf("backfilled keys = %+v", keys)
	}
	if _, err := database.GetUserByEmail(context.Background(), "missing@example.com"); err == nil {
		t.Fatal("user lookup should fail on empty database")
	}
	for _, table := range []string{"services", "app_service_links", "backup_config", "backup_runs", "project_metrics", "servers"} {
		var name string
		if err := database.Writer().QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name); err != nil {
			t.Fatalf("missing migration table %s: %v", table, err)
		}
	}
	if _, err := database.Writer().Exec(`SELECT build_memory_limit_mb FROM project_build_configs LIMIT 1`); err != nil {
		t.Fatalf("missing build memory migration: %v", err)
	}
	if _, err := database.Writer().Exec(`SELECT previous_healthy_image_ref FROM projects LIMIT 1`); err != nil {
		t.Fatalf("missing rollback checkpoint migration: %v", err)
	}
	for _, query := range []string{
		`SELECT memory_limit_mb, cpu_cores, pids_limit FROM project_build_configs LIMIT 1`,
		`SELECT webhook_branch, webhook_secret_enc FROM projects LIMIT 1`,
		`SELECT failure_reason, failure_exit_code, failure_oom_killed FROM deployments LIMIT 1`,
		`SELECT source_type, image_ref, registry_id FROM projects LIMIT 1`,
		`SELECT enabled, interval, backup_dir, retention_count, include_services,
			last_run_at, last_status, last_error FROM backup_config LIMIT 1`,
		`SELECT timestamp, cpu_percent, memory_rss_mb, memory_limit_mb, event_type FROM project_metrics LIMIT 1`,
		`SELECT s3_enabled, s3_endpoint, s3_region, s3_bucket, s3_prefix,
			s3_access_key_encrypted, s3_secret_key_encrypted, s3_retention_count,
			s3_force_path_style FROM backup_config LIMIT 1`,
		`SELECT upload_status, upload_error, remote_key FROM backup_runs LIMIT 1`,
		`SELECT volumes_json, cap_add_json FROM project_build_configs LIMIT 1`,
		`SELECT server_id, template_initial_pending FROM projects LIMIT 1`,
		`SELECT id, name, mode, host, ssh_port, ssh_user, ssh_key_encrypted, agent_token_hash, status, last_seen_at, created_at FROM servers LIMIT 1`,
	} {
		if _, err := database.Writer().Exec(query); err != nil {
			t.Fatalf("missing migration column for %q: %v", query, err)
		}
	}
}

// TestMigrationV7ToV8PreservesBackupConfig builds a version 7 database with an
// existing scheduled backup row and checks the S3 defaults applied by v8.
func TestMigrationV7ToV8PreservesBackupConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		for _, stmt := range migrations[i] {
			if _, err := raw.Exec(stmt); err != nil {
				t.Fatalf("exec migration %d: %v", i+1, err)
			}
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-01T00:00:00Z"
	if _, err := raw.Exec(`INSERT INTO backup_config
		(id, enabled, interval, backup_dir, retention_count, include_services,
		 last_run_at, last_status, last_error, updated_at)
		VALUES (1, 1, '@daily', '/srv/backups', 5, 0, ?, 'success', '', ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO backup_runs
		(id, started_at, finished_at, status, snapshot_path, snapshot_size,
		 service_files, pruned, error, created_at)
		VALUES ('bkp_old', ?, ?, 'success', '/srv/backups/old.db', 10, 0, 0, '', ?)`, now, now, now); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	database, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer database.Close()
	ctx := context.Background()
	version, err := database.SchemaVersion(ctx)
	if err != nil || version != 11 {
		t.Fatalf("schema version = %d, %v; want 11", version, err)
	}
	cfg, err := database.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.Interval != "@daily" || cfg.Dir != "/srv/backups" ||
		cfg.RetentionCount != 5 || cfg.IncludeServices {
		t.Fatalf("existing backup config changed: %+v", cfg)
	}
	if cfg.S3Enabled || cfg.S3Region != "auto" || cfg.S3Prefix != "drydock/" ||
		cfg.S3RetentionCount != 14 || cfg.S3ForcePathStyle {
		t.Fatalf("unexpected S3 defaults: %+v", cfg)
	}
	runs, err := database.ListBackupRuns(ctx, 5)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	if runs[0].UploadStatus != "" || runs[0].UploadError != "" || runs[0].RemoteKey != "" {
		t.Fatalf("unexpected upload defaults: %+v", runs[0])
	}
	health, err := Inspect(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !health.BackupConfigured || !health.BackupEnabled || health.BackupS3Enabled {
		t.Fatalf("unexpected health: %+v", health)
	}
}

// TestMigrationV8ToV9PreservesBuildConfig builds a version 8 database and
// checks that the v9 volume column defaults to an empty JSON list without
// changing existing resource limits.
func TestMigrationV8ToV9PreservesBuildConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		for _, stmt := range migrations[i] {
			if _, err := raw.Exec(stmt); err != nil {
				t.Fatalf("exec migration %d: %v", i+1, err)
			}
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 8`); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-20T00:00:00Z"
	if _, err := raw.Exec(`INSERT INTO projects (id, name, slug, repo_url, branch, repo_dir, created_at, updated_at)
		VALUES ('prj_legacy', 'Legacy', 'legacy', '', 'main', '', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO project_build_configs
		(project_id, build_mode, dockerfile_path, health_path, container_port,
		 memory_bytes, nano_cpus, memory_limit_mb, cpu_cores, pids_limit,
		 build_memory_limit_mb, updated_at)
		VALUES ('prj_legacy', 'remote', 'Dockerfile', '/healthz', 8080,
		 134217728, 500000000, 128, 0.5, 64, 0, ?)`, now); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer database.Close()
	ctx := context.Background()
	version, err := database.SchemaVersion(ctx)
	if err != nil || version != 11 {
		t.Fatalf("schema version = %d, %v; want 11", version, err)
	}
	cfg, err := database.GetBuildConfig(ctx, "prj_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ContainerPort != 8080 || cfg.MemoryLimitMB != 128 || cfg.CPUCores != 0.5 ||
		cfg.PidsLimit != 64 || cfg.Volumes == nil || len(cfg.Volumes) != 0 {
		t.Fatalf("upgraded build config = %+v", cfg)
	}
	cfg.Volumes = []string{"/data", "/config"}
	if err := database.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := database.GetBuildConfig(ctx, "prj_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Volumes) != 2 || reloaded.Volumes[0] != "/data" || reloaded.Volumes[1] != "/config" {
		t.Fatalf("reloaded volumes = %v", reloaded.Volumes)
	}
}

// TestMigrationV9ToV10SeedsLocalServer builds a v9 database with a project,
// upgrades it, and checks the seeded local node and project server backward
// compatibility.
func TestMigrationV9ToV10SeedsLocalServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 9; i++ {
		for _, stmt := range migrations[i] {
			if _, err := raw.Exec(stmt); err != nil {
				t.Fatalf("exec migration %d: %v", i+1, err)
			}
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-20T00:00:00Z"
	if _, err := raw.Exec(`INSERT INTO projects (id, name, slug, repo_url, branch, repo_dir, created_at, updated_at)
		VALUES ('prj_legacy', 'Legacy', 'legacy', '', 'main', '', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer database.Close()
	ctx := context.Background()
	version, err := database.SchemaVersion(ctx)
	if err != nil || version != 11 {
		t.Fatalf("schema version = %d, %v; want 11", version, err)
	}
	local, err := database.GetServer(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	if local.ID != "local" || local.Name != "local" || local.Mode != ServerModeLocal ||
		local.Status != ServerStatusOnline || local.SSHPort != 22 || local.LastSeenAt.IsZero() {
		t.Fatalf("seeded local server = %+v", local)
	}
	project, err := database.GetProject(ctx, "prj_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if project.ServerID != "local" {
		t.Fatalf("legacy project server_id = %q, want local", project.ServerID)
	}
	count, err := database.CountProjectsByServer(ctx, "local")
	if err != nil || count != 1 {
		t.Fatalf("local project count = %d err=%v", count, err)
	}
	remote := &Server{Name: "edge", Mode: ServerModeSSH, Host: "10.0.0.5", SSHUser: "root"}
	if err := database.CreateServer(ctx, remote); err != nil {
		t.Fatal(err)
	}
	project.ServerID = remote.ID
	if err := database.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	count, err = database.CountProjectsByServer(ctx, remote.ID)
	if err != nil || count != 1 {
		t.Fatalf("remote project count = %d err=%v", count, err)
	}
	if err := database.UpdateServerStatus(ctx, remote.ID, ServerStatusOnline, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	updated, err := database.GetServer(ctx, remote.ID)
	if err != nil || updated.Status != ServerStatusOnline || updated.LastSeenAt.IsZero() {
		t.Fatalf("updated server = %+v err=%v", updated, err)
	}
	if err := database.DeleteServer(ctx, "local"); err == nil {
		t.Fatal("deleted local server")
	}
}

// TestMigrationV9PopulatedToV10 preserves existing deployments, checkpoints,
// volumes, backup configuration and metrics while seeding one local server.
func TestMigrationV9PopulatedToV10(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 9; i++ {
		for _, stmt := range migrations[i] {
			if _, err := raw.Exec(stmt); err != nil {
				t.Fatalf("exec migration %d: %v", i+1, err)
			}
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	now := "2026-12-19T10:00:00.123456789Z"
	stmts := []string{
		`INSERT INTO projects (id, name, slug, repo_url, branch, repo_dir, source_type, image_ref,
			previous_healthy_image_ref, previous_healthy_image_id, previous_healthy_commit_sha,
			previous_healthy_config, created_at, updated_at)
			VALUES ('prj_v9', 'V9 App', 'v9-app', '', 'main', '', 'image', 'app:2',
			'app:1', 'sha256:checkpoint', 'abc123', '{}', '` + now + `', '` + now + `')`,
		`INSERT INTO project_build_configs (project_id, build_mode, health_path, container_port,
			memory_bytes, nano_cpus, memory_limit_mb, cpu_cores, pids_limit, build_memory_limit_mb,
			volumes_json, updated_at)
			VALUES ('prj_v9', 'remote', '/healthz', 8080, 134217728, 500000000, 128, 0.5, 64, 0,
			'["/data","/config"]', '` + now + `')`,
		`INSERT INTO deployments (id, project_id, status, commit_sha, image_ref, image_id,
			container_id, host_port, error, created_at, updated_at)
			VALUES ('dep_v9', 'prj_v9', 'ACTIVE', 'abc123', 'app:2', 'sha256:active',
			'ctr_v9', 42000, '', '` + now + `', '` + now + `')`,
		`INSERT INTO backup_config (id, enabled, interval, backup_dir, retention_count,
			include_services, s3_enabled, s3_endpoint, s3_region, s3_bucket, s3_prefix,
			s3_access_key_encrypted, s3_secret_key_encrypted, s3_retention_count,
			s3_force_path_style, last_run_at, last_status, last_error, updated_at)
			VALUES (1, 1, '@daily', '/srv/backups', 5, 0, 1, 'https://s3.example.com',
			'auto', 'bucket', 'drydock/', x'0102', x'0304', 9, 0, '` + now + `', 'success', '', '` + now + `')`,
		`INSERT INTO project_metrics (project_id, timestamp, cpu_percent, memory_rss_mb,
			memory_limit_mb, event_type, detail)
			VALUES ('prj_v9', '` + now + `', 12.5, 64, 128, 'sample', '')`,
	}
	for _, stmt := range stmts {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("seed v9 row: %v", err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	database, err := Open(context.Background(), Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	ctx := context.Background()
	version, err := database.SchemaVersion(ctx)
	if err != nil || version != 11 {
		t.Fatalf("schema version = %d, %v; want 11", version, err)
	}
	servers, err := database.ListServers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].ID != "local" || servers[0].Name != "local" ||
		servers[0].Mode != ServerModeLocal {
		t.Fatalf("seeded servers = %+v", servers)
	}
	project, err := database.GetProject(ctx, "prj_v9")
	if err != nil {
		t.Fatal(err)
	}
	if project.ServerID != "local" || project.ImageRef != "app:2" ||
		project.PreviousHealthyImageID != "sha256:checkpoint" {
		t.Fatalf("preserved project = %+v", project)
	}
	build, err := database.GetBuildConfig(ctx, "prj_v9")
	if err != nil {
		t.Fatal(err)
	}
	if len(build.Volumes) != 2 || build.Volumes[0] != "/data" || build.Volumes[1] != "/config" ||
		build.MemoryLimitMB != 128 || build.CPUCores != 0.5 {
		t.Fatalf("preserved build config = %+v", build)
	}
	deployment, err := database.GetDeployment(ctx, "dep_v9")
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status != DeployActive || deployment.ContainerID != "ctr_v9" || deployment.HostPort != 42000 {
		t.Fatalf("preserved deployment = %+v", deployment)
	}
	backupCfg, err := database.GetBackupConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !backupCfg.Enabled || backupCfg.Dir != "/srv/backups" || backupCfg.S3RetentionCount != 9 ||
		len(backupCfg.S3AccessKeyEnc) != 2 || string(backupCfg.S3AccessKeyEnc) != "\x01\x02" {
		t.Fatalf("preserved backup config = %+v", backupCfg)
	}
	samples, err := database.ListProjectMetrics(ctx, "prj_v9", time.Time{}, 10)
	if err != nil || len(samples) != 1 || samples[0].EventType != "sample" || samples[0].CPUPercent != 12.5 {
		t.Fatalf("preserved metrics = %+v err=%v", samples, err)
	}
	var foreignKeys int
	if err := database.Writer().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("writer foreign_keys = %d err=%v", foreignKeys, err)
	}
	if err := database.Reader().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("reader foreign_keys = %d err=%v", foreignKeys, err)
	}
	rows, err := database.Writer().QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		t.Fatal(err)
	}
	integrityOK := false
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if result == "ok" {
			integrityOK = true
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !integrityOK {
		t.Fatal("integrity_check did not report ok after migration")
	}
	fkRows, err := database.Writer().QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fkRows.Next() {
		var table string
		_ = fkRows.Scan(&table)
		fkRows.Close()
		t.Fatalf("foreign_key_check reported violation in %s", table)
	}
	fkRows.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if version, err := reopened.SchemaVersion(ctx); err != nil || version != 11 {
		t.Fatalf("reopened schema version = %d err=%v", version, err)
	}
	servers, err = reopened.ListServers(ctx)
	if err != nil || len(servers) != 1 || servers[0].ID != "local" {
		t.Fatalf("reopened local server not idempotent: %+v err=%v", servers, err)
	}
}
