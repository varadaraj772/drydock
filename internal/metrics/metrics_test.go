package metrics_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/metrics"
)

type fakeStats struct {
	info  docker.ContainerInfo
	stats docker.ContainerStats
}

func (f fakeStats) Inspect(context.Context, string) (docker.ContainerInfo, error) {
	return f.info, nil
}

func (f fakeStats) Stats(context.Context, string) (docker.ContainerStats, error) {
	return f.stats, nil
}

func TestSampleOnceAndSummary(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(ctx, "Metrics", "metrics", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := d.GetBuildConfig(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MemoryLimitMB = 256
	cfg.MemoryBytes = 256 << 20
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive, ContainerID: "container-1"}
	if err := d.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	if err := d.InsertMetricSample(ctx, &db.MetricSample{
		ProjectID: project.ID, Timestamp: base.Add(-25 * time.Hour), CPUPercent: 99, EventType: "sample",
	}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []struct {
		typ    string
		detail string
	}{
		{"rollback", "stability"},
		{"oom_kill", "exit_code=137"},
		{"reload", "config"},
	} {
		if err := d.InsertMetricSample(ctx, &db.MetricSample{
			ProjectID: project.ID, Timestamp: base.Add(-time.Minute), EventType: event.typ, Detail: event.detail,
		}); err != nil {
			t.Fatal(err)
		}
	}
	manager := metrics.New(d, fakeStats{
		info: docker.ContainerInfo{ID: "container-1", Running: true},
		stats: docker.ContainerStats{
			CPUPercent:       12.5,
			MemoryRSSBytes:   64 << 20,
			MemoryLimitBytes: 256 << 20,
		},
	}, nil)
	manager.Now = func() time.Time { return base }
	if err := manager.SampleOnce(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := d.ListProjectMetrics(ctx, project.ID, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("rows = %d, want 4 (old sample pruned)", len(all))
	}
	report, err := metrics.Query(ctx, d, project.ID, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.SampleCount != 1 || report.Summary.CPUAvg != 12.5 || report.Summary.MemoryAvgMB != 64 {
		t.Fatalf("unexpected summary: %+v", report.Summary)
	}
	if report.Summary.MemoryLimitMB != 256 || report.Summary.CrashCount != 1 || report.Summary.RollbackCount != 1 {
		t.Fatalf("unexpected event summary: %+v", report.Summary)
	}
	if len(report.Samples) != 1 || len(report.Events) != 3 {
		t.Fatalf("samples=%d events=%d", len(report.Samples), len(report.Events))
	}
}

type fakeStatsResolver struct {
	serverID string
	source   metrics.StatsSource
}

func (f *fakeStatsResolver) ResolveStatsSource(_ context.Context, serverID string) (metrics.StatsSource, error) {
	f.serverID = serverID
	return f.source, nil
}

func TestSampleUsesNodeResolverForRemoteProject(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(ctx, "Remote Metrics", "remote-metrics", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	project.ServerID = "srv_remote"
	if err := d.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive, ContainerID: "ctr_remote"}
	if err := d.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	resolver := &fakeStatsResolver{source: fakeStats{
		info:  docker.ContainerInfo{ID: "ctr_remote", Running: true},
		stats: docker.ContainerStats{CPUPercent: 7.5, MemoryRSSBytes: 32 << 20, MemoryLimitBytes: 128 << 20},
	}}
	manager := metrics.New(d, nil, nil)
	manager.Nodes = resolver
	manager.Now = func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }
	if err := manager.SampleOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if resolver.serverID != "srv_remote" {
		t.Fatalf("resolver server = %q, want srv_remote", resolver.serverID)
	}
	report, err := metrics.Query(ctx, d, project.ID, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.SampleCount != 1 || report.Summary.CPUAvg != 7.5 {
		t.Fatalf("remote metrics report = %+v", report.Summary)
	}
}

func TestParseWindow(t *testing.T) {
	if d, label, err := metrics.ParseWindow(""); err != nil || d != time.Hour || label != "1h" {
		t.Fatalf("default window = %v, %q, %v", d, label, err)
	}
	if d, _, err := metrics.ParseWindow("24h"); err != nil || d != 24*time.Hour {
		t.Fatalf("24h window = %v, %v", d, err)
	}
	for _, raw := range []string{"nope", "0s", "48h"} {
		if _, _, err := metrics.ParseWindow(raw); err == nil {
			t.Fatalf("window %q was accepted", raw)
		}
	}
}

func TestStartSamplesAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(ctx, "Sampler", "sampler", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive, ContainerID: "container-3"}
	if err := d.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	manager := metrics.New(d, fakeStats{
		info:  docker.ContainerInfo{ID: "container-3", Running: true},
		stats: docker.ContainerStats{CPUPercent: 1, MemoryRSSBytes: 8 << 20, MemoryLimitBytes: 64 << 20},
	}, nil)
	manager.Interval = 10 * time.Millisecond
	manager.Start(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := d.ListProjectMetrics(context.Background(), project.ID, time.Time{}, 10)
		if err == nil && len(rows) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	manager.Wait()
	rows, err := d.ListProjectMetrics(context.Background(), project.ID, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("sampler did not record a sample")
	}
}

func TestSampleSkipsStoppedContainer(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(ctx, "Stopped", "stopped", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dep := &db.Deployment{ProjectID: project.ID, Status: db.DeployActive, ContainerID: "container-2"}
	if err := d.CreateDeployment(ctx, dep); err != nil {
		t.Fatal(err)
	}
	manager := metrics.New(d, fakeStats{info: docker.ContainerInfo{ID: "container-2", Running: false}}, nil)
	if err := manager.SampleOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListProjectMetrics(ctx, project.ID, time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("stopped container sampled: %+v", rows)
	}
}
