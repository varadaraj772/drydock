package gc_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/gc"
)

type fakeStore struct {
	projects []db.Project
	pinned   map[string][]string
	images   map[string][]db.Image
	deleted  []string
}

func (s *fakeStore) ListProjects(context.Context) ([]db.Project, error) {
	return s.projects, nil
}

func (s *fakeStore) PinnedImageIDs(_ context.Context, projectID string, _ int) ([]string, error) {
	return s.pinned[projectID], nil
}

func (s *fakeStore) ListProjectImages(_ context.Context, projectID string) ([]db.Image, error) {
	return s.images[projectID], nil
}

func (s *fakeStore) DeleteImageRecord(_ context.Context, id string) error {
	s.deleted = append(s.deleted, id)
	return nil
}

type fakeRuntime struct {
	mu         sync.Mutex
	removed    []string
	cacheCalls int
	removeErr  map[string]error
	reclaimed  int64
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

func (r *fakeRuntime) BuildCachePrune(context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cacheCalls++
	return r.reclaimed, nil
}

func fixture() (*fakeStore, *fakeRuntime) {
	store := &fakeStore{
		projects: []db.Project{{ID: "prj_1", Slug: "one"}, {ID: "prj_2", Slug: "two"}},
		pinned: map[string][]string{
			"prj_1": {"sha256:active", "sha256:rollback"},
			"prj_2": {},
		},
		images: map[string][]db.Image{
			"prj_1": {
				{ID: "img_active", ProjectID: "prj_1", ImageRef: "app:active", ImageID: "sha256:active"},
				{ID: "img_rollback", ProjectID: "prj_1", ImageRef: "app:rollback", ImageID: "sha256:rollback"},
				{ID: "img_old", ProjectID: "prj_1", ImageRef: "app:old", ImageID: "sha256:old"},
				{ID: "img_pinned", ProjectID: "prj_1", ImageRef: "app:pinned", ImageID: "sha256:pinned", Pinned: true},
			},
			"prj_2": {
				{ID: "img_2", ProjectID: "prj_2", ImageRef: "two:latest", ImageID: "sha256:two"},
			},
		},
	}
	return store, &fakeRuntime{removeErr: map[string]error{}}
}

func TestPrunePreservesActiveAndRollback(t *testing.T) {
	store, runtime := fixture()
	c := gc.New(store, runtime, gc.Options{
		DataPath: "/tmp",
		Retain:   3,
		FreePercent: func(string) (float64, error) {
			return 0.50, nil
		},
	})
	result, err := c.PruneProject(context.Background(), "prj_1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if result.ImagesRemoved != 1 {
		t.Fatalf("removed %d, want 1", result.ImagesRemoved)
	}
	if len(runtime.removed) != 1 || runtime.removed[0] != "sha256:old" {
		t.Fatalf("removed images = %v", runtime.removed)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "img_old" {
		t.Fatalf("deleted records = %v", store.deleted)
	}
	if runtime.cacheCalls != 0 {
		t.Fatalf("cache pruned with healthy disk: %d", runtime.cacheCalls)
	}
}

func TestLowDiskTriggersBuildCachePrune(t *testing.T) {
	for _, tc := range []struct {
		name      string
		free      float64
		wantCache bool
	}{
		{"below threshold", 0.10, true},
		{"above threshold", 0.20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, runtime := fixture()
			runtime.reclaimed = 12345
			c := gc.New(store, runtime, gc.Options{
				DataPath: "/var/lib/drydock",
				FreePercent: func(string) (float64, error) {
					return tc.free, nil
				},
			})
			result, err := c.PruneProject(context.Background(), "prj_1", 3)
			if err != nil {
				t.Fatal(err)
			}
			if result.LowDisk != tc.wantCache {
				t.Fatalf("LowDisk = %v", result.LowDisk)
			}
			if result.CachePruned != tc.wantCache {
				t.Fatalf("CachePruned = %v", result.CachePruned)
			}
			if tc.wantCache {
				if runtime.cacheCalls != 1 || result.CacheReclaimed != 12345 {
					t.Fatalf("cache calls = %d reclaimed = %d", runtime.cacheCalls, result.CacheReclaimed)
				}
			} else if runtime.cacheCalls != 0 {
				t.Fatalf("cache pruned unexpectedly: %d", runtime.cacheCalls)
			}
		})
	}
}

func TestPruneAllUsesPinnedSetsPerProject(t *testing.T) {
	store, runtime := fixture()
	c := gc.New(store, runtime, gc.Options{
		FreePercent: func(string) (float64, error) { return 0.50, nil },
	})
	results, err := c.PruneAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	if len(runtime.removed) != 2 {
		t.Fatalf("removed = %v, want two superseded images", runtime.removed)
	}
	if store.deleted[1] != "img_2" {
		t.Fatalf("second project image not deleted: %v", store.deleted)
	}
}

func TestImageRemovalFailureKeepsRecord(t *testing.T) {
	store, runtime := fixture()
	runtime.removeErr["sha256:old"] = errors.New("image in use")
	c := gc.New(store, runtime, gc.Options{
		FreePercent: func(string) (float64, error) { return 0.50, nil },
	})
	_, err := c.PruneProject(context.Background(), "prj_1", 3)
	if err == nil {
		t.Fatal("expected removal error")
	}
	if len(store.deleted) != 0 {
		t.Fatalf("record deleted despite removal failure: %v", store.deleted)
	}
}

func TestDiskUsageFailureIsReported(t *testing.T) {
	store, runtime := fixture()
	c := gc.New(store, runtime, gc.Options{
		FreePercent: func(string) (float64, error) { return 0, errors.New("statfs") },
	})
	if _, err := c.PruneProject(context.Background(), "prj_1", 3); err == nil {
		t.Fatal("expected disk usage error")
	}
}

func TestFreePercentOnTempDir(t *testing.T) {
	free, err := gc.FreePercent(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if free < 0 || free > 1 {
		t.Fatalf("free percent = %f", free)
	}
}
