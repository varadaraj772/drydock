package prune_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/prune"
)

type fakeStore struct {
	projects []db.Project
	active   map[string]*db.Deployment
	services []db.Service
}

func (s *fakeStore) ListProjects(context.Context) ([]db.Project, error) {
	return append([]db.Project(nil), s.projects...), nil
}

func (s *fakeStore) ActiveDeployment(_ context.Context, projectID string) (*db.Deployment, error) {
	if dep := s.active[projectID]; dep != nil {
		copy := *dep
		return &copy, nil
	}
	return nil, db.ErrNotFound
}

func (s *fakeStore) ListServices(context.Context) ([]db.Service, error) {
	return append([]db.Service(nil), s.services...), nil
}

type fakeRuntime struct {
	mu             sync.Mutex
	images         []prune.Image
	containers     []prune.Container
	cacheReclaim   int64
	cachePruned    int64
	cacheReclaimOK error
	removeErr      map[string]error
	removed        []string
	cacheCalls     int
	containerAll   *bool
}

func (r *fakeRuntime) ListImages(context.Context) ([]prune.Image, error) {
	return append([]prune.Image(nil), r.images...), nil
}

func (r *fakeRuntime) ListContainers(_ context.Context, all bool) ([]prune.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := all
	r.containerAll = &v
	return append([]prune.Container(nil), r.containers...), nil
}

func (r *fakeRuntime) BuildCacheReclaimable(context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cacheReclaimOK != nil {
		return 0, r.cacheReclaimOK
	}
	return r.cacheReclaim, nil
}

func (r *fakeRuntime) BuildCachePrune(context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cacheCalls++
	return r.cachePruned, nil
}

func (r *fakeRuntime) RemoveImage(_ context.Context, ref string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.removeErr[ref]; err != nil {
		return err
	}
	r.removed = append(r.removed, ref)
	return nil
}

func pruneFixture() (*fakeStore, *fakeRuntime) {
	store := &fakeStore{
		projects: []db.Project{
			{ID: "prj_1", Slug: "one", PreviousHealthyImageID: "sha256:rollback", PreviousHealthyImageRef: "app:rollback"},
			{ID: "prj_2", Slug: "two"},
		},
		active: map[string]*db.Deployment{
			"prj_1": {ProjectID: "prj_1", Status: db.DeployActive, ImageID: "sha256:active", ImageRef: "app:active"},
		},
		services: []db.Service{{ID: "svc_1", Name: "primary", Engine: db.ServicePostgres, Image: "sha256:svc"}},
	}
	runtime := &fakeRuntime{
		cacheReclaim: 300,
		cachePruned:  280,
		removeErr:    map[string]error{},
		images: []prune.Image{
			{ID: "sha256:active", Size: 100},
			{ID: "sha256:rollback", Size: 100},
			{ID: "sha256:svc", Size: 100},
			{ID: "sha256:running", Size: 100},
			{ID: "sha256:stopped", Size: 100},
			{ID: "sha256:old1", Size: 50},
			{ID: "sha256:old2", Size: 75},
			{ID: "sha256:tagged", RepoTags: []string{"app:latest"}, Size: 500},
		},
		containers: []prune.Container{
			{ID: "ctr_running", Image: "app:latest", ImageID: "sha256:running", State: "running"},
			{ID: "ctr_stopped", Image: "old:stopped", ImageID: "sha256:stopped", State: "exited"},
		},
	}
	return store, runtime
}

