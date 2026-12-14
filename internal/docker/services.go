package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/errdefs"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

// InternalNetworkName is the shared bridge for app/service resolution.
const InternalNetworkName = "drydock-internal"

// EnsureInternalNetwork creates the shared service bridge when absent.
func (c *Client) EnsureInternalNetwork(ctx context.Context) (string, error) {
	labels := map[string]string{LabelManagedBy: ManagedByValue}
	inspect, err := c.cli.NetworkInspect(ctx, InternalNetworkName, network.InspectOptions{})
	if err == nil {
		if inspect.Driver != "bridge" || inspect.Labels[LabelManagedBy] != ManagedByValue {
			return "", fmt.Errorf("docker: network %s exists but is not managed by Drydock", InternalNetworkName)
		}
		return InternalNetworkName, nil
	}
	if !errdefs.IsNotFound(err) {
		return "", fmt.Errorf("docker: inspect internal network: %w", err)
	}
	_, err = c.cli.NetworkCreate(ctx, InternalNetworkName, network.CreateOptions{
		Driver: "bridge",
		Labels: labels,
	})
	if err == nil {
		return InternalNetworkName, nil
	}
	if inspect, inspectErr := c.cli.NetworkInspect(ctx, InternalNetworkName, network.InspectOptions{}); inspectErr == nil &&
		inspect.Driver == "bridge" && inspect.Labels[LabelManagedBy] == ManagedByValue {
		return InternalNetworkName, nil
	}
	return "", fmt.Errorf("docker: create internal network: %w", err)
}

// EnsureVolume creates or reuses a named Docker volume.
func (c *Client) EnsureVolume(ctx context.Context, name string, labels map[string]string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("docker: volume name is required")
	}
	all := map[string]string{LabelManagedBy: ManagedByValue}
	for k, v := range labels {
		all[k] = v
	}
	_, err := c.cli.VolumeCreate(ctx, volume.CreateOptions{Name: name, Labels: all})
	if err != nil {
		return fmt.Errorf("docker: create volume %s: %w", name, err)
	}
	return nil
}

// RemoveVolume removes a named volume. A missing volume is not an error.
func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	if err := c.cli.VolumeRemove(ctx, name, false); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("docker: remove volume %s: %w", name, err)
	}
	return nil
}

// ServiceSpec describes a long-lived database add-on container.
type ServiceSpec struct {
	ServiceID          string
	Name               string
	Image              string
	Env                []string
	Cmd                []string
	Labels             map[string]string
	NetworkName        string
	VolumeName         string
	VolumeTarget       string
	ConfigVolumeName   string
	ConfigVolumeTarget string
	ContainerPort      int
	ExposePort         bool
	MemoryBytes        int64
	NanoCPUs           int64
	PidsLimit          int64
	StopTimeout        time.Duration
}

func (s ServiceSpec) validate() error {
	if s.ServiceID == "" || s.Name == "" || s.Image == "" || s.NetworkName == "" ||
		s.VolumeName == "" || s.VolumeTarget == "" {
		return errors.New("docker: service id, name, image, network, and volume are required")
	}
	if !safeName.MatchString(s.Name) {
		return fmt.Errorf("docker: invalid service name %q", s.Name)
	}
	if s.MemoryBytes < 0 || s.NanoCPUs < 0 || s.PidsLimit < 0 {
		return errors.New("docker: service resource limits cannot be negative")
	}
	return nil
}

// CreateService creates and starts a stateful service container.
func (c *Client) CreateService(ctx context.Context, spec ServiceSpec) (ContainerInfo, error) {
	if err := spec.validate(); err != nil {
		return ContainerInfo{}, err
	}
	cfg, host := serviceConfigs(spec)
	resp, err := c.cli.ContainerCreate(ctx, cfg, host, nil, nil, spec.Name)
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("docker: create service %s: %w", spec.Name, err)
	}
	if err := c.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		c.removeBestEffort(resp.ID)
		return ContainerInfo{}, fmt.Errorf("docker: start service %s: %w", spec.Name, err)
	}
	return c.Inspect(ctx, resp.ID)
}

// StartContainer starts an existing stopped container.
func (c *Client) StartContainer(ctx context.Context, id string) error {
	if err := c.cli.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return fmt.Errorf("docker: start container %s: %w", id, err)
	}
	return nil
}

// InspectPort returns inspect state and the host port for a container port.
func (c *Client) InspectPort(ctx context.Context, id string, containerPort int) (ContainerInfo, error) {
	if containerPort <= 0 {
		return c.Inspect(ctx, id)
	}
	return c.inspect(ctx, id, nat.Port(fmt.Sprintf("%d/tcp", containerPort)))
}

