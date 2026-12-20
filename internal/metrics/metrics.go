// Package metrics samples active container resources into bounded SQLite
// timelines and serves summarized project metric reports.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

const (
	// DefaultInterval is the production sampler cadence.
	DefaultInterval = 60 * time.Second
	// DefaultRetention bounds the timeline to the last 24 hours.
	DefaultRetention = 24 * time.Hour
	// DefaultWindow is the default API/MCP query window.
	DefaultWindow = time.Hour
	// MaxRows caps the number of returned timeline rows.
	MaxRows = 2000
)

// ErrInvalidWindow indicates an unsupported metrics query window.
var ErrInvalidWindow = errors.New("metrics: invalid window")

// StatsSource is the Docker surface used by the sampler.
type StatsSource interface {
	Stats(ctx context.Context, id string) (docker.ContainerStats, error)
	Inspect(ctx context.Context, id string) (docker.ContainerInfo, error)
}

// RuntimeResolver selects the stats source for a project's assigned server.
type RuntimeResolver interface {
	ResolveStatsSource(ctx context.Context, serverID string) (StatsSource, error)
}

// Manager runs the bounded background metrics sampler.
type Manager struct {
	DB        *db.DB
	Runtime   StatsSource
	Nodes     RuntimeResolver
	Logger    *slog.Logger
	Interval  time.Duration
	Retention time.Duration
	Now       func() time.Time
	wg        sync.WaitGroup
}

// New builds a metrics manager with production defaults.
func New(database *db.DB, runtime StatsSource, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		DB: database, Runtime: runtime, Logger: logger,
		Interval: DefaultInterval, Retention: DefaultRetention,
		Now: func() time.Time { return time.Now().UTC() },
	}
}

// Start launches the context-cancellable sampler goroutine.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := m.SampleOnce(ctx); err != nil && ctx.Err() == nil {
			m.Logger.Warn("metrics sample failed", "err", err)
		}
		interval := m.Interval
		if interval <= 0 {
			interval = DefaultInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.SampleOnce(ctx); err != nil && ctx.Err() == nil {
					m.Logger.Warn("metrics sample failed", "err", err)
				}
			}
		}
	}()
}

// Wait blocks until the sampler goroutine exits.
func (m *Manager) Wait() {
	if m == nil {
		return
	}
	m.wg.Wait()
}

// SampleOnce records one sample per running active container and prunes rows
// older than the retention window.
func (m *Manager) SampleOnce(ctx context.Context) error {
	if m == nil || m.DB == nil || (m.Runtime == nil && m.Nodes == nil) {
		return errors.New("metrics: database and runtime are required")
	}
	now := m.now()
	projects, err := m.DB.ListProjects(ctx)
	if err != nil {
		return err
	}
	for i := range projects {
		if err := ctx.Err(); err != nil {
			return err
		}
		project := &projects[i]
		active, err := m.DB.ActiveDeployment(ctx, project.ID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				continue
			}
			return err
		}
		if active.ContainerID == "" {
			continue
		}
		runtime := m.Runtime
		if m.Nodes != nil {
			resolved, err := m.Nodes.ResolveStatsSource(ctx, project.ServerID)
			if err != nil {
				m.Logger.Debug("metrics node lookup failed", "project", project.ID, "server", project.ServerID, "err", err)
				continue
			}
			runtime = resolved
		}
		if runtime == nil {
			continue
		}
		info, err := runtime.Inspect(ctx, active.ContainerID)
		if err != nil {
			if docker.IsNotFound(err) {
				continue
			}
			m.Logger.Debug("metrics inspect failed", "project", project.ID, "err", err)
			continue
		}
		if !info.Running || info.OOMKilled {
			continue
		}
		stats, err := runtime.Stats(ctx, active.ContainerID)
		if err != nil {
			if !docker.IsNotFound(err) {
				m.Logger.Debug("metrics stats failed", "project", project.ID, "err", err)
			}
			continue
		}
		limitMB := bytesToMB(stats.MemoryLimitBytes)
		if build, err := m.DB.GetBuildConfig(ctx, project.ID); err == nil && build.MemoryLimitMB > 0 {
			limitMB = float64(build.MemoryLimitMB)
		}
		sample := &db.MetricSample{
			ProjectID:     project.ID,
			Timestamp:     now,
			CPUPercent:    round2(stats.CPUPercent),
			MemoryRSSMB:   round2(bytesToMB(stats.MemoryRSSBytes)),
			MemoryLimitMB: round2(limitMB),
			EventType:     "sample",
		}
		if err := m.DB.InsertMetricSample(ctx, sample); err != nil {
			m.Logger.Warn("insert metric sample failed", "project", project.ID, "err", err)
		}
	}
	retention := m.Retention
	if retention <= 0 {
		retention = DefaultRetention
	}
	if _, err := m.DB.PruneProjectMetrics(ctx, now.Add(-retention)); err != nil {
		return err
	}
	return nil
}

