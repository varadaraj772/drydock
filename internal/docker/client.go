package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/build"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
	"github.com/docker/go-connections/nat"
)

const (
	// LabelManagedBy marks every object Drydock owns.
	LabelManagedBy = "managed-by"
	// LabelProject binds an object to a project.
	LabelProject = "drydock.project"
	// LabelDeployment binds a container to a deployment.
	LabelDeployment = "drydock.deployment"
	// ManagedByValue is the value of LabelManagedBy.
	ManagedByValue = "drydock"

	networkPrefix = "drydock_net_"
)

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// allowedCapAdd lists the minimal Linux capabilities templates may re-add
// after Drydock drops every capability by default. Privileged capabilities such
// as SYS_ADMIN, SYS_PTRACE, NET_ADMIN and ALL are intentionally rejected.
var allowedCapAdd = map[string]struct{}{
	"CHOWN":            {},
	"NET_BIND_SERVICE": {},
	"SETGID":           {},
	"SETUID":           {},
}

// ValidateCapAdd checks that a capability name is one of the small allowlisted
// capabilities Drydock permits templates to add explicitly.
func ValidateCapAdd(value string) error {
	if _, ok := allowedCapAdd[value]; !ok {
		return fmt.Errorf("docker: unsupported cap_add %q", value)
	}
	return nil
}

// defaultLogConfig keeps container stdout/stderr bounded on small hosts.
var defaultLogConfig = container.LogConfig{
	Type: "json-file",
	Config: map[string]string{
		"max-size": "10m",
		"max-file": "3",
	},
}

// ErrNotFound is returned when a container is absent.
var ErrNotFound = errors.New("docker: not found")

// IsNotFound reports whether an error means the Docker object is absent.
func IsNotFound(err error) bool {
	return errors.Is(err, ErrNotFound) || errdefs.IsNotFound(err)
}

// Client is a thin wrapper over the Docker Engine SDK. It never executes a
// shell command.
type Client struct {
	cli *client.Client
}

// New connects using the standard Docker environment and negotiates the API
// version. With no DOCKER_HOST, the SDK uses /var/run/docker.sock on Linux.
func New() (*Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("docker: create client: %w", err)
	}
	return &Client{cli: cli}, nil
}

// NewWithClient wraps an existing SDK client, primarily for embedding.
func NewWithClient(cli *client.Client) *Client {
	return &Client{cli: cli}
}

// NewFromHTTPClient wraps an existing HTTP client whose Transport dials a
// Docker Unix socket, such as an SSH or agent tunnel transport.
func NewFromHTTPClient(httpClient *http.Client) (*Client, error) {
	if httpClient == nil {
		return nil, errors.New("docker: HTTP client is required")
	}
	cli, err := client.NewClientWithOpts(
		client.WithHost("http://docker"),
		client.WithHTTPClient(httpClient),
		client.WithVersion("1.45"),
	)
	if err != nil {
		return nil, fmt.Errorf("docker: create tunnel client: %w", err)
	}
	return &Client{cli: cli}, nil
}

// HTTPClient returns the underlying HTTP client bound to the Engine API.
func (c *Client) HTTPClient() *http.Client {
	if c == nil || c.cli == nil {
		return nil
	}
	return c.cli.HTTPClient()
}

// Close releases idle connections.
func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	return c.cli.Close()
}

// Ping verifies the daemon is reachable.
func (c *Client) Ping(ctx context.Context) error {
	if _, err := c.cli.Ping(ctx); err != nil {
		return fmt.Errorf("docker: ping: %w", err)
	}
	return nil
}

// ServerVersion returns the daemon version and negotiated API version.
func (c *Client) ServerVersion(ctx context.Context) (string, string, error) {
	version, err := c.cli.ServerVersion(ctx)
	if err != nil {
		return "", "", fmt.Errorf("docker: server version: %w", err)
	}
	return version.APIVersion, version.Version, nil
}

