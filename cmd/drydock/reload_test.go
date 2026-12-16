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

func TestReloadCommandMissingLocalImage(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateProject(context.Background(), "CLI Reload", "cli-reload", "", "main", ""); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath,
		CaddySocket: filepath.Join(dir, "caddy.sock"),
	}
	err = reloadCmd(cfg, []string{"cli-reload"})
	if err == nil || !strings.Contains(err.Error(), "no active or checkpointed local image") {
		t.Fatalf("reload error = %v", err)
	}
}
