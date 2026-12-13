// Package gc prunes superseded project images while preserving active and
// rollback image IDs. It also prunes unused Builder cache when the host runs
// low on disk.
package gc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/varadaraj772/drydock/internal/db"
)

// DefaultThreshold triggers cache pruning below 15 percent free disk.
const DefaultThreshold = 0.15

// DefaultRetain is how many recent deployments keep their images.
const DefaultRetain = 3

// Store is the SQLite surface needed by the collector.
type Store interface {
	ListProjects(ctx context.Context) ([]db.Project, error)
	PinnedImageIDs(ctx context.Context, projectID string, retain int) ([]string, error)
	ListProjectImages(ctx context.Context, projectID string) ([]db.Image, error)
	DeleteImageRecord(ctx context.Context, id string) error
}

// Runtime is the Docker surface needed by the collector.
type Runtime interface {
	RemoveImage(ctx context.Context, ref string) error
	BuildCachePrune(ctx context.Context) (int64, error)
}

// Options configures a Collector.
type Options struct {
	DataPath    string
	Threshold   float64
	Retain      int
	Logger      *slog.Logger
	FreePercent func(path string) (float64, error)
}

// Collector performs image and cache garbage collection.
type Collector struct {
	store       Store
	runtime     Runtime
	dataPath    string
	threshold   float64
	retain      int
	logger      *slog.Logger
	freePercent func(string) (float64, error)
}

// New builds a collector with production defaults filled in.
func New(store Store, runtime Runtime, opts Options) *Collector {
	if opts.DataPath == "" {
		opts.DataPath = "/var/lib/drydock"
	}
	if opts.Threshold <= 0 || opts.Threshold >= 1 {
		opts.Threshold = DefaultThreshold
	}
	if opts.Retain <= 0 {
		opts.Retain = DefaultRetain
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.FreePercent == nil {
		opts.FreePercent = FreePercent
	}
	return &Collector{
		store:       store,
		runtime:     runtime,
		dataPath:    opts.DataPath,
		threshold:   opts.Threshold,
		retain:      opts.Retain,
		logger:      opts.Logger,
		freePercent: opts.FreePercent,
	}
}

// Result reports one collection pass.
type Result struct {
	ProjectID      string  `json:"project_id,omitempty"`
	ImagesRemoved  int     `json:"images_removed"`
	CachePruned    bool    `json:"cache_pruned"`
	CacheReclaimed int64   `json:"cache_reclaimed"`
	FreePercent    float64 `json:"free_percent"`
	LowDisk        bool    `json:"low_disk"`
}

// PruneProject removes images outside the pinned set and prunes cache if disk
// is below the threshold.
func (c *Collector) PruneProject(ctx context.Context, projectID string, retain int) (Result, error) {
	result, err := c.pruneImages(ctx, projectID, retain)
	cache, cacheErr := c.pruneCacheIfNeeded(ctx)
	result.CachePruned = cache.CachePruned
	result.CacheReclaimed = cache.CacheReclaimed
	result.FreePercent = cache.FreePercent
	result.LowDisk = cache.LowDisk
	return result, errors.Join(err, cacheErr)
}

// PruneAll prunes every project and checks the cache once.
func (c *Collector) PruneAll(ctx context.Context) ([]Result, error) {
	projects, err := c.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })

	var (
		results []Result
		errs    []error
	)
	for _, p := range projects {
		result, err := c.pruneImages(ctx, p.ID, c.retain)
		if err != nil {
			errs = append(errs, err)
		}
		results = append(results, result)
	}
	cache, cacheErr := c.pruneCacheIfNeeded(ctx)
	if cacheErr != nil {
		errs = append(errs, cacheErr)
	}
	if cache.CachePruned {
		cache.ProjectID = "*"
		results = append(results, cache)
	}
	return results, errors.Join(errs...)
}

func (c *Collector) pruneImages(ctx context.Context, projectID string, retain int) (Result, error) {
	result := Result{ProjectID: projectID}
	pinnedIDs, err := c.store.PinnedImageIDs(ctx, projectID, retain)
	if err != nil {
		return result, fmt.Errorf("gc: pinned images for %s: %w", projectID, err)
	}
	pinned := make(map[string]struct{}, len(pinnedIDs))
	for _, id := range pinnedIDs {
		pinned[id] = struct{}{}
	}
	images, err := c.store.ListProjectImages(ctx, projectID)
	if err != nil {
		return result, fmt.Errorf("gc: list images for %s: %w", projectID, err)
	}

	var errs []error
	for _, img := range images {
		if img.Pinned {
			continue
		}
		if _, keep := pinned[img.ImageID]; keep {
			continue
		}
		ref := img.ImageID
		if ref == "" {
			ref = img.ImageRef
		}
		if ref == "" {
			continue
		}
		if err := c.runtime.RemoveImage(ctx, ref); err != nil {
			errs = append(errs, fmt.Errorf("gc: remove image %s: %w", ref, err))
			continue
		}
		if err := c.store.DeleteImageRecord(ctx, img.ID); err != nil {
			errs = append(errs, fmt.Errorf("gc: delete image record %s: %w", img.ID, err))
			continue
		}
		result.ImagesRemoved++
		c.logger.Info("pruned image", "project", projectID, "image", ref)
	}
	return result, errors.Join(errs...)
}

func (c *Collector) pruneCacheIfNeeded(ctx context.Context) (Result, error) {
	result := Result{}
	free, err := c.freePercent(c.dataPath)
	if err != nil {
		return result, fmt.Errorf("gc: disk usage for %s: %w", c.dataPath, err)
	}
	result.FreePercent = free
	result.LowDisk = free < c.threshold
	if !result.LowDisk {
		return result, nil
	}
	reclaimed, err := c.runtime.BuildCachePrune(ctx)
	if err != nil {
		return result, err
	}
	result.CachePruned = true
	result.CacheReclaimed = reclaimed
	c.logger.Info("pruned build cache", "free_percent", free, "reclaimed_bytes", reclaimed)
	return result, nil
}