// NetworkName returns the deterministic per-project bridge network name.
func NetworkName(projectID string) (string, error) {
	if !safeName.MatchString(projectID) {
		return "", fmt.Errorf("docker: invalid project id %q", projectID)
	}
	return networkPrefix + projectID, nil
}

// ContainerName returns a deterministic, Docker-safe container name.
func ContainerName(projectID, deploymentID string) (string, error) {
	if !safeName.MatchString(projectID) {
		return "", fmt.Errorf("docker: invalid project id %q", projectID)
	}
	if !safeName.MatchString(deploymentID) {
		return "", fmt.Errorf("docker: invalid deployment id %q", deploymentID)
	}
	return "drydock-" + projectID + "-" + deploymentID, nil
}

// EnsureNetwork creates the isolated bridge network for a project when absent.
func (c *Client) EnsureNetwork(ctx context.Context, projectID string) (string, error) {
	name, err := NetworkName(projectID)
	if err != nil {
		return "", err
	}
	labels := map[string]string{LabelManagedBy: ManagedByValue, LabelProject: projectID}
	inspect, err := c.cli.NetworkInspect(ctx, name, network.InspectOptions{})
	if err == nil {
		if inspect.Labels[LabelManagedBy] != ManagedByValue || inspect.Labels[LabelProject] != projectID {
			return "", fmt.Errorf("docker: network %s exists but is not managed by Drydock", name)
		}
		if inspect.Driver != "bridge" {
			return "", fmt.Errorf("docker: network %s uses driver %q, want bridge", name, inspect.Driver)
		}
		return name, nil
	}
	if !errdefs.IsNotFound(err) {
		return "", fmt.Errorf("docker: inspect network %s: %w", name, err)
	}

	_, err = c.cli.NetworkCreate(ctx, name, network.CreateOptions{
		Driver: "bridge",
		Labels: labels,
		Options: map[string]string{
			"com.docker.network.bridge.host_binding_ipv4": "127.0.0.1",
		},
	})
	if err == nil {
		return name, nil
	}
	// A concurrent creator may have won the race.
	if inspect, inspectErr := c.cli.NetworkInspect(ctx, name, network.InspectOptions{}); inspectErr == nil {
		if inspect.Labels[LabelManagedBy] == ManagedByValue && inspect.Labels[LabelProject] == projectID {
			return name, nil
		}
	}
	return "", fmt.Errorf("docker: create network %s: %w", name, err)
}

// InspectImage returns the local image ID for ref without pulling. A missing
// image is reported as ErrNotFound.
func (c *Client) InspectImage(ctx context.Context, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", errors.New("docker: image reference is required")
	}
	inspect, err := c.cli.ImageInspect(ctx, ref)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return "", fmt.Errorf("docker: local image %s is not available: %w", ref, ErrNotFound)
		}
		return "", fmt.Errorf("docker: inspect local image %s: %w", ref, err)
	}
	return inspect.ID, nil
}

// EnsureImage inspects an image, pulling it when absent, and returns its ID.
func (c *Client) EnsureImage(ctx context.Context, ref, registryAuth string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", errors.New("docker: image reference is required")
	}
	inspect, err := c.cli.ImageInspect(ctx, ref)
	if err == nil {
		return inspect.ID, nil
	}
	if !errdefs.IsNotFound(err) {
		return "", fmt.Errorf("docker: inspect image %s: %w", ref, err)
	}

	stream, err := c.cli.ImagePull(ctx, ref, image.PullOptions{RegistryAuth: registryAuth})
	if err != nil {
		return "", fmt.Errorf("docker: pull image %s: %w", ref, err)
	}
	if err := drainPull(stream); err != nil {
		return "", fmt.Errorf("docker: pull image %s: %w", ref, err)
	}
	inspect, err = c.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("docker: inspect pulled image %s: %w", ref, err)
	}
	return inspect.ID, nil
}

