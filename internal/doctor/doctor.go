// Package doctor evaluates host and daemon pre-flight checks.
package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

// Default disk pressure thresholds used by doctor.
const (
	DefaultMinFreeDiskBytes    = uint64(2 << 30)
	DefaultReclaimableCapBytes = uint64(5 << 30)
)

// Status values used by every check.
const (
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusFail = "fail"
	StatusInfo = "info"
)

// Check is one diagnostic result.
type Check struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Status   string `json:"status"`
	Message  string `json:"message"`
	Critical bool   `json:"critical"`
}

// Report is the complete doctor result.
type Report struct {
	Version          string    `json:"version"`
	GeneratedAt      time.Time `json:"generated_at"`
	Checks           []Check   `json:"checks"`
	CriticalFailures int       `json:"critical_failures"`
	OK               bool      `json:"ok"`
}

type memoryStats struct {
	Total     uint64
	Available uint64
	SwapTotal uint64
	SwapFree  uint64
}

// DockerProbe is the Docker surface used by doctor.
type DockerProbe interface {
	Ping(context.Context) error
	ServerVersion(context.Context) (string, string, error)
}

// CaddyProbe is the Caddy admin surface used by doctor.
type CaddyProbe interface {
	Ping(context.Context) error
}

// Options wires doctor to the current process and optional probes.
type Options struct {
	Config              config.Config
	Docker              DockerProbe
	Caddy               CaddyProbe
	DockerSocket        string
	ServiceUser         string
	Version             string
	MinFreeDiskBytes    uint64
	ReclaimableCapBytes uint64
}

// DefaultDockerSocket derives the local Unix socket path from DOCKER_HOST.
func DefaultDockerSocket() string {
	host := os.Getenv("DOCKER_HOST")
	if strings.HasPrefix(host, "unix://") {
		return strings.TrimPrefix(host, "unix://")
	}
	return "/var/run/docker.sock"
}

