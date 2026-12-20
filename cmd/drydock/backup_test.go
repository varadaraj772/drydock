package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

func TestBackupListAndPruneCommands(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(backupDir, "drydock-20261216T100000.000000000Z.db")
	newer := filepath.Join(backupDir, "drydock-20261216T110000.000000000Z.db")
	serviceFile := filepath.Join(backupDir, "drydock-20261216T110000.000000000Z-primary.dump")
	for _, path := range []string{older, newer, serviceFile} {
		if err := os.WriteFile(path, []byte("backup"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{DataDir: dir, DBPath: dbPath, BackupDir: backupDir}
	if err := backupCmd(cfg, []string{"list"}); err != nil {
		t.Fatalf("backup list: %v", err)
	}
	if err := backupCmd(cfg, []string{"prune", "--keep", "1"}); err != nil {
		t.Fatalf("backup prune: %v", err)
	}
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Fatalf("older backup still exists: %v", err)
	}
	for _, path := range []string{newer, serviceFile} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("newest backup set incomplete: %v", err)
		}
	}
	if err := backupCmd(cfg, []string{"prune", "--keep", "0"}); err == nil {
		t.Fatal("prune --keep 0 accepted")
	}
}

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

func TestBackupRejectsPositionalArguments(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dir, DBPath: dbPath, MasterKeyPath: filepath.Join(dir, "master.key")}
	for _, args := range [][]string{
		{"run"},
		{"--out", filepath.Join(dir, "custom.db"), "run"},
	} {
		err := backupCmd(cfg, args)
		if err == nil || !strings.Contains(err.Error(), "unexpected argument") ||
			!strings.Contains(err.Error(), "drydock backup") {
			t.Fatalf("backup args %v error = %v, want clear usage error", args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "drydock-backup.db")); !os.IsNotExist(err) {
		t.Fatalf("rejected backup command created default snapshot: %v", err)
	}
	if err := backupCmd(cfg, []string{"list", "extra"}); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("backup list extra error = %v", err)
	}
	if err := backupCmd(cfg, []string{"prune", "--keep", "1", "extra"}); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("backup prune extra error = %v", err)
	}
}
