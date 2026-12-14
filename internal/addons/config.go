// Package addons manages optional stateful database containers independently
// from the blue/green application deploy lifecycle.
package addons

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

var serviceNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// Default images and ports.
const (
	DefaultPostgresImage = "postgres:18-alpine"
	DefaultRedisImage    = "redis:8-alpine"
	DefaultMongoImage    = "mongo:8"
	PostgresPort         = 5432
	RedisPort            = 6379
	MongoPort            = 27017
)

// DefaultImage returns the engine's pinned default image.
func DefaultImage(engine string) string {
	switch engine {
	case db.ServicePostgres:
		return DefaultPostgresImage
	case db.ServiceRedis:
		return DefaultRedisImage
	case db.ServiceMongoDB:
		return DefaultMongoImage
	default:
		return ""
	}
}

// DefaultPort returns the engine's container port.
func DefaultPort(engine string) int {
	switch engine {
	case db.ServicePostgres:
		return PostgresPort
	case db.ServiceRedis:
		return RedisPort
	case db.ServiceMongoDB:
		return MongoPort
	default:
		return 0
	}
}

// ValidateEngine rejects unknown database engines.
func ValidateEngine(engine string) error {
	if DefaultImage(engine) == "" {
		return fmt.Errorf("addons: unsupported engine %q", engine)
	}
	return nil
}

// ValidateName enforces a Docker-safe, deterministic hostname component.
func ValidateName(name string) error {
	if !serviceNamePattern.MatchString(name) {
		return fmt.Errorf("addons: service name must match %s", serviceNamePattern)
	}
	return nil
}

// Hostname is the deterministic in-network service hostname.
func Hostname(name string) string { return "drydock-svc-" + name }

// ContainerName is the deterministic Docker container name.
func ContainerName(name string) string { return "drydock-svc-" + name }

// VolumeName is the persistent data volume name for a service.
func VolumeName(serviceID string) string {
	id := strings.TrimPrefix(serviceID, "svc_")
	return "drydock_svc_" + id + "_data"
}

// ConfigVolumeName is the persistent engine config volume (MongoDB).
func ConfigVolumeName(serviceID string) string {
	id := strings.TrimPrefix(serviceID, "svc_")
	return "drydock_svc_" + id + "_configdb"
}

// DataPath returns the engine-specific persistent mount path. Postgres 18+
// stores its cluster directly under /var/lib/postgresql; older releases use the
// /data subdirectory.
func DataPath(engine, image string) string {
	switch engine {
	case db.ServicePostgres:
		if postgresMajor(image) >= 18 {
			return "/var/lib/postgresql"
		}
		return "/var/lib/postgresql/data"
	case db.ServiceRedis:
		return "/data"
	case db.ServiceMongoDB:
		return "/data/db"
	default:
		return ""
	}
}

func postgresMajor(image string) int {
	ref := image
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		ref = ref[i+1:]
	}
	tag := ""
	if i := strings.LastIndex(ref, ":"); i >= 0 {
		tag = ref[i+1:]
	}
	if tag == "" || tag == "latest" {
		return 18
	}
	digits := tag
	for i, r := range tag {
		if r < '0' || r > '9' {
			digits = tag[:i]
			break
		}
	}
	major, err := strconv.Atoi(digits)
	if err != nil {
		return 18
	}
	return major
}

// StopTimeout gives MongoDB time to flush WiredTiger checkpoints.
func StopTimeout(engine string) time.Duration {
	if engine == db.ServiceMongoDB {
		return 60 * time.Second
	}
	return 10 * time.Second
}

// ContainerEnv returns the initialization environment for the database image.
// These values only initialize an empty data directory on first boot.
func ContainerEnv(engine, username, password, database string) []string {
	switch engine {
	case db.ServicePostgres:
		return []string{
			"POSTGRES_USER=" + username,
			"POSTGRES_PASSWORD=" + password,
			"POSTGRES_DB=" + database,
		}
	case db.ServiceMongoDB:
		return []string{
			"MONGO_INITDB_ROOT_USERNAME=" + username,
			"MONGO_INITDB_ROOT_PASSWORD=" + password,
		}
	default:
		return nil
	}
}

// ContainerCommand returns engine-specific command arguments.
func ContainerCommand(engine, password string, memoryLimitMB int64) []string {
	switch engine {
	case db.ServiceRedis:
		cmd := []string{"redis-server", "--appendonly", "yes", "--requirepass", password}
		if memoryLimitMB > 0 {
			cmd = append(cmd,
				"--maxmemory", fmt.Sprintf("%dmb", memoryLimitMB),
				"--maxmemory-policy", "allkeys-lru",
			)
		}
		return cmd
	case db.ServiceMongoDB:
		cmd := []string{"mongod"}
		if memoryLimitMB > 0 {
			cacheGB := math.Max(0.25, float64(memoryLimitMB)/1024/2)
			cmd = append(cmd, "--wiredTigerCacheSizeGB", strconv.FormatFloat(cacheGB, 'f', 2, 64))
		}
		return cmd
	default:
		return nil
	}
}

