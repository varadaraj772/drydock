package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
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
	if version != 7 {
		t.Fatalf("schema version = %d, want 7", version)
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
	for _, table := range []string{"services", "app_service_links", "backup_config", "backup_runs", "project_metrics"} {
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
	} {
		if _, err := database.Writer().Exec(query); err != nil {
			t.Fatalf("missing migration column for %q: %v", query, err)
		}
	}
}