func drainPull(r io.ReadCloser) error {
	defer r.Close()
	dec := json.NewDecoder(r)
	for {
		var msg struct {
			Error       string `json:"error"`
			ErrorDetail *struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if msg.ErrorDetail != nil && msg.ErrorDetail.Message != "" {
			return errors.New(msg.ErrorDetail.Message)
		}
		if msg.Error != "" {
			return errors.New(msg.Error)
		}
	}
}

// CreateAndStart creates a hardened container, starts it and resolves the
// loopback host port Docker allocated.
func (c *Client) CreateAndStart(ctx context.Context, spec ContainerSpec) (ContainerInfo, error) {
	if spec.Name == "" {
		name, err := ContainerName(spec.ProjectID, spec.DeploymentID)
		if err != nil {
			return ContainerInfo{}, err
		}
		spec.Name = name
	}
	if err := spec.validate(); err != nil {
		return ContainerInfo{}, err
	}
	cfg, host := containerConfigs(spec)
	resp, err := c.cli.ContainerCreate(ctx, cfg, host, nil, nil, spec.Name)
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("docker: create container %s: %w", spec.Name, err)
	}
	for _, network := range spec.ExtraNetworks {
		if network == "" || network == spec.NetworkName {
			continue
		}
		if err := c.cli.NetworkConnect(ctx, network, resp.ID, nil); err != nil {
			c.removeBestEffort(resp.ID)
			return ContainerInfo{}, fmt.Errorf("docker: attach container %s to %s: %w", spec.Name, network, err)
		}
	}
	startErr := c.cli.ContainerStart(ctx, resp.ID, container.StartOptions{})
	if startErr != nil {
		c.removeBestEffort(resp.ID)
		return ContainerInfo{}, fmt.Errorf("docker: start container %s: %w", spec.Name, startErr)
	}

	info, err := c.waitForPort(ctx, resp.ID, spec.port())
	if err != nil {
		c.removeBestEffort(resp.ID)
		return ContainerInfo{}, err
	}
	return info, nil
}

func (c *Client) waitForPort(ctx context.Context, id string, port nat.Port) (ContainerInfo, error) {
	deadline := time.Now().Add(3 * time.Second)
	for {
		info, err := c.inspect(ctx, id, port)
		if err != nil {
			return ContainerInfo{}, err
		}
		if info.HostPort > 0 {
			return info, nil
		}
		if time.Now().After(deadline) {
			return ContainerInfo{}, fmt.Errorf("docker: container %s has no loopback port for %s", id, port)
		}
		select {
		case <-ctx.Done():
			return ContainerInfo{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Inspect returns a container's health-relevant state.
func (c *Client) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	return c.inspect(ctx, id, "")
}

func (c *Client) inspect(ctx context.Context, id string, port nat.Port) (ContainerInfo, error) {
	resp, err := c.cli.ContainerInspect(ctx, id)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return ContainerInfo{}, ErrNotFound
		}
		return ContainerInfo{}, fmt.Errorf("docker: inspect container %s: %w", id, err)
	}
	info := ContainerInfo{ID: resp.ID, Name: resp.Name, Status: "", RestartCount: resp.RestartCount}
	if resp.State != nil {
		info.Running = resp.State.Running
		info.Restarting = resp.State.Restarting
		info.OOMKilled = resp.State.OOMKilled
		info.ExitCode = resp.State.ExitCode
		info.Status = string(resp.State.Status)
	}
	if port != "" && resp.NetworkSettings != nil {
		if bindings := resp.NetworkSettings.Ports[port]; len(bindings) > 0 {
			info.HostPort, _ = strconv.Atoi(bindings[0].HostPort)
		}
	}
	return info, nil
}

// ContainerStats is the lightweight CPU and memory sample used by the metrics
// sampler.
type ContainerStats struct {
	CPUPercent       float64
	MemoryRSSBytes   uint64
	MemoryLimitBytes uint64
}

// Stats reads one non-streaming Docker stats sample for a container.
func (c *Client) Stats(ctx context.Context, id string) (ContainerStats, error) {
	resp, err := c.cli.ContainerStats(ctx, id, false)
	if err != nil {
		if errdefs.IsNotFound(err) {
			return ContainerStats{}, ErrNotFound
		}
		return ContainerStats{}, fmt.Errorf("docker: stats container %s: %w", id, err)
	}
	defer resp.Body.Close()
	var raw container.StatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return ContainerStats{}, fmt.Errorf("docker: decode stats %s: %w", id, err)
	}
	return computeStats(raw), nil
}

