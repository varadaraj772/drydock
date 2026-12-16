// Package backup runs scheduled SQLite and database add-on backups with
// deterministic retention pruning.
package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

const (
	// DefaultInterval is used when no interval is configured.
	DefaultInterval = "24h"
	// DefaultRetention is the number of newest backup sets kept by default.
	DefaultRetention = 7
	// DefaultTick is how often the scheduler checks whether a backup is due.
	DefaultTick = 30 * time.Second
	stampLayout = "20060102T150405.000000000Z"
	stampLen    = len("20060102T150405.000000000Z")
	filePrefix  = "drydock-"
)

// ServiceProvider is the database add-on surface used for native dumps.
type ServiceProvider interface {
	List(ctx context.Context) ([]db.Service, error)
	Status(ctx context.Context, service *db.Service) addons.Status
	Backup(ctx context.Context, service *db.Service, outPath string) (int64, error)
}

// Snapshot describes one file in the backup directory.
type Snapshot struct {
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Kind      string    `json:"kind"`
	Service   string    `json:"service,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// Result summarizes one scheduled-format backup run.
type Result struct {
	Run          db.BackupRun `json:"run"`
	SnapshotPath string       `json:"snapshot_path"`
	SnapshotSize int64        `json:"snapshot_size"`
	ServiceFiles int          `json:"service_files"`
	Pruned       int          `json:"pruned"`
}

// ScheduleInput is an API/CLI schedule update.
type ScheduleInput struct {
	Enabled         *bool
	Interval        *string
	Dir             *string
	RetentionCount  *int
	IncludeServices *bool
}

// Manager owns scheduled backups and retention.
type Manager struct {
	DB       *db.DB
	Services ServiceProvider
	Defaults db.BackupConfig
	Logger   *slog.Logger
	Now      func() time.Time
	Tick     time.Duration
	runMu    sync.Mutex
	wg       sync.WaitGroup
}

// New builds a backup manager seeded from daemon configuration.
func New(database *db.DB, services ServiceProvider, cfg config.Config, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	dir := strings.TrimSpace(cfg.BackupDir)
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, "backups")
	}
	interval := strings.TrimSpace(cfg.BackupInterval)
	if interval == "" {
		interval = DefaultInterval
	}
	if _, err := ParseInterval(interval); err != nil {
		interval = DefaultInterval
	}
	retention := cfg.BackupRetention
	if retention <= 0 {
		retention = DefaultRetention
	}
	return &Manager{
		DB: database, Services: services, Logger: logger,
		Defaults: db.BackupConfig{
			Enabled: cfg.BackupEnabled, Interval: interval, Dir: dir,
			RetentionCount: retention, IncludeServices: cfg.BackupIncludeServices,
		},
		Now:  func() time.Time { return time.Now().UTC() },
		Tick: DefaultTick,
	}
}

// ParseInterval accepts @hourly, @daily, @weekly or a Go duration.
func ParseInterval(raw string) (time.Duration, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch value {
	case "@hourly":
		return time.Hour, nil
	case "@daily":
		return 24 * time.Hour, nil
	case "@weekly":
		return 7 * 24 * time.Hour, nil
	}
	if value == "" {
		return 0, errors.New("backup: interval is required")
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("backup: invalid interval %q: %w", raw, err)
	}
	if d <= 0 {
		return 0, errors.New("backup: interval must be positive")
	}
	return d, nil
}

// EnsureConfig creates the persisted config from daemon defaults when absent
// and fills empty fields on older rows.
func (m *Manager) EnsureConfig(ctx context.Context) (*db.BackupConfig, error) {
	if m == nil || m.DB == nil {
		return nil, errors.New("backup: database is required")
	}
	cfg, err := m.DB.GetBackupConfig(ctx)
	if errors.Is(err, db.ErrNotFound) {
		seed := m.Defaults
		if seed.Interval == "" {
			seed.Interval = DefaultInterval
		}
		if seed.Dir == "" {
			seed.Dir = m.Defaults.Dir
		}
		if seed.RetentionCount <= 0 {
			seed.RetentionCount = DefaultRetention
		}
		if err := m.DB.SaveBackupConfig(ctx, &seed); err != nil {
			return nil, err
		}
		return &seed, nil
	}
	if err != nil {
		return nil, err
	}
	changed := false
	if strings.TrimSpace(cfg.Dir) == "" {
		cfg.Dir = m.Defaults.Dir
		changed = true
	}
	if cfg.Interval == "" {
		cfg.Interval = DefaultInterval
		changed = true
	}
	if cfg.RetentionCount <= 0 {
		cfg.RetentionCount = DefaultRetention
		changed = true
	}
	if changed {
		if err := m.DB.SaveBackupConfig(ctx, cfg); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// Config returns the effective backup configuration.
func (m *Manager) Config(ctx context.Context) (*db.BackupConfig, error) {
	return m.EnsureConfig(ctx)
}

// UpdateSchedule applies and validates a schedule configuration update.
func (m *Manager) UpdateSchedule(ctx context.Context, in ScheduleInput) (*db.BackupConfig, error) {
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return nil, err
	}
	if in.Enabled != nil {
		cfg.Enabled = *in.Enabled
	}
	if in.Interval != nil {
		value := strings.TrimSpace(*in.Interval)
		if _, err := ParseInterval(value); err != nil {
			return nil, err
		}
		cfg.Interval = value
	}
	if in.Dir != nil {
		value := strings.TrimSpace(*in.Dir)
		if value == "" {
			value = m.Defaults.Dir
		}
		cfg.Dir = value
	}
	if in.RetentionCount != nil {
		value := *in.RetentionCount
		if value < 1 || value > 365 {
			return nil, errors.New("backup: retention_count must be between 1 and 365")
		}
		cfg.RetentionCount = value
	}
	if in.IncludeServices != nil {
		cfg.IncludeServices = *in.IncludeServices
	}
	if _, err := ParseInterval(cfg.Interval); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Dir) == "" {
		return nil, errors.New("backup: backup directory is required")
	}
	if cfg.RetentionCount < 1 || cfg.RetentionCount > 365 {
		return nil, errors.New("backup: retention_count must be between 1 and 365")
	}
	if err := m.DB.SaveBackupConfig(ctx, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Start runs the lightweight backup scheduler until ctx is canceled.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.runDue(ctx)
		tick := m.Tick
		if tick <= 0 {
			tick = DefaultTick
		}
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.runDue(ctx)
			}
		}
	}()
}

// Wait blocks until the scheduler goroutine exits.
func (m *Manager) Wait() {
	if m == nil {
		return
	}
	m.wg.Wait()
}

func (m *Manager) runDue(ctx context.Context) {
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		m.Logger.Warn("load backup schedule failed", "err", err)
		return
	}
	if !cfg.Enabled {
		return
	}
	interval, err := ParseInterval(cfg.Interval)
	if err != nil {
		m.Logger.Warn("invalid backup interval", "interval", cfg.Interval, "err", err)
		return
	}
	now := m.now()
	if !cfg.LastRunAt.IsZero() && now.Sub(cfg.LastRunAt) < interval {
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if _, err := m.RunScheduled(runCtx); err != nil {
		m.Logger.Warn("scheduled backup failed", "err", err)
	}
}

// RunScheduled creates a timestamped SQLite snapshot, optional add-on dumps
// and applies retention pruning.
func (m *Manager) RunScheduled(ctx context.Context) (*Result, error) {
	if m == nil || m.DB == nil {
		return nil, errors.New("backup: database is required")
	}
	m.runMu.Lock()
	defer m.runMu.Unlock()
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: create directory: %w", err)
	}
	started := m.now()
	stamp, err := uniqueStamp(cfg.Dir, started)
	if err != nil {
		return nil, err
	}
	snapshotName := filePrefix + stamp + ".db"
	snapshotPath := filepath.Join(cfg.Dir, snapshotName)
	size, err := db.Backup(ctx, m.DB.Path(), snapshotPath)
	if err != nil {
		return m.finishRun(ctx, cfg, started, "", 0, 0, 0, err)
	}
	if err := db.ValidateBackup(ctx, snapshotPath); err != nil {
		_ = os.Remove(snapshotPath)
		return m.finishRun(ctx, cfg, started, "", 0, 0, 0, fmt.Errorf("backup: integrity check: %w", err))
	}

	var errs []error
	serviceFiles := 0
	if cfg.IncludeServices && m.Services != nil {
		services, listErr := m.Services.List(ctx)
		if listErr != nil {
			errs = append(errs, fmt.Errorf("list services: %w", listErr))
		} else {
			for i := range services {
				service := &services[i]
				if status := m.Services.Status(ctx, service); status.State != "running" {
					continue
				}
				path := filepath.Join(cfg.Dir, serviceBackupName(stamp, service))
				if _, backupErr := m.Services.Backup(ctx, service, path); backupErr != nil {
					errs = append(errs, fmt.Errorf("service %s: %w", service.Name, backupErr))
					continue
				}
				serviceFiles++
			}
		}
	}
	pruned, pruneErr := m.Prune(ctx, cfg.RetentionCount)
	if pruneErr != nil {
		errs = append(errs, pruneErr)
	}
	return m.finishRun(ctx, cfg, started, snapshotPath, size, serviceFiles, pruned, errors.Join(errs...))
}

func (m *Manager) finishRun(ctx context.Context, cfg *db.BackupConfig, started time.Time, snapshotPath string, size int64, serviceFiles, pruned int, runErr error) (*Result, error) {
	finished := m.now()
	status := "success"
	errMsg := ""
	var returned error
	if runErr != nil {
		status = "failed"
		errMsg = runErr.Error()
		returned = runErr
	}
	run := db.BackupRun{
		StartedAt: started, FinishedAt: finished, Status: status,
		SnapshotPath: snapshotPath, SnapshotSize: size,
		ServiceFiles: serviceFiles, Pruned: pruned, Error: errMsg,
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := m.DB.CreateBackupRun(recordCtx, &run); err != nil {
		m.Logger.Warn("record backup run failed", "err", err)
	}
	if err := m.DB.UpdateBackupStatus(recordCtx, finished, status, errMsg); err != nil {
		m.Logger.Warn("record backup status failed", "err", err)
	}
	result := &Result{
		Run: run, SnapshotPath: snapshotPath, SnapshotSize: size,
		ServiceFiles: serviceFiles, Pruned: pruned,
	}
	return result, returned
}

// Prune keeps the newest keep backup sets in the configured directory and
// removes older timestamped Drydock files.
func (m *Manager) Prune(ctx context.Context, keep int) (int, error) {
	if keep <= 0 {
		return 0, errors.New("backup: keep must be at least 1")
	}
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return 0, err
	}
	dir := cfg.Dir
	if strings.TrimSpace(dir) == "" {
		dir = m.Defaults.Dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("backup: read backup directory: %w", err)
	}
	sets := make(map[string][]string)
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !entry.Type().IsRegular() && entry.Type() != 0 {
			continue
		}
		stamp, _, _, ok := parseBackupFilename(entry.Name())
		if !ok {
			continue
		}
		sets[stamp] = append(sets[stamp], entry.Name())
	}
	stamps := make([]string, 0, len(sets))
	for stamp := range sets {
		stamps = append(stamps, stamp)
	}
	sort.Slice(stamps, func(i, j int) bool { return stamps[i] > stamps[j] })
	if len(stamps) <= keep {
		return 0, nil
	}
	removed := 0
	for _, stamp := range stamps[keep:] {
		for _, name := range sets[stamp] {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, fmt.Errorf("backup: prune %s: %w", name, err)
			}
			removed++
		}
	}
	return removed, nil
}

// ListSnapshots returns timestamped backup files newest first.
func (m *Manager) ListSnapshots(ctx context.Context) ([]Snapshot, error) {
	cfg, err := m.EnsureConfig(ctx)
	if err != nil {
		return nil, err
	}
	dir := cfg.Dir
	if strings.TrimSpace(dir) == "" {
		dir = m.Defaults.Dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Snapshot{}, nil
		}
		return nil, fmt.Errorf("backup: read backup directory: %w", err)
	}
	var out []Snapshot
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		stamp, kind, service, ok := parseBackupFilename(entry.Name())
		if !ok {
			continue
		}
		ts, _ := time.Parse(stampLayout, stamp)
		out = append(out, Snapshot{
			Name: entry.Name(), Path: filepath.Join(dir, entry.Name()), Size: info.Size(),
			Kind: kind, Service: service, Timestamp: ts.UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Timestamp.Equal(out[j].Timestamp) {
			return out[i].Name < out[j].Name
		}
		return out[i].Timestamp.After(out[j].Timestamp)
	})
	return out, nil
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func uniqueStamp(dir string, now time.Time) (string, error) {
	candidate := now.UTC()
	for i := 0; i < 1000; i++ {
		stamp := candidate.Format(stampLayout)
		matches, err := filepath.Glob(filepath.Join(dir, filePrefix+stamp+"*"))
		if err != nil {
			return "", fmt.Errorf("backup: check timestamp: %w", err)
		}
		if len(matches) == 0 {
			return stamp, nil
		}
		candidate = candidate.Add(time.Nanosecond)
	}
	return "", errors.New("backup: could not allocate a unique timestamp")
}

func serviceBackupName(stamp string, service *db.Service) string {
	ext := ".dump"
	switch service.Engine {
	case db.ServiceRedis:
		ext = ".tar"
	case db.ServiceMongoDB:
		ext = ".archive.gz"
	}
	return filePrefix + stamp + "-" + service.Name + ext
}

func parseBackupFilename(name string) (stamp, kind, service string, ok bool) {
	if !strings.HasPrefix(name, filePrefix) {
		return "", "", "", false
	}
	rest := strings.TrimPrefix(name, filePrefix)
	if len(rest) <= stampLen {
		return "", "", "", false
	}
	stamp = rest[:stampLen]
	if _, err := time.Parse(stampLayout, stamp); err != nil {
		return "", "", "", false
	}
	tail := rest[stampLen:]
	if tail == ".db" {
		return stamp, "sqlite", "", true
	}
	if !strings.HasPrefix(tail, "-") {
		return "", "", "", false
	}
	serviceFile := strings.TrimPrefix(tail, "-")
	ext := filepath.Ext(serviceFile)
	if strings.HasSuffix(serviceFile, ".archive.gz") {
		ext = ".archive.gz"
	}
	if ext == "" || ext == serviceFile {
		return "", "", "", false
	}
	service = strings.TrimSuffix(serviceFile, ext)
	if service == "" {
		return "", "", "", false
	}
	return stamp, "service", service, true
}
