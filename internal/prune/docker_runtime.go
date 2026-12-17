package prune

import (
	"context"

	"github.com/varadaraj772/drydock/internal/docker"
)

// DockerRuntime adapts the pooled Docker Engine API client to Runtime.
type DockerRuntime struct {
	Client *docker.Client
}

// NewDockerRuntime builds the production adapter.
func NewDockerRuntime(client *docker.Client) *DockerRuntime {
	return &DockerRuntime{Client: client}
}

// ListImages returns local image summaries mapped to prune.Image.
func (r *DockerRuntime) ListImages(ctx context.Context) ([]Image, error) {
	images, err := r.Client.ListImages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(images))
	for _, img := range images {
		out = append(out, Image{
			ID: img.ID, RepoTags: img.RepoTags, RepoDigests: img.RepoDigests, Size: img.Size,
		})
	}
	return out, nil
}

// ListContainers returns container summaries used to protect images.
func (r *DockerRuntime) ListContainers(ctx context.Context, all bool) ([]Container, error) {
	containers, err := r.Client.ListContainers(ctx, all)
	if err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(containers))
	for _, ctr := range containers {
		out = append(out, Container{
			ID: ctr.ID, Image: ctr.Image, ImageID: ctr.ImageID, State: string(ctr.State),
		})
	}
	return out, nil
}

// BuildCacheReclaimable reports unused build cache bytes without pruning.
func (r *DockerRuntime) BuildCacheReclaimable(ctx context.Context) (int64, error) {
	return r.Client.BuildCacheReclaimable(ctx)
}

// BuildCachePrune removes unused build cache and returns reclaimed bytes.
func (r *DockerRuntime) BuildCachePrune(ctx context.Context) (int64, error) {
	return r.Client.BuildCachePrune(ctx)
}

// RemoveImage removes one dangling image by ID.
func (r *DockerRuntime) RemoveImage(ctx context.Context, ref string) error {
	return r.Client.RemoveImage(ctx, ref)
}

var _ Runtime = (*DockerRuntime)(nil)