func computeStats(raw container.StatsResponse) ContainerStats {
	var out ContainerStats
	cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage) - float64(raw.PreCPUStats.CPUUsage.TotalUsage)
	systemDelta := float64(raw.CPUStats.SystemUsage) - float64(raw.PreCPUStats.SystemUsage)
	online := raw.CPUStats.OnlineCPUs
	if online == 0 {
		online = uint32(len(raw.CPUStats.CPUUsage.PercpuUsage))
	}
	if online == 0 {
		online = 1
	}
	if systemDelta > 0 && cpuDelta > 0 {
		out.CPUPercent = (cpuDelta / systemDelta) * float64(online) * 100.0
	}
	rss := raw.MemoryStats.Stats["rss"]
	if rss == 0 && raw.MemoryStats.Usage > 0 {
		cache := raw.MemoryStats.Stats["cache"]
		if raw.MemoryStats.Usage > cache {
			rss = raw.MemoryStats.Usage - cache
		}
	}
	if rss == 0 {
		rss = raw.MemoryStats.Usage
	}
	out.MemoryRSSBytes = rss
	out.MemoryLimitBytes = raw.MemoryStats.Limit
	return out
}

// Stop stops a container gracefully. A missing container is not an error.
func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	secs := int(timeout.Round(time.Second) / time.Second)
	if secs < 0 {
		secs = 0
	}
	err := c.cli.ContainerStop(ctx, id, container.StopOptions{Timeout: &secs})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("docker: stop container %s: %w", id, err)
	}
	return nil
}

// Remove force-removes a container and its anonymous volumes.
func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("docker: remove container %s: %w", id, err)
	}
	return nil
}

func (c *Client) removeBestEffort(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Remove(ctx, id)
}

// RemoveImage deletes an image. A missing image is not an error.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	if strings.TrimSpace(ref) == "" {
		return errors.New("docker: image reference is required")
	}
	if _, err := c.cli.ImageRemove(ctx, ref, image.RemoveOptions{Force: false, PruneChildren: true}); err != nil {
		if errdefs.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("docker: remove image %s: %w", ref, err)
	}
	return nil
}

// BuildCachePrune removes unused Builder cache and returns reclaimed bytes.
func (c *Client) BuildCachePrune(ctx context.Context) (int64, error) {
	report, err := c.cli.BuildCachePrune(ctx, build.CachePruneOptions{All: false})
	if err != nil {
		return 0, fmt.Errorf("docker: prune build cache: %w", err)
	}
	if report == nil {
		return 0, nil
	}
	return int64(report.SpaceReclaimed), nil
}

// ListImages returns local image summaries, including intermediate/dangling
// images that are relevant to safe prune decisions.
func (c *Client) ListImages(ctx context.Context) ([]image.Summary, error) {
	images, err := c.cli.ImageList(ctx, image.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("docker: list images: %w", err)
	}
	return images, nil
}

// ListContainers returns container summaries. all=false returns only running
// containers.
func (c *Client) ListContainers(ctx context.Context, all bool) ([]container.Summary, error) {
	containers, err := c.cli.ContainerList(ctx, container.ListOptions{All: all})
	if err != nil {
		return nil, fmt.Errorf("docker: list containers: %w", err)
	}
	return containers, nil
}

// BuildCacheReclaimable reports unused Builder cache bytes without pruning.
func (c *Client) BuildCacheReclaimable(ctx context.Context) (int64, error) {
	usage, err := c.cli.DiskUsage(ctx, types.DiskUsageOptions{
		Types: []types.DiskUsageObject{types.BuildCacheObject},
	})
	if err != nil {
		return 0, fmt.Errorf("docker: build cache usage: %w", err)
	}
	var reclaimable int64
	for _, record := range usage.BuildCache {
		if record != nil && !record.InUse && record.Size > 0 {
			reclaimable += record.Size
		}
	}
	return reclaimable, nil
}