// CopyFromContainer returns a tar stream for a path inside a container.
func (c *Client) CopyFromContainer(ctx context.Context, id, path string) (io.ReadCloser, error) {
	reader, _, err := c.cli.CopyFromContainer(ctx, id, path)
	if err != nil {
		return nil, fmt.Errorf("docker: archive %s from %s: %w", path, id, err)
	}
	return reader, nil
}

// CopyToContainer extracts a tar stream into a path inside a container.
func (c *Client) CopyToContainer(ctx context.Context, id, path string, reader io.Reader) error {
	if err := c.cli.CopyToContainer(ctx, id, path, reader, container.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("docker: restore archive to %s in %s: %w", path, id, err)
	}
	return nil
}

// Exec runs a command inside a container. It streams stdin, stdout and stderr
// through the Docker Engine exec API. A non-zero exit code is an error.
func (c *Client) Exec(ctx context.Context, id string, cmd, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(cmd) == 0 {
		return errors.New("docker: exec command is required")
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	created, err := c.cli.ContainerExecCreate(ctx, id, container.ExecOptions{
		Cmd:          cmd,
		Env:          env,
		AttachStdin:  stdin != nil,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return fmt.Errorf("docker: create exec %s: %w", cmd[0], err)
	}
	attach, err := c.cli.ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{})
	if err != nil {
		return fmt.Errorf("docker: attach exec %s: %w", cmd[0], err)
	}
	defer attach.Close()
	if err := c.cli.ContainerExecStart(ctx, created.ID, container.ExecStartOptions{}); err != nil {
		return fmt.Errorf("docker: start exec %s: %w", cmd[0], err)
	}

	var stderrBuf bytes.Buffer
	stderrWriter := io.MultiWriter(stderr, &stderrBuf)
	stdinErr := make(chan error, 1)
	if stdin != nil {
		go func() {
			_, err := io.Copy(attach.Conn, stdin)
			if closeErr := attach.CloseWrite(); err == nil {
				err = closeErr
			}
			stdinErr <- err
		}()
	} else {
		_ = attach.CloseWrite()
	}
	_, copyErr := stdcopy.StdCopy(stdout, stderrWriter, attach.Reader)
	if stdin != nil {
		if err := <-stdinErr; err != nil && copyErr == nil {
			copyErr = err
		}
	}
	inspect, inspectErr := c.cli.ContainerExecInspect(ctx, created.ID)
	if inspectErr != nil {
		return fmt.Errorf("docker: inspect exec %s: %w", cmd[0], inspectErr)
	}
	if inspect.ExitCode != 0 {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", inspect.ExitCode)
		}
		return fmt.Errorf("docker: exec %s failed: %s", cmd[0], msg)
	}
	if copyErr != nil {
		return fmt.Errorf("docker: stream exec %s: %w", cmd[0], copyErr)
	}
	return nil
}

// serviceConfigs builds a service container's config and host config. Kept pure
// so volume, network and cgroup invariants can be tested without Docker.
func serviceConfigs(spec ServiceSpec) (*container.Config, *container.HostConfig) {
	labels := make(map[string]string, len(spec.Labels)+2)
	for k, v := range spec.Labels {
		labels[k] = v
	}
	labels[LabelManagedBy] = ManagedByValue
	labels["drydock.service"] = spec.ServiceID

	stopSeconds := int(spec.StopTimeout / time.Second)
	cfg := &container.Config{
		Image:       spec.Image,
		Env:         append([]string(nil), spec.Env...),
		Cmd:         append([]string(nil), spec.Cmd...),
		Hostname:    spec.Name,
		Labels:      labels,
		StopTimeout: &stopSeconds,
	}
	binds := []string{spec.VolumeName + ":" + spec.VolumeTarget}
	if spec.ConfigVolumeName != "" && spec.ConfigVolumeTarget != "" {
		binds = append(binds, spec.ConfigVolumeName+":"+spec.ConfigVolumeTarget)
	}
	host := &container.HostConfig{
		NetworkMode:   container.NetworkMode(spec.NetworkName),
		Binds:         binds,
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		LogConfig:     defaultLogConfig,
	}
	if spec.ContainerPort > 0 {
		port := nat.Port(fmt.Sprintf("%d/tcp", spec.ContainerPort))
		cfg.ExposedPorts = nat.PortSet{port: struct{}{}}
		if spec.ExposePort {
			host.PortBindings = nat.PortMap{
				port: []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: ""}},
			}
		}
	}
	if spec.MemoryBytes > 0 {
		host.Resources.Memory = spec.MemoryBytes
		host.Resources.MemorySwap = spec.MemoryBytes
	}
	if spec.NanoCPUs > 0 {
		host.Resources.NanoCPUs = spec.NanoCPUs
	}
	if spec.PidsLimit > 0 {
		pids := spec.PidsLimit
		host.Resources.PidsLimit = &pids
	}
	return cfg, host
}
