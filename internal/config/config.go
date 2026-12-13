// Package config resolves Drydock's filesystem and listener defaults.
package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// Config holds all instance paths. Every value can be overridden with an
// environment variable; CLI flags take precedence over both.
type Config struct {
	DataDir        string
	DBPath         string
	ReposDir       string
	MasterKeyPath  string
	CaddySocket    string
	ListenAddr     string
	TOMLPath       string
	SetupTokenFile string
	SetupToken     string
	PublicURL      string
	RailpackBin    string
}

// Load returns defaults with environment overrides applied.
func Load() Config {
	dataDir := env("DRYDOCK_DATA_DIR", "/var/lib/drydock")
	c := Config{
		DataDir:        dataDir,
		DBPath:         env("DRYDOCK_DB", filepath.Join(dataDir, "drydock.db")),
		ReposDir:       env("DRYDOCK_REPOS_DIR", filepath.Join(dataDir, "repos")),
		MasterKeyPath:  env("DRYDOCK_MASTER_KEY", "/etc/drydock/master.key"),
		CaddySocket:    env("DRYDOCK_CADDY_ADMIN", "/run/caddy/admin.sock"),
		ListenAddr:     env("DRYDOCK_LISTEN", ":8080"),
		TOMLPath:       env("DRYDOCK_TOML", filepath.Join(dataDir, "drydock.toml")),
		SetupTokenFile: env("DRYDOCK_SETUP_TOKEN_FILE", filepath.Join(dataDir, "setup-token")),
		SetupToken:     os.Getenv("DRYDOCK_SETUP_TOKEN"),
		PublicURL:      os.Getenv("DRYDOCK_PUBLIC_URL"),
		RailpackBin:    env("DRYDOCK_RAILPACK", "railpack"),
	}
	return c
}

// Validate catches obviously broken paths.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return fmt.Errorf("config: database path is empty")
	}
	if c.MasterKeyPath == "" {
		return fmt.Errorf("config: master key path is empty")
	}
	if c.ListenAddr == "" {
		return fmt.Errorf("config: listen address is empty")
	}
	return nil
}

// EnsureDirs creates the data and repository directories with 0700.
func (c Config) EnsureDirs() error {
	for _, dir := range []string{c.DataDir, c.ReposDir, filepath.Dir(c.DBPath), filepath.Dir(c.TOMLPath)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("config: create %s: %w", dir, err)
		}
	}
	return nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