// AppEnv builds connection variables for an application. When canonical is
// true, the conventional DATABASE_URL / REDIS_URL / MONGO_URI names are used.
// Every service also gets SERVICE_<NAME>_* aliases so multiple services of the
// same engine can coexist.
func AppEnv(s *db.Service, password string, canonical bool) []string {
	if s == nil {
		return nil
	}
	host := Hostname(s.Name)
	port := DefaultPort(s.Engine)
	username := s.Username
	database := s.DatabaseName
	prefix := "SERVICE_" + strings.ToUpper(strings.ReplaceAll(s.Name, "-", "_"))
	var out []string
	add := func(keys ...string) { out = append(out, keys...) }
	scoped := func(key, value string) {
		add(prefix + "_" + key + "=" + value)
	}
	scoped("HOST", host)
	scoped("PORT", strconv.Itoa(port))
	scoped("PASSWORD", password)
	if username != "" {
		scoped("USER", username)
	}
	if database != "" {
		scoped("DB", database)
	}

	switch s.Engine {
	case db.ServicePostgres:
		u := url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword(username, password),
			Host:     net.JoinHostPort(host, strconv.Itoa(port)),
			Path:     "/" + database,
			RawQuery: "sslmode=disable",
		}
		scoped("URL", u.String())
		if canonical {
			add(
				"DATABASE_URL="+u.String(),
				"POSTGRES_HOST="+host,
				"POSTGRES_PORT="+strconv.Itoa(port),
				"POSTGRES_USER="+username,
				"POSTGRES_PASSWORD="+password,
				"POSTGRES_DB="+database,
			)
		}
	case db.ServiceRedis:
		u := url.URL{
			Scheme: "redis",
			User:   url.UserPassword("", password),
			Host:   net.JoinHostPort(host, strconv.Itoa(port)),
			Path:   "/0",
		}
		scoped("URL", u.String())
		if canonical {
			add(
				"REDIS_URL="+u.String(),
				"REDIS_HOST="+host,
				"REDIS_PORT="+strconv.Itoa(port),
				"REDIS_PASSWORD="+password,
				"REDIS_DB=0",
			)
		}
	case db.ServiceMongoDB:
		u := url.URL{
			Scheme:   "mongodb",
			User:     url.UserPassword(username, password),
			Host:     net.JoinHostPort(host, strconv.Itoa(port)),
			Path:     "/" + database,
			RawQuery: "authSource=admin",
		}
		scoped("URL", u.String())
		if canonical {
			add(
				"MONGO_URI="+u.String(),
				"MONGO_HOST="+host,
				"MONGO_PORT="+strconv.Itoa(port),
				"MONGO_USER="+username,
				"MONGO_PASSWORD="+password,
				"MONGO_DB="+database,
			)
		}
	}
	return out
}

// ServiceSpec builds the Docker spec for a database service.
func ServiceSpec(s *db.Service, password, network string) docker.ServiceSpec {
	memoryBytes := s.MemoryLimitMB << 20
	nano := int64(math.Round(s.CPUCores * 1_000_000_000))
	spec := docker.ServiceSpec{
		ServiceID:     s.ID,
		Name:          ContainerName(s.Name),
		Image:         s.Image,
		Env:           ContainerEnv(s.Engine, s.Username, password, s.DatabaseName),
		Cmd:           ContainerCommand(s.Engine, password, s.MemoryLimitMB),
		Labels:        map[string]string{"drydock.engine": s.Engine, "drydock.volume": s.VolumeName},
		NetworkName:   network,
		VolumeName:    s.VolumeName,
		VolumeTarget:  DataPath(s.Engine, s.Image),
		ContainerPort: DefaultPort(s.Engine),
		ExposePort:    s.ExposePort,
		MemoryBytes:   memoryBytes,
		NanoCPUs:      nano,
		PidsLimit:     s.PidsLimit,
		StopTimeout:   StopTimeout(s.Engine),
	}
	if s.Engine == db.ServiceMongoDB {
		spec.ConfigVolumeName = ConfigVolumeName(s.ID)
		spec.ConfigVolumeTarget = "/data/configdb"
	}
	return spec
}

// BackupCommand returns the command and environment for a logical backup.
func BackupCommand(s *db.Service, password string) ([]string, []string) {
	switch s.Engine {
	case db.ServicePostgres:
		return []string{"pg_dump", "-U", s.Username, "-Fc", s.DatabaseName},
			[]string{"PGPASSWORD=" + password}
	case db.ServiceMongoDB:
		return []string{
			"mongodump", "--username", s.Username, "--password", password,
			"--authenticationDatabase", "admin", "--archive", "--gzip",
		}, nil
	default:
		return nil, nil
	}
}

// RestoreCommand returns the command and environment for a logical restore.
func RestoreCommand(s *db.Service, password string) ([]string, []string) {
	switch s.Engine {
	case db.ServicePostgres:
		return []string{
			"pg_restore", "-U", s.Username, "-d", s.DatabaseName,
			"--clean", "--if-exists", "--no-owner",
		}, []string{"PGPASSWORD=" + password}
	case db.ServiceMongoDB:
		return []string{
			"mongorestore", "--username", s.Username, "--password", password,
			"--authenticationDatabase", "admin", "--archive", "--gzip",
		}, nil
	default:
		return nil, nil
	}
}

// RedisSaveCommand triggers an AOF/RDB persist before archiving /data.
func RedisSaveCommand(password string) []string {
	return []string{"redis-cli", "-a", password, "--no-auth-warning", "BGSAVE"}
}
