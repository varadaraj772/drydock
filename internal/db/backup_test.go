package db_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestBackupWhileDatabaseOpen(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Backup Demo", "backup-demo", "https://example.com/repo.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}

	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	size, err := db.Backup(ctx, d.Path(), snapshot)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if size <= 0 {
		t.Fatalf("backup size = %d", size)
	}
	if info, err := os.Stat(snapshot); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := db.ValidateBackup(ctx, snapshot); err != nil {
		t.Fatalf("validate snapshot: %v", err)
	}

	restored, err := db.Open(ctx, db.Options{Path: snapshot})
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer restored.Close()
	got, err := restored.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatalf("read snapshot project: %v", err)
	}
	if got.Slug != "backup-demo" {
		t.Fatalf("snapshot project = %+v", got)
	}
}

func TestBackupRefusesExistingDestination(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(out, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Backup(ctx, d.Path(), out); err == nil {
		t.Fatal("backup overwrote an existing destination")
	}
}

func TestRestoreValidatesAndReplacesDatabase(t *testing.T) {
	source := openTestDB(t)
	ctx := context.Background()
	project, err := source.CreateProject(ctx, "Source", "source", "https://example.com/source.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := db.Backup(ctx, source.Path(), snapshot); err != nil {
		t.Fatal(err)
	}

	targetPath := filepath.Join(t.TempDir(), "target.db")
	target, err := db.Open(ctx, db.Options{Path: targetPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.CreateProject(ctx, "Old", "old", "https://example.com/old.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}

	if err := db.Restore(ctx, snapshot, targetPath); err != nil {
		t.Fatalf("restore: %v", err)
	}
	restored, err := db.Open(ctx, db.Options{Path: targetPath})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := restored.GetProject(ctx, project.ID); err != nil {
		t.Fatalf("restored project missing: %v", err)
	}
	if _, err := restored.GetProjectBySlug(ctx, "old"); err == nil {
		t.Fatal("target database was not replaced")
	}
}

func TestRestoreRejectsCorruptSnapshotAndLeavesTarget(t *testing.T) {
	ctx := context.Background()
	targetPath := filepath.Join(t.TempDir(), "target.db")
	target, err := db.Open(ctx, db.Options{Path: targetPath})
	if err != nil {
		t.Fatal(err)
	}
	project, err := target.CreateProject(ctx, "Keep", "keep", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}

	bad := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(bad, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.Restore(ctx, bad, targetPath); err == nil {
		t.Fatal("restore accepted a corrupt snapshot")
	}

	opened, err := db.Open(ctx, db.Options{Path: targetPath})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if _, err := opened.GetProject(ctx, project.ID); err != nil {
		t.Fatalf("target changed after rejected restore: %v", err)
	}
}
