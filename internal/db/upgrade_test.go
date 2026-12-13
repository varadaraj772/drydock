package db_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestEnvKeyMetadataBackfillOnUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drydock.db")
	ctx := context.Background()

	first, err := db.Open(ctx, db.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	p, err := first.CreateProject(ctx, "Upgrade", "upgrade", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.PutEnvVar(ctx, p.ID, "LEGACY_KEY", []byte{1, 2, 3}, true); err != nil {
		t.Fatal(err)
	}
	// Simulate a Milestone 1 database before migration 2 existed.
	if _, err := first.Writer().ExecContext(ctx, `DROP TABLE env_key_metadata`); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Writer().ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := db.Open(ctx, db.Options{Path: path})
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer second.Close()
	version, _ := second.SchemaVersion(ctx)
	if version != 2 {
		t.Fatalf("schema version = %d", version)
	}
	keys, err := second.ListEnvKeys(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "LEGACY_KEY" || !keys[0].IsBuildTime {
		t.Fatalf("backfilled keys = %+v", keys)
	}
}