// Run evaluates all checks. It never mutates the host.
func Run(ctx context.Context, opts Options) Report {
	report := Report{Version: opts.Version, GeneratedAt: time.Now().UTC()}
	add := func(check Check) {
		report.Checks = append(report.Checks, check)
		if check.Critical && check.Status == StatusFail {
			report.CriticalFailures++
		}
	}

	dockerSocket := opts.DockerSocket
	if dockerSocket == "" {
		dockerSocket = DefaultDockerSocket()
	}
	if os.Getenv("DOCKER_HOST") != "" && !strings.HasPrefix(os.Getenv("DOCKER_HOST"), "unix://") {
		add(Check{ID: "docker.socket", Label: "Docker socket", Status: StatusInfo,
			Message: "Docker is configured over TCP; socket permissions are not applicable"})
	} else {
		check, _ := socketCheck("docker.socket", "Docker socket", dockerSocket)
		add(check)
	}
	if opts.Docker == nil {
		add(Check{ID: "docker.daemon", Label: "Docker daemon", Status: StatusFail, Critical: true,
			Message: "Docker client is not configured"})
	} else {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := opts.Docker.Ping(pingCtx)
		cancel()
		if err != nil {
			add(Check{ID: "docker.daemon", Label: "Docker daemon", Status: StatusFail, Critical: true,
				Message: err.Error()})
		} else {
			add(Check{ID: "docker.daemon", Label: "Docker daemon", Status: StatusOK, Message: "reachable"})
			versionCtx, versionCancel := context.WithTimeout(ctx, 5*time.Second)
			apiVersion, serverVersion, err := opts.Docker.ServerVersion(versionCtx)
			versionCancel()
			if err != nil {
				add(Check{ID: "docker.version", Label: "Docker API version", Status: StatusWarn, Message: err.Error()})
			} else {
				add(Check{ID: "docker.version", Label: "Docker API version", Status: StatusInfo,
					Message: fmt.Sprintf("server %s, API %s", serverVersion, apiVersion)})
			}
		}
	}

	caddyCheck, _ := socketCheck("caddy.socket", "Caddy admin socket", opts.Config.CaddySocket)
	add(caddyCheck)
	serviceUser := strings.TrimSpace(opts.ServiceUser)
	if serviceUser == "" {
		serviceUser = "drydock"
	}
	add(caddySocketAccessCheck(opts.Config.CaddySocket, serviceUser))
	if opts.Caddy == nil {
		add(Check{ID: "caddy.api", Label: "Caddy admin API", Status: StatusFail, Critical: true,
			Message: "Caddy admin client is not configured"})
	} else {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := opts.Caddy.Ping(pingCtx)
		cancel()
		if err != nil {
			add(Check{ID: "caddy.api", Label: "Caddy admin API", Status: StatusFail, Critical: true,
				Message: err.Error()})
		} else {
			add(Check{ID: "caddy.api", Label: "Caddy admin API", Status: StatusOK, Message: "reachable"})
		}
	}

	if stats, err := hostMemory(); err != nil {
		add(Check{ID: "host.memory", Label: "Host memory", Status: StatusWarn, Message: err.Error()})
	} else {
		status := StatusOK
		if stats.Available > 0 && stats.Available < 256<<20 {
			status = StatusWarn
		}
		add(Check{ID: "host.memory", Label: "Host memory", Status: status,
			Message: fmt.Sprintf("total %s, available %s", formatBytes(stats.Total), formatBytes(stats.Available))})
		add(Check{ID: "host.swap", Label: "Host swap", Status: StatusInfo,
			Message: fmt.Sprintf("total %s, free %s", formatBytes(stats.SwapTotal), formatBytes(stats.SwapFree))})
	}

	add(diskCheck("disk.root", "Root filesystem", "/"))
	dataDir := opts.Config.DataDir
	if dataDir == "" {
		dataDir = filepath.Dir(opts.Config.DBPath)
	}
	if info, err := os.Stat(dataDir); err != nil {
		add(Check{ID: "disk.data", Label: "Data filesystem", Status: StatusWarn,
			Message: fmt.Sprintf("data directory %s does not exist yet", dataDir)})
	} else if !info.IsDir() {
		add(Check{ID: "disk.data", Label: "Data filesystem", Status: StatusFail, Critical: true,
			Message: fmt.Sprintf("%s is not a directory", dataDir)})
	} else {
		add(diskCheck("disk.data", "Data filesystem", dataDir))
	}
	if probe, ok := opts.Docker.(interface {
		DiskUsageReport(context.Context) (docker.DiskUsageReport, error)
	}); ok && opts.Docker != nil {
		usageCtx, usageCancel := context.WithTimeout(ctx, 10*time.Second)
		usage, usageErr := probe.DiskUsageReport(usageCtx)
		usageCancel()
		if usageErr != nil {
			add(Check{ID: "disk.docker", Label: "Docker disk usage", Status: StatusWarn,
				Message: usageErr.Error()})
		} else {
			minFree := opts.MinFreeDiskBytes
			if minFree == 0 {
				minFree = DefaultMinFreeDiskBytes
			}
			reclaimableCap := opts.ReclaimableCapBytes
			if reclaimableCap == 0 {
				reclaimableCap = DefaultReclaimableCapBytes
			}
			check := Check{ID: "disk.docker", Label: "Docker disk usage", Status: StatusOK}
			message := fmt.Sprintf("images %s, reclaimable %s, %d dangling images",
				formatBytes(uint64(max64(usage.TotalImageBytes))),
				formatBytes(uint64(max64(usage.ReclaimableBytes))),
				usage.DanglingImages)
			diskPath := dataDir
			if info, err := os.Stat(diskPath); err != nil || !info.IsDir() {
				diskPath = "/"
			}
			if free, err := diskFreeBytes(diskPath); err == nil {
				message += fmt.Sprintf(", %s free on %s", formatBytes(free), diskPath)
				if free < minFree {
					check.Status = StatusWarn
					message += fmt.Sprintf(" (below %s free threshold)", formatBytes(minFree))
				}
			}
			if usage.ReclaimableBytes > int64(reclaimableCap) {
				check.Status = StatusWarn
				message += fmt.Sprintf(" (reclaimable above %s cap)", formatBytes(reclaimableCap))
			}
			check.Message = message
			add(check)
		}
	}

	add(masterKeyCheck(opts.Config.MasterKeyPath))

	dbPath := opts.Config.DBPath
	if info, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			add(Check{ID: "sqlite.file", Label: "SQLite database", Status: StatusWarn,
				Message: fmt.Sprintf("%s does not exist yet", dbPath)})
		} else {
			add(Check{ID: "sqlite.file", Label: "SQLite database", Status: StatusFail, Critical: true, Message: err.Error()})
		}
	} else if !info.Mode().IsRegular() {
		add(Check{ID: "sqlite.file", Label: "SQLite database", Status: StatusFail, Critical: true,
			Message: fmt.Sprintf("%s is not a regular file", dbPath)})
	} else if health, err := db.Inspect(ctx, dbPath); err != nil {
		add(Check{ID: "sqlite.integrity", Label: "SQLite integrity", Status: StatusFail, Critical: true, Message: err.Error()})
	} else {
		add(Check{ID: "sqlite.file", Label: "SQLite database", Status: StatusOK, Message: "readable"})
		walStatus := StatusOK
		if !strings.EqualFold(health.JournalMode, "wal") {
			walStatus = StatusWarn
		}
		add(Check{ID: "sqlite.wal", Label: "SQLite journal mode", Status: walStatus, Message: health.JournalMode})
		integrityStatus := StatusOK
		if !strings.EqualFold(health.Integrity, "ok") {
			integrityStatus = StatusFail
		}
		add(Check{ID: "sqlite.integrity", Label: "SQLite integrity", Status: integrityStatus,
			Critical: integrityStatus == StatusFail, Message: health.Integrity})
		add(Check{ID: "sqlite.schema", Label: "SQLite schema", Status: StatusInfo,
			Message: fmt.Sprintf("version %d", health.SchemaVersion)})
		add(backupCheck(health))
		add(backupUploadCheck(health))
	}

	if opts.Version != "" {
		add(Check{ID: "build", Label: "Drydock version", Status: StatusInfo, Message: opts.Version})
	}
	report.OK = report.CriticalFailures == 0
	return report
}

