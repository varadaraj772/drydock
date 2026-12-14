package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

func TestBackupAndSnapshotRestoreCommands(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.db")
	source, err := db.Open(context.Background(), db.Options{Path: sourcePath})
	if err != nil {
		t.Fatal(err)
	}
	project, err := source.CreateProject(context.Background(), "CLI", "cli", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	snapshot := filepath.Join(dir, "backup.db")
	cfg := config.Config{DataDir: dir, DBPath: sourcePath, MasterKeyPath: filepath.Join(dir, "master.key")}
	if err := backupCmd(cfg, []string{"--out", snapshot}); err != nil {
		t.Fatalf("backup command: %v", err)
	}
	if err := db.ValidateBackup(context.Background(), snapshot); err != nil {
		t.Fatalf("validate backup: %v", err)
	}

	targetPath := filepath.Join(dir, "target.db")
	cfg.DBPath = targetPath
	if err := restoreCmd(cfg, []string{"--snapshot", snapshot}); err != nil {
		t.Fatalf("restore command: %v", err)
	}
	restored, err := db.Open(context.Background(), db.Options{Path: targetPath})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := restored.GetProject(context.Background(), project.ID); err != nil {
		t.Fatalf("restored project missing: %v", err)
	}
}
