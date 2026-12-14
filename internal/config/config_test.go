package config_test

import (
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	for _, key := range []string{"DRYDOCK_DATA_DIR", "DRYDOCK_DB", "DRYDOCK_REPOS_DIR", "DRYDOCK_MASTER_KEY", "DRY_DOCK_MASTER_KEY", "DRYDOCK_CADDY_ADMIN", "DRYDOCK_LISTEN", "DRYDOCK_TOML", "DRYDOCK_BUILD_MEMORY_MB"} {
		t.Setenv(key, "")
	}
	cfg := config.Load()
	if cfg.DataDir != "/var/lib/drydock" {
		t.Fatalf("DataDir = %q", cfg.DataDir)
	}
	if cfg.MasterKeyPath != "/etc/drydock/master.key" {
		t.Fatalf("MasterKeyPath = %q", cfg.MasterKeyPath)
	}
	if cfg.CaddySocket != "/run/caddy/admin.sock" {
		t.Fatalf("CaddySocket = %q", cfg.CaddySocket)
	}
	if cfg.ListenAddr != ":8080" {
		t.Fatalf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.BuildMemoryMB != 768 {
		t.Fatalf("BuildMemoryMB = %d", cfg.BuildMemoryMB)
	}
}

func TestEnvironmentOverrides(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DRYDOCK_DATA_DIR", dir)
	t.Setenv("DRYDOCK_LISTEN", "127.0.0.1:9000")
	t.Setenv("DRYDOCK_MASTER_KEY", filepath.Join(dir, "master.key"))
	cfg := config.Load()
	if cfg.DataDir != dir {
		t.Fatalf("DataDir = %q", cfg.DataDir)
	}
	if cfg.DBPath != filepath.Join(dir, "drydock.db") {
		t.Fatalf("DBPath = %q", cfg.DBPath)
	}
	if cfg.ListenAddr != "127.0.0.1:9000" {
		t.Fatalf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.MasterKeyPath != filepath.Join(dir, "master.key") {
		t.Fatalf("MasterKeyPath = %q", cfg.MasterKeyPath)
	}
}

func TestMasterKeyAliasAndBuildMemory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DRYDOCK_MASTER_KEY", "")
	t.Setenv("DRY_DOCK_MASTER_KEY", filepath.Join(dir, "dry.key"))
	t.Setenv("DRYDOCK_BUILD_MEMORY_MB", "1536")
	cfg := config.Load()
	if cfg.MasterKeyPath != filepath.Join(dir, "dry.key") {
		t.Fatalf("MasterKeyPath = %q", cfg.MasterKeyPath)
	}
	if cfg.BuildMemoryMB != 1536 {
		t.Fatalf("BuildMemoryMB = %d", cfg.BuildMemoryMB)
	}
}

func TestEnsureDirs(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		DataDir:       filepath.Join(dir, "data"),
		DBPath:        filepath.Join(dir, "data", "db", "drydock.db"),
		ReposDir:      filepath.Join(dir, "data", "repos"),
		MasterKeyPath: filepath.Join(dir, "data", "master.key"),
		TOMLPath:      filepath.Join(dir, "data", "drydock.toml"),
		ListenAddr:    ":8080",
		CaddySocket:   filepath.Join(dir, "admin.sock"),
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
}
