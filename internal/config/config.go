// Package config resolves Drydock's filesystem and listener defaults.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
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
	BuildMemoryMB  int64

	BackupEnabled         bool
	BackupInterval        string
	BackupDir             string
	BackupRetention       int
	BackupIncludeServices bool
	S3Enabled             bool
	S3Endpoint            string
	S3Region              string
	S3Bucket              string
	S3Prefix              string
	S3AccessKey           string
	S3SecretKey           string
	S3Retention           int
	S3ForcePathStyle      bool
	MetricsInterval       time.Duration
}

// Load returns defaults with environment overrides applied.
func Load() Config {
	dataDir := env("DRYDOCK_DATA_DIR", "/var/lib/drydock")
	c := Config{
		DataDir:        dataDir,
		DBPath:         env("DRYDOCK_DB", filepath.Join(dataDir, "drydock.db")),
		ReposDir:       env("DRYDOCK_REPOS_DIR", filepath.Join(dataDir, "repos")),
		MasterKeyPath:  masterKeyPath(),
		CaddySocket:    env("DRYDOCK_CADDY_ADMIN", "/run/caddy/admin.sock"),
		ListenAddr:     env("DRYDOCK_LISTEN", ":8080"),
		TOMLPath:       env("DRYDOCK_TOML", filepath.Join(dataDir, "drydock.toml")),
		SetupTokenFile: env("DRYDOCK_SETUP_TOKEN_FILE", filepath.Join(dataDir, "setup-token")),
		SetupToken:     os.Getenv("DRYDOCK_SETUP_TOKEN"),
		PublicURL:      os.Getenv("DRYDOCK_PUBLIC_URL"),
		RailpackBin:    env("DRYDOCK_RAILPACK", "railpack"),
		BuildMemoryMB:  intEnv("DRYDOCK_BUILD_MEMORY_MB", 768),

		BackupEnabled:         boolEnv("DRYDOCK_BACKUP_ENABLED", false),
		BackupInterval:        env("DRYDOCK_BACKUP_INTERVAL", "24h"),
		BackupDir:             env("DRYDOCK_BACKUP_DIR", filepath.Join(dataDir, "backups")),
		BackupRetention:       int(positiveIntEnv("DRYDOCK_BACKUP_RETENTION", 7)),
		BackupIncludeServices: boolEnv("DRYDOCK_BACKUP_INCLUDE_SERVICES", true),
		S3Enabled:             boolEnv("DRYDOCK_S3_ENABLED", false),
		S3Endpoint:            env("DRYDOCK_S3_ENDPOINT", ""),
		S3Region:              env("DRYDOCK_S3_REGION", "auto"),
		S3Bucket:              env("DRYDOCK_S3_BUCKET", ""),
		S3Prefix:              env("DRYDOCK_S3_PREFIX", "drydock/"),
		S3AccessKey:           os.Getenv("DRYDOCK_S3_ACCESS_KEY"),
		S3SecretKey:           os.Getenv("DRYDOCK_S3_SECRET_KEY"),
		S3Retention:           int(positiveIntEnv("DRYDOCK_S3_RETENTION", 14)),
		S3ForcePathStyle:      boolEnv("DRYDOCK_S3_FORCE_PATH_STYLE", false),
		MetricsInterval:       durationEnv("DRYDOCK_METRICS_INTERVAL", 60*time.Second),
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
	dirs := []string{c.DataDir, c.ReposDir, filepath.Dir(c.DBPath), filepath.Dir(c.TOMLPath)}
	if c.BackupDir != "" {
		dirs = append(dirs, c.BackupDir)
	}
	for _, dir := range dirs {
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

func masterKeyPath() string {
	if v := os.Getenv("DRY_DOCK_MASTER_KEY"); v != "" {
		return v
	}
	return env("DRYDOCK_MASTER_KEY", "/etc/drydock/master.key")
}

func intEnv(key string, fallback int64) int64 {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 {
		return fallback
	}
	return parsed
}

func positiveIntEnv(key string, fallback int64) int64 {
	value := intEnv(key, fallback)
	if value <= 0 {
		return fallback
	}
	return value
}

func boolEnv(key string, fallback bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}