func TestDryRunReportsReclaimableWithoutMutating(t *testing.T) {
	store, runtime := pruneFixture()
	report, err := prune.Run(context.Background(), store, runtime, prune.Options{
		DryRun: true, IncludeBuildCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.DryRun || !report.IncludeBuildCache {
		t.Fatalf("report flags = %+v", report)
	}
	if report.DanglingImages != 2 || report.ImagesReclaimable != 2 || report.ImagesRemoved != 0 {
		t.Fatalf("image counts = %+v, want 2 reclaimable and 0 removed", report)
	}
	if report.ReclaimableBytes != 50+75+300 {
		t.Fatalf("reclaimable = %d, want %d", report.ReclaimableBytes, 425)
	}
	if report.BuildCacheReclaimableBytes != 300 || report.ReclaimedBytes != 0 || report.BuildCacheReclaimedBytes != 0 {
		t.Fatalf("cache/dry run bytes = %+v", report)
	}
	if len(runtime.removed) != 0 || runtime.cacheCalls != 0 {
		t.Fatalf("dry run mutated runtime: removed=%v cacheCalls=%d", runtime.removed, runtime.cacheCalls)
	}
	if runtime.containerAll == nil || !*runtime.containerAll {
		t.Fatal("container protection did not inspect all containers")
	}
	for _, id := range []string{"sha256:active", "sha256:rollback", "sha256:svc", "sha256:running", "sha256:stopped"} {
		if _, exists := runtime.removeErr[id]; exists {
			t.Fatalf("unexpected remove error entry for protected %s", id)
		}
	}
}

func TestPruneProtectsActiveRollbackServiceAndContainerImages(t *testing.T) {
	store, runtime := pruneFixture()
	report, err := prune.Run(context.Background(), store, runtime, prune.Options{
		DryRun: false, IncludeBuildCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.ImagesRemoved != 2 || report.ReclaimedBytes != 125+280 || report.BuildCacheReclaimedBytes != 280 {
		t.Fatalf("report = %+v", report)
	}
	if len(runtime.removed) != 2 || runtime.removed[0] != "sha256:old1" || runtime.removed[1] != "sha256:old2" {
		t.Fatalf("removed = %v, want only unprotected dangling images", runtime.removed)
	}
	if runtime.cacheCalls != 1 {
		t.Fatalf("cache prune calls = %d, want 1", runtime.cacheCalls)
	}
	for _, protected := range []string{"sha256:active", "sha256:rollback", "sha256:svc", "sha256:running", "sha256:stopped", "sha256:tagged"} {
		for _, removed := range runtime.removed {
			if removed == protected {
				t.Fatalf("protected image %s was removed", protected)
			}
		}
	}
}

func TestPruneWithoutBuildCacheLeavesCacheAlone(t *testing.T) {
	store, runtime := pruneFixture()
	report, err := prune.Run(context.Background(), store, runtime, prune.Options{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if report.ImagesRemoved != 2 || report.ReclaimedBytes != 125 {
		t.Fatalf("report = %+v", report)
	}
	if runtime.cacheCalls != 0 || report.BuildCacheReclaimableBytes != 0 || report.BuildCacheReclaimedBytes != 0 {
		t.Fatalf("build cache touched without include flag: %+v calls=%d", report, runtime.cacheCalls)
	}
}

func TestPruneRecordsPerImageErrorsAndContinues(t *testing.T) {
	store, runtime := pruneFixture()
	runtime.removeErr["sha256:old1"] = errors.New("image in use")
	report, err := prune.Run(context.Background(), store, runtime, prune.Options{DryRun: false, IncludeBuildCache: true})
	if err == nil || !strings.Contains(err.Error(), "image in use") {
		t.Fatalf("error = %v", err)
	}
	if report.ImagesRemoved != 1 || report.ReclaimedBytes != 75+280 {
		t.Fatalf("partial report = %+v", report)
	}
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "image in use") {
		t.Fatalf("report errors = %v", report.Errors)
	}
	if len(runtime.removed) != 1 || runtime.removed[0] != "sha256:old2" {
		t.Fatalf("removed = %v", runtime.removed)
	}
}

func TestDryRunCacheUsageErrorIsReadOnly(t *testing.T) {
	store, runtime := pruneFixture()
	runtime.cacheReclaimOK = errors.New("daemon unavailable")
	_, err := prune.Run(context.Background(), store, runtime, prune.Options{DryRun: true, IncludeBuildCache: true})
	if err == nil || !strings.Contains(err.Error(), "daemon unavailable") {
		t.Fatalf("error = %v", err)
	}
	if len(runtime.removed) != 0 || runtime.cacheCalls != 0 {
		t.Fatal("dry run mutated runtime after cache usage error")
	}
}

func TestProtectedImagesScopedToTargetServer(t *testing.T) {
	store := &fakeStore{
		projects: []db.Project{
			{ID: "prj_local", Slug: "local", ServerID: db.ServerModeLocal},
			{ID: "prj_remote", Slug: "remote", ServerID: "srv_remote"},
		},
		active: map[string]*db.Deployment{
			"prj_local":  {ProjectID: "prj_local", Status: db.DeployActive, ImageID: "sha256:local-active"},
			"prj_remote": {ProjectID: "prj_remote", Status: db.DeployActive, ImageID: "sha256:remote-active"},
		},
	}
	store.projects[0].PreviousHealthyImageID = "sha256:local-rollback"
	store.projects[1].PreviousHealthyImageID = "sha256:remote-rollback"
	runtime := &fakeRuntime{
		removeErr: map[string]error{},
		images: []prune.Image{
			{ID: "sha256:local-active", Size: 10},
			{ID: "sha256:local-rollback", Size: 20},
			{ID: "sha256:remote-active", Size: 30},
			{ID: "sha256:remote-rollback", Size: 40},
		},
	}
	report, err := prune.Run(context.Background(), store, runtime, prune.Options{
		DryRun: true, ServerID: db.ServerModeLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.ProtectedImages != 2 || report.DanglingImages != 2 || report.ReclaimableBytes != 30+40 {
		t.Fatalf("local scoped report = %+v, want remote active/checkpoint reclaimable", report)
	}
	report, err = prune.Run(context.Background(), store, runtime, prune.Options{
		DryRun: true, ServerID: "srv_remote",
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.ProtectedImages != 2 || report.DanglingImages != 2 || report.ReclaimableBytes != 10+20 {
		t.Fatalf("remote scoped report = %+v, want local active/checkpoint reclaimable", report)
	}
}