func (m *Manager) now() time.Time {
	if m != nil && m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func bytesToMB(value uint64) float64 {
	return float64(value) / float64(1<<20)
}

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}

// Point is one compact timeline row returned by queries.
type Point struct {
	Timestamp     time.Time `json:"timestamp"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemoryRSSMB   float64   `json:"memory_rss_mb"`
	MemoryLimitMB float64   `json:"memory_limit_mb"`
	EventType     string    `json:"event_type"`
	Detail        string    `json:"detail,omitempty"`
}

// Summary aggregates the sample points in a report.
type Summary struct {
	CPUAvg        float64 `json:"cpu_avg"`
	CPUMax        float64 `json:"cpu_max"`
	MemoryAvgMB   float64 `json:"memory_avg_mb"`
	MemoryMaxMB   float64 `json:"memory_max_mb"`
	MemoryLimitMB float64 `json:"memory_limit_mb"`
	SampleCount   int     `json:"sample_count"`
	EventCount    int     `json:"event_count"`
	CrashCount    int     `json:"crash_count"`
	RollbackCount int     `json:"rollback_count"`
}

// Report is the complete bounded metrics response.
type Report struct {
	ProjectID string    `json:"project_id"`
	Window    string    `json:"window"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Summary   Summary   `json:"summary"`
	Samples   []Point   `json:"samples"`
	Events    []Point   `json:"events"`
	Truncated bool      `json:"truncated"`
}

// ParseWindow validates the API/MCP window and returns a duration and label.
func ParseWindow(raw string) (time.Duration, string, error) {
	value := raw
	if value == "" {
		return DefaultWindow, "1h", nil
	}
	switch value {
	case "1h", "6h", "24h":
		d, _ := time.ParseDuration(value)
		return d, value, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, "", fmt.Errorf("%w %q", ErrInvalidWindow, raw)
	}
	if d <= 0 || d > DefaultRetention {
		return 0, "", fmt.Errorf("%w: must be between 0 and 24h", ErrInvalidWindow)
	}
	return d, value, nil
}

// Query returns a summarized, row-capped timeline for a project.
func Query(ctx context.Context, database *db.DB, projectID, rawWindow string) (*Report, error) {
	if database == nil {
		return nil, errors.New("metrics: database is required")
	}
	if projectID == "" {
		return nil, errors.New("metrics: project id is required")
	}
	window, label, err := ParseWindow(rawWindow)
	if err != nil {
		return nil, err
	}
	to := time.Now().UTC()
	from := to.Add(-window)
	rows, err := database.ListProjectMetrics(ctx, projectID, from, MaxRows+1)
	if err != nil {
		return nil, err
	}
	truncated := len(rows) > MaxRows
	if truncated {
		rows = rows[len(rows)-MaxRows:]
	}
	report := &Report{
		ProjectID: projectID, Window: label, From: from, To: to,
		Samples: []Point{}, Events: []Point{}, Truncated: truncated,
	}
	var cpuSum, memSum float64
	for i := range rows {
		row := &rows[i]
		point := Point{
			Timestamp: row.Timestamp, CPUPercent: row.CPUPercent,
			MemoryRSSMB: row.MemoryRSSMB, MemoryLimitMB: row.MemoryLimitMB,
			EventType: row.EventType, Detail: row.Detail,
		}
		if row.EventType == "sample" {
			report.Samples = append(report.Samples, point)
			cpuSum += row.CPUPercent
			memSum += row.MemoryRSSMB
			if row.CPUPercent > report.Summary.CPUMax {
				report.Summary.CPUMax = row.CPUPercent
			}
			if row.MemoryRSSMB > report.Summary.MemoryMaxMB {
				report.Summary.MemoryMaxMB = row.MemoryRSSMB
			}
			if row.MemoryLimitMB > 0 {
				report.Summary.MemoryLimitMB = row.MemoryLimitMB
			}
			report.Summary.SampleCount++
		} else {
			report.Events = append(report.Events, point)
			report.Summary.EventCount++
			switch row.EventType {
			case "oom_kill", "exit":
				report.Summary.CrashCount++
			case "rollback":
				report.Summary.RollbackCount++
			}
		}
	}
	if report.Summary.SampleCount > 0 {
		report.Summary.CPUAvg = round2(cpuSum / float64(report.Summary.SampleCount))
		report.Summary.MemoryAvgMB = round2(memSum / float64(report.Summary.SampleCount))
	}
	report.Summary.CPUMax = round2(report.Summary.CPUMax)
	report.Summary.MemoryMaxMB = round2(report.Summary.MemoryMaxMB)
	report.Summary.MemoryLimitMB = round2(report.Summary.MemoryLimitMB)
	return report, nil
}
