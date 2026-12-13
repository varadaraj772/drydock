package builder

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

// ensureBuildKit returns a BuildKit host pinned to the project's memory and CPU
// limits. A persistent buildx builder keeps caches between local builds.
func (b *Builder) ensureBuildKit(ctx context.Context, projectID string, cfg db.BuildConfig, logs io.Writer) (string, error) {
	if b.opts.BuildkitHost != "" {
		return b.opts.BuildkitHost, nil
	}
	if !b.opts.ManageBuildKit {
		return "", nil
	}
	if strings.TrimSpace(b.opts.DockerBin) == "" {
		return "", fmt.Errorf("builder: docker binary is required for managed BuildKit")
	}
	name := "drydock-" + strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(projectID), "-"), "-")
	containerName := "buildx_buildkit_" + name + "0"
	host := "docker-container://" + containerName

	// Reuse an existing builder so layer and mount caches survive.
	if err := b.runCLI(ctx, nil, b.opts.DockerBin, "buildx", "inspect", name); err == nil {
		if cfg.MemoryBytes > 0 {
			if err := b.runCLI(ctx, logs, b.opts.DockerBin,
				"update", "--memory", fmt.Sprintf("%d", cfg.MemoryBytes),
				"--memory-swap", fmt.Sprintf("%d", cfg.MemoryBytes),
				containerName); err != nil {
				return "", fmt.Errorf("builder: update BuildKit memory limit: %w", err)
			}
		}
		if cfg.NanoCPUs > 0 {
			quota := cfg.NanoCPUs / 10000
			if quota < 1000 {
				quota = 1000
			}
			if err := b.runCLI(ctx, logs, b.opts.DockerBin,
				"update", "--cpu-period", "100000", "--cpu-quota", fmt.Sprintf("%d", quota),
				containerName); err != nil {
				return "", fmt.Errorf("builder: update BuildKit CPU limit: %w", err)
			}
		}
		_ = b.runCLI(ctx, nil, b.opts.DockerBin, "start", containerName)
		return host, nil
	}

	args := []string{"buildx", "create", "--name", name, "--driver", "docker-container", "--bootstrap"}
	if cfg.MemoryBytes > 0 {
		args = append(args,
			"--driver-opt", fmt.Sprintf("memory=%d", cfg.MemoryBytes),
			"--driver-opt", fmt.Sprintf("memory-swap=%d", cfg.MemoryBytes))
	}
	if cfg.NanoCPUs > 0 {
		quota := cfg.NanoCPUs / 10000
		if quota < 1000 {
			quota = 1000
		}
		args = append(args, "--driver-opt", "cpu-period=100000", "--driver-opt", fmt.Sprintf("cpu-quota=%d", quota))
	}
	if err := b.runCLI(ctx, logs, b.opts.DockerBin, args...); err != nil {
		return "", fmt.Errorf("builder: create limited BuildKit builder: %w", err)
	}
	return host, nil
}

func (b *Builder) runCLI(ctx context.Context, logs io.Writer, bin string, args ...string) error {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	if logs != nil {
		cmd.Stdout = logs
		cmd.Stderr = logs
	}
	if err := cmd.Run(); err != nil {
		if runCtx.Err() != nil {
			return runCtx.Err()
		}
		return err
	}
	return nil
}