// DiskUsageReport is a compact, read-only summary for doctor diagnostics.
type DiskUsageReport struct {
	TotalImageBytes  int64 `json:"total_image_bytes"`
	ReclaimableBytes int64 `json:"reclaimable_bytes"`
	DanglingImages   int   `json:"dangling_images"`
	BuildCacheBytes  int64 `json:"build_cache_bytes"`
	Volumes          int   `json:"volumes"`
}

// DiskUsageReport summarizes image, unused build cache and volume usage without
// mutating the Docker host.
func (c *Client) DiskUsageReport(ctx context.Context) (DiskUsageReport, error) {
	usage, err := c.cli.DiskUsage(ctx, types.DiskUsageOptions{})
	if err != nil {
		return DiskUsageReport{}, fmt.Errorf("docker: disk usage: %w", err)
	}
	var report DiskUsageReport
	for _, img := range usage.Images {
		if img == nil {
			continue
		}
		report.TotalImageBytes += img.Size
		if imgIsDangling(img.RepoTags, img.RepoDigests) && img.Size > 0 {
			report.ReclaimableBytes += img.Size
			report.DanglingImages++
		}
	}
	for _, record := range usage.BuildCache {
		if record != nil && !record.InUse && record.Size > 0 {
			report.BuildCacheBytes += record.Size
			report.ReclaimableBytes += record.Size
		}
	}
	report.Volumes = len(usage.Volumes)
	return report, nil
}

func imgIsDangling(tags, digests []string) bool {
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !strings.HasPrefix(tag, "<none>") {
			return false
		}
	}
	for _, digest := range digests {
		digest = strings.TrimSpace(digest)
		if digest != "" && !strings.HasPrefix(digest, "<none>") {
			return false
		}
	}
	return true
}

// VolumeMount binds a named persistent Docker volume to a container path.
type VolumeMount struct {
	Name   string
	Target string
}

// ProjectVolumeName derives a stable named-volume name for one container
// volume path on one project. Reusing the same project and target across
// deployments keeps application data persistent.
func ProjectVolumeName(projectID, target string) (string, error) {
	if !safeName.MatchString(projectID) {
		return "", fmt.Errorf("docker: invalid project id %q", projectID)
	}
	if !validVolumeTarget(target) {
		return "", fmt.Errorf("docker: invalid volume target %q", target)
	}
	sum := sha256.Sum256([]byte(projectID + "\x00" + target))
	shortID := strings.TrimPrefix(projectID, "prj_")
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	return "drydock_app_" + shortID + "_" + hex.EncodeToString(sum[:6]), nil
}

func validVolumeTarget(target string) bool {
	if !strings.HasPrefix(target, "/") || target == "/" || strings.ContainsAny(target, ":\n\r\t ") {
		return false
	}
	return path.Clean(target) == target
}

// ValidateVolumePath reports whether target is a safe absolute container path
// for a named persistent volume mount.
func ValidateVolumePath(target string) bool { return validVolumeTarget(target) }

// ContainerSpec describes one app container. All values are explicit; nothing
// is inherited from a shell.
type ContainerSpec struct {
	ProjectID     string
	DeploymentID  string
	Name          string
	Image         string
	Cmd           []string
	Env           []string
	Labels        map[string]string
	NetworkName   string
	ContainerPort int
	MemoryBytes   int64
	NanoCPUs      int64
	PidsLimit     int64
	ExtraNetworks []string
	Volumes       []VolumeMount
	CapAdd        []string
}

func (s ContainerSpec) port() nat.Port {
	port := s.ContainerPort
	if port <= 0 {
		port = 3000
	}
	return nat.Port(fmt.Sprintf("%d/tcp", port))
}