func socketCheck(id, label, path string) (Check, bool) {
	check := Check{ID: id, Label: label, Critical: true}
	if path == "" {
		check.Status = StatusFail
		check.Message = "socket path is empty"
		return check, false
	}
	info, err := os.Stat(path)
	if err != nil {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s: %v", path, err)
		return check, false
	}
	if info.Mode()&os.ModeSocket == 0 {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is not a Unix socket", path)
		return check, false
	}
	if !pathAccess(path, accessRead|accessWrite) {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is not readable and writable", path)
		return check, false
	}
	mode := info.Mode().Perm()
	if mode&0o007 != 0 {
		check.Status = StatusWarn
		check.Message = fmt.Sprintf("%s mode %04o permits world access", path, mode)
		return check, true
	}
	check.Status = StatusOK
	check.Message = fmt.Sprintf("%s (mode %04o)", path, mode)
	return check, true
}

func diskCheck(id, label, path string) Check {
	free, err := diskFreeBytes(path)
	if err != nil {
		return Check{ID: id, Label: label, Status: StatusWarn, Message: err.Error()}
	}
	status := StatusOK
	if free < 2<<30 {
		status = StatusWarn
	}
	return Check{ID: id, Label: label, Status: status,
		Message: fmt.Sprintf("%s free on %s", formatBytes(free), path)}
}

func backupCheck(health db.Health) Check {
	check := Check{ID: "backup.schedule", Label: "Scheduled backups"}
	if !health.BackupConfigured {
		check.Status = StatusInfo
		check.Message = "not configured"
		return check
	}
	if !health.BackupEnabled {
		check.Status = StatusInfo
		if health.BackupLastStatus == "" {
			check.Message = "disabled"
		} else {
			check.Message = fmt.Sprintf("disabled; last run %s at %s", health.BackupLastStatus, health.BackupLastRunAt)
		}
		return check
	}
	switch health.BackupLastStatus {
	case "success":
		check.Status = StatusOK
		check.Message = fmt.Sprintf("last run succeeded at %s", health.BackupLastRunAt)
	case "failed":
		check.Status = StatusWarn
		check.Message = fmt.Sprintf("last run failed at %s: %s", health.BackupLastRunAt, health.BackupLastError)
	default:
		check.Status = StatusWarn
		check.Message = "enabled; no backup run recorded yet"
	}
	return check
}

func backupUploadCheck(health db.Health) Check {
	check := Check{ID: "backup.s3", Label: "Off-site backup upload"}
	if !health.BackupConfigured || !health.BackupS3Enabled {
		check.Status = StatusInfo
		check.Message = "off-site S3 backup disabled"
		return check
	}
	switch health.BackupUploadStatus {
	case "success":
		check.Status = StatusOK
		if health.BackupRemoteKey != "" {
			check.Message = fmt.Sprintf("last upload succeeded: %s", health.BackupRemoteKey)
		} else {
			check.Message = "last upload succeeded"
		}
	case "failed":
		check.Status = StatusWarn
		if health.BackupUploadError != "" {
			check.Message = fmt.Sprintf("last upload failed: %s", health.BackupUploadError)
		} else {
			check.Message = "last upload failed"
		}
	case "":
		check.Status = StatusWarn
		check.Message = "enabled; no S3 upload recorded yet"
	default:
		check.Status = StatusInfo
		check.Message = fmt.Sprintf("last upload status %s", health.BackupUploadStatus)
	}
	return check
}

func max64(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}

func masterKeyCheck(path string) Check {
	check := Check{ID: "master.key", Label: "Master encryption key", Critical: true}
	if path == "" {
		check.Status = StatusFail
		check.Message = "master key path is empty"
		return check
	}
	info, err := os.Stat(path)
	if err != nil {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s: %v", path, err)
		return check
	}
	if !info.Mode().IsRegular() {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is not a regular file", path)
		return check
	}
	if info.Size() != 32 {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is %d bytes, want 32", path, info.Size())
		return check
	}
	if info.Mode().Perm()&0o077 != 0 {
		check.Status = StatusWarn
		check.Message = fmt.Sprintf("%s mode %04o is broader than 0600", path, info.Mode().Perm())
		return check
	}
	check.Status = StatusOK
	check.Message = fmt.Sprintf("%s (32 bytes, mode %04o)", path, info.Mode().Perm())
	return check
}

func formatBytes(bytes uint64) string {
	const (
		kb = 1 << 10
		mb = 1 << 20
		gb = 1 << 30
	)
	switch {
	case bytes >= gb:
		return fmt.Sprintf("%.1f GB", float64(bytes)/gb)
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/mb)
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/kb)
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}
