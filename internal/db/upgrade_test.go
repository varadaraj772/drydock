package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigrationsFromV1 builds a genuine version 1 database, applies the v2
// backfill, then lets Open run the v3 auth and v4 reliability migrations.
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
	if _, err := raw.Exec(`INSERT INTO project_build_configs
		(project_id, memory_bytes, nano_cpus, updated_at)
		VALUES ('prj_legacy', 1073741824, 2000000000, ?)`, now); err != nil {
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
	if version != 4 {
		t.Fatalf("schema version = %d, want 4", version)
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
	build, err := database.GetBuildConfig(context.Background(), "prj_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if build.MemoryLimitMB != 1024 || build.CPUCores != 2 || build.PidsLimit != 0 {
		t.Fatalf("backfilled resource limits = %+v", build)
	}
}