func (s ContainerSpec) validate() error {
	if s.ProjectID == "" || s.DeploymentID == "" {
		return errors.New("docker: project and deployment ids are required")
	}
	if strings.TrimSpace(s.Image) == "" {
		return errors.New("docker: image is required")
	}
	if s.NetworkName == "" {
		return errors.New("docker: network name is required")
	}
	if s.MemoryBytes <= 0 || s.NanoCPUs <= 0 {
		return errors.New("docker: memory and CPU limits are required")
	}
	if s.PidsLimit < 0 {
		return errors.New("docker: pids limit cannot be negative")
	}
	if !safeName.MatchString(s.Name) {
		return fmt.Errorf("docker: invalid container name %q", s.Name)
	}
	seenCaps := make(map[string]struct{}, len(s.CapAdd))
	for _, capability := range s.CapAdd {
		if err := ValidateCapAdd(capability); err != nil {
			return err
		}
		if _, exists := seenCaps[capability]; exists {
			return fmt.Errorf("docker: duplicate cap_add %q", capability)
		}
		seenCaps[capability] = struct{}{}
	}
	seenTargets := make(map[string]struct{}, len(s.Volumes))
	for _, mount := range s.Volumes {
		if strings.TrimSpace(mount.Name) == "" || !safeName.MatchString(mount.Name) {
			return fmt.Errorf("docker: invalid volume name %q", mount.Name)
		}
		if !validVolumeTarget(mount.Target) {
			return fmt.Errorf("docker: invalid volume target %q", mount.Target)
		}
		if _, exists := seenTargets[mount.Target]; exists {
			return fmt.Errorf("docker: duplicate volume target %q", mount.Target)
		}
		seenTargets[mount.Target] = struct{}{}
	}
	return nil
}

// ContainerInfo is the subset of inspect data the deploy engine needs.
type ContainerInfo struct {
	ID           string
	Name         string
	Status       string
	Running      bool
	Restarting   bool
	OOMKilled    bool
	ExitCode     int
	RestartCount int
	HostPort     int
}

// containerConfigs builds the portable and host-specific configs. Kept pure
// so the security invariants are unit tested without a Docker daemon.
func containerConfigs(spec ContainerSpec) (*container.Config, *container.HostConfig) {
	port := spec.port()

	labels := make(map[string]string, len(spec.Labels)+3)
	for k, v := range spec.Labels {
		labels[k] = v
	}
	labels[LabelManagedBy] = ManagedByValue
	labels[LabelProject] = spec.ProjectID
	labels[LabelDeployment] = spec.DeploymentID

	cfg := &container.Config{
		Image:        spec.Image,
		Cmd:          strslice.StrSlice(append([]string(nil), spec.Cmd...)),
		Env:          append([]string(nil), spec.Env...),
		Labels:       labels,
		ExposedPorts: nat.PortSet{port: struct{}{}},
	}
	host := &container.HostConfig{
		NetworkMode: container.NetworkMode(spec.NetworkName),
		PortBindings: nat.PortMap{
			port: []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: ""}},
		},
		CapDrop:     strslice.StrSlice{"ALL"},
		CapAdd:      strslice.StrSlice(append([]string(nil), spec.CapAdd...)),
		SecurityOpt: []string{"no-new-privileges"},
		LogConfig:   defaultLogConfig,
		Resources: container.Resources{
			Memory:     spec.MemoryBytes,
			MemorySwap: spec.MemoryBytes,
			NanoCPUs:   spec.NanoCPUs,
		},
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		AutoRemove:    false,
	}
	if spec.PidsLimit > 0 {
		pids := spec.PidsLimit
		host.Resources.PidsLimit = &pids
	}
	if len(spec.Volumes) > 0 {
		host.Binds = make([]string, 0, len(spec.Volumes))
		for _, mount := range spec.Volumes {
			host.Binds = append(host.Binds, mount.Name+":"+mount.Target)
		}
	}
	return cfg, host
}

// DialAddress returns the loopback address Caddy should use for a candidate.
func DialAddress(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
