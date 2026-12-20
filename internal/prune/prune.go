// Package prune removes dangling Docker images and, when requested, unused
// BuildKit cache while protecting active deployments, rollback checkpoints,
// database add-on images and images referenced by containers. Persistent named
// volumes are never pruned by this package.
package prune

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/varadaraj772/drydock/internal/db"
)

// Image is the minimal Docker image summary needed for safe pruning.
type Image struct {
	ID          string
	RepoTags    []string
	RepoDigests []string
	Size        int64
}

// Container is the minimal Docker container summary needed for protection.
type Container struct {
	ID      string
	Image   string
	ImageID string
	State   string
}

// Store is the SQLite surface used to discover protected images.
type Store interface {
	ListProjects(ctx context.Context) ([]db.Project, error)
	ActiveDeployment(ctx context.Context, projectID string) (*db.Deployment, error)
	ListServices(ctx context.Context) ([]db.Service, error)
}

// Runtime is the Docker surface used for listing and pruning.
type Runtime interface {
	ListImages(ctx context.Context) ([]Image, error)
	ListContainers(ctx context.Context, all bool) ([]Container, error)
	BuildCacheReclaimable(ctx context.Context) (int64, error)
	BuildCachePrune(ctx context.Context) (int64, error)
	RemoveImage(ctx context.Context, ref string) error
}

// Options controls a prune pass.
type Options struct {
	DryRun            bool
	IncludeBuildCache bool
	ServerID          string
	Logger            *slog.Logger
}

// Report summarizes a dry-run preview or a destructive prune pass.
type Report struct {
	DryRun                     bool     `json:"dry_run"`
	IncludeBuildCache          bool     `json:"include_build_cache"`
	ProtectedImages            int      `json:"protected_images"`
	DanglingImages             int      `json:"dangling_images"`
	ImagesRemoved              int      `json:"images_removed"`
	ImagesReclaimable          int      `json:"images_reclaimable"`
	ReclaimableBytes           int64    `json:"reclaimable_bytes"`
	ReclaimedBytes             int64    `json:"reclaimed_bytes"`
	BuildCacheReclaimableBytes int64    `json:"build_cache_reclaimable_bytes"`
	BuildCacheReclaimedBytes   int64    `json:"build_cache_reclaimed_bytes"`
	Errors                     []string `json:"errors,omitempty"`
}

// Run executes a prune pass. DryRun never calls removal or build-cache prune
// methods and only reports what would be reclaimed.
func Run(ctx context.Context, store Store, runtime Runtime, opts Options) (Report, error) {
	report := Report{
		DryRun:            opts.DryRun,
		IncludeBuildCache: opts.IncludeBuildCache,
	}
	if store == nil || runtime == nil {
		return report, errors.New("prune: store and runtime are required")
	}
	protectedIDs, protectedRefs, err := protectedImages(ctx, store, runtime, opts.ServerID)
	if err != nil {
		return report, err
	}
	report.ProtectedImages = len(protectedIDs)

	images, err := runtime.ListImages(ctx)
	if err != nil {
		return report, fmt.Errorf("prune: list images: %w", err)
	}
	var candidates []Image
	for _, img := range images {
		if !isDangling(img) {
			continue
		}
		if isProtected(img, protectedIDs, protectedRefs) {
			continue
		}
		candidates = append(candidates, img)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	report.DanglingImages = len(candidates)
	report.ImagesReclaimable = len(candidates)
	var imageBytes int64
	for _, img := range candidates {
		if img.Size > 0 {
			imageBytes += img.Size
		}
	}

	var errs []error
	if opts.IncludeBuildCache {
		reclaimable, err := runtime.BuildCacheReclaimable(ctx)
		if err != nil {
			return report, fmt.Errorf("prune: build cache usage: %w", err)
		}
		report.BuildCacheReclaimableBytes = reclaimable
	}
	if opts.DryRun {
		report.ReclaimableBytes = imageBytes + report.BuildCacheReclaimableBytes
		return report, nil
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	for _, img := range candidates {
		if err := runtime.RemoveImage(ctx, img.ID); err != nil {
			errs = append(errs, fmt.Errorf("remove image %s: %w", img.ID, err))
			report.Errors = append(report.Errors, err.Error())
			continue
		}
		report.ImagesRemoved++
		if img.Size > 0 {
			report.ReclaimedBytes += img.Size
		}
		logger.Info("pruned dangling image", "image", img.ID, "bytes", img.Size)
	}
	if opts.IncludeBuildCache {
		reclaimed, err := runtime.BuildCachePrune(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("prune build cache: %w", err))
			report.Errors = append(report.Errors, err.Error())
		} else {
			report.BuildCacheReclaimedBytes = reclaimed
			report.ReclaimedBytes += reclaimed
			logger.Info("pruned unused build cache", "bytes", reclaimed)
		}
	}
	return report, errors.Join(errs...)
}

func protectedImages(ctx context.Context, store Store, runtime Runtime, serverID string) (map[string]struct{}, map[string]struct{}, error) {
	ids := make(map[string]struct{})
	refs := make(map[string]struct{})
	targetServer := strings.TrimSpace(serverID)
	if targetServer == "" {
		targetServer = db.ServerModeLocal
	}
	addID := func(value string) {
		value = strings.TrimSpace(value)
		if value != "" {
			ids[value] = struct{}{}
		}
	}
	addRef := func(value string) {
		value = strings.TrimSpace(value)
		if value != "" {
			refs[value] = struct{}{}
		}
	}
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("prune: list projects: %w", err)
	}
	for i := range projects {
		p := &projects[i]
		projectServer := strings.TrimSpace(p.ServerID)
		if projectServer == "" {
			projectServer = db.ServerModeLocal
		}
		if projectServer != targetServer {
			continue
		}
		addID(p.PreviousHealthyImageID)
		addRef(p.PreviousHealthyImageRef)
		active, err := store.ActiveDeployment(ctx, p.ID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return nil, nil, fmt.Errorf("prune: active deployment for %s: %w", p.ID, err)
		}
		if active != nil {
			addID(active.ImageID)
			addRef(active.ImageRef)
		}
	}
	if targetServer == db.ServerModeLocal {
		services, err := store.ListServices(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("prune: list services: %w", err)
		}
		for i := range services {
			addRef(services[i].Image)
		}
	}
	containers, err := runtime.ListContainers(ctx, true)
	if err != nil {
		return nil, nil, fmt.Errorf("prune: list containers: %w", err)
	}
	for i := range containers {
		addID(containers[i].ImageID)
		addRef(containers[i].Image)
	}
	return ids, refs, nil
}

func isDangling(img Image) bool {
	for _, tag := range img.RepoTags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !strings.HasPrefix(tag, "<none>") {
			return false
		}
	}
	for _, digest := range img.RepoDigests {
		digest = strings.TrimSpace(digest)
		if digest != "" && !strings.HasPrefix(digest, "<none>") {
			return false
		}
	}
	return img.ID != ""
}

func isProtected(img Image, ids, refs map[string]struct{}) bool {
	if _, ok := ids[img.ID]; ok {
		return true
	}
	if _, ok := refs[img.ID]; ok {
		return true
	}
	for _, tag := range img.RepoTags {
		if _, ok := refs[tag]; ok {
			return true
		}
	}
	for _, digest := range img.RepoDigests {
		if _, ok := refs[digest]; ok {
			return true
		}
	}
	return false
}
