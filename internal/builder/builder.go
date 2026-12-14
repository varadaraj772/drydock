// Package builder implements Drydock's three-tier build pipeline.
package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

// DefaultRailpackBin is resolved from PATH.
const DefaultRailpackBin = "railpack"

// DefaultDockerBin is used for buildx.
const DefaultDockerBin = "docker"

var slugPattern = regexp.MustCompile(`[^a-z0-9_.-]+`)

// Options configures the builder.
type Options struct {
	RailpackBin      string
	DockerBin        string
	BuildkitHost     string
	Platform         string
	ManageBuildKit   bool
	BuildMemoryBytes int64
	Logger           *slog.Logger
	HTTPClient       HTTPDoer
}

// HTTPDoer is the subset of http.Client used by source fetching.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Builder runs local builds and generates CI workflows.
type Builder struct {
	opts   Options
	runner Runner
}

// New builds a builder.
func New(opts Options) *Builder {
	if opts.RailpackBin == "" {
		opts.RailpackBin = DefaultRailpackBin
	}
	if opts.DockerBin == "" {
		opts.DockerBin = DefaultDockerBin
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Platform == "" && runtime.GOOS == "linux" {
		opts.Platform = "linux/" + runtime.GOARCH
	}
	b := &Builder{opts: opts}
	b.runner = &ExecRunner{}
	return b
}

// SetRunner replaces the command runner, for tests.
func (b *Builder) SetRunner(r Runner) { b.runner = r }

// BuildRequest describes one local image build.
type BuildRequest struct {
	Project      db.Project
	DeploymentID string
	Config       db.BuildConfig
	RepoDir      string
	ImageRef     string
	CommitSHA    string
	BuildEnv     []string
	Logs         io.Writer
}

// BuildResult reports which tier produced the image.
type BuildResult struct {
	ImageRef string
	Tier     string
	Duration time.Duration
}

// Build executes tier 1 or tier 2.
func (b *Builder) Build(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	if req.RepoDir == "" {
		return nil, errors.New("builder: repo directory is required")
	}
	if req.ImageRef == "" {
		return nil, errors.New("builder: image reference is required")
	}
	if req.Config.BuildMode == "" {
		req.Config.BuildMode = db.BuildModeLocal
	}
	if req.Logs == nil {
		req.Logs = io.Discard
	}
	start := time.Now()
	dockerfile := req.Config.DockerfilePath
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	if info, err := os.Stat(filepath.Join(req.RepoDir, dockerfile)); err == nil && !info.IsDir() {
		if err := b.buildDockerfile(ctx, req, dockerfile); err != nil {
			return nil, err
		}
		return &BuildResult{ImageRef: req.ImageRef, Tier: "dockerfile", Duration: time.Since(start)}, nil
	}
	if err := b.buildRailpack(ctx, req); err != nil {
		return nil, err
	}
	return &BuildResult{ImageRef: req.ImageRef, Tier: "railpack", Duration: time.Since(start)}, nil
}

func (b *Builder) buildDockerfile(ctx context.Context, req BuildRequest, dockerfile string) error {
	args := []string{"buildx", "build", "--load", "--tag", req.ImageRef, "--file", dockerfile}
	if b.opts.Platform != "" {
		args = append(args, "--platform", b.opts.Platform)
	}
	memory := b.buildMemoryBytes(req.Config)
	if memory > 0 {
		args = append(args, "--resource", fmt.Sprintf("memory=%d", memory))
	}
	if req.Config.NanoCPUs > 0 {
		quota := req.Config.NanoCPUs / 10000
		if quota < 1000 {
			quota = 1000
		}
		args = append(args, "--resource", "cpu-period=100000", "--resource", fmt.Sprintf("cpu-quota=%d", quota))
	}
	for _, env := range req.BuildEnv {
		if strings.Contains(env, "=") {
			args = append(args, "--build-arg", env)
		}
	}
	args = append(args, req.RepoDir)
	return b.runner.Run(ctx, Command{
		Name:        b.opts.DockerBin,
		Args:        args,
		Dir:         req.RepoDir,
		Stdout:      req.Logs,
		Stderr:      req.Logs,
		MemoryBytes: memory,
		NanoCPUs:    req.Config.NanoCPUs,
		Label:       "dockerfile build",
	})
}

// RailpackPrepareArgs returns the prepare command arguments.
func (b *Builder) buildMemoryBytes(cfg db.BuildConfig) int64 {
	if cfg.BuildMemoryLimitMB > 0 {
		return cfg.BuildMemoryLimitMB << 20
	}
	if b.opts.BuildMemoryBytes > 0 {
		return b.opts.BuildMemoryBytes
	}
	return cfg.MemoryBytes
}

func (b *Builder) RailpackPrepareArgs(req BuildRequest, planPath, infoPath string) []string {
	args := []string{"prepare", req.RepoDir, "--plan-out", planPath, "--info-out", infoPath}
	return append(args, railpackOverrides(req.Config, req.BuildEnv)...)
}

// RailpackBuildArgs returns the build command arguments.
func (b *Builder) RailpackBuildArgs(req BuildRequest, cacheKey string) []string {
	args := []string{
		"build", req.RepoDir,
		"--name", req.ImageRef,
		"--cache-key", cacheKey,
		"--progress", "plain",
	}
	return append(args, railpackOverrides(req.Config, req.BuildEnv)...)
}

func railpackOverrides(cfg db.BuildConfig, buildEnv []string) []string {
	var args []string
	if cfg.BuildCmd != "" {
		args = append(args, "--build-cmd", cfg.BuildCmd)
	}
	if cfg.StartCmd != "" {
		args = append(args, "--start-cmd", cfg.StartCmd)
	}
	if cfg.InstallCmd != "" {
		args = append(args, "--env", "RAILPACK_INSTALL_CMD="+cfg.InstallCmd)
	}
	if cfg.OutputDir != "" {
		args = append(args, "--env", "RAILPACK_SPA_OUTPUT_DIR="+cfg.OutputDir)
	}
	// Values are injected through the process environment and referenced by
	// name so secrets do not appear in command arguments.
	for _, e := range buildEnv {
		name, _, ok := strings.Cut(e, "=")
		if ok && name != "" {
			args = append(args, "--env", name)
		}
	}
	return args
}

func (b *Builder) buildRailpack(ctx context.Context, req BuildRequest) error {
	memory := b.buildMemoryBytes(req.Config)
	tmp, err := os.MkdirTemp("", "drydock-railpack-*")
	if err != nil {
		return fmt.Errorf("builder: create plan directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	planPath := filepath.Join(tmp, "plan.json")
	infoPath := filepath.Join(tmp, "info.json")
	buildkitHost, err := b.ensureBuildKit(ctx, req.Project.ID, req.Config, req.Logs)
	if err != nil {
		return err
	}
	env := append([]string{}, req.BuildEnv...)
	if buildkitHost != "" {
		env = append(env, "BUILDKIT_HOST="+buildkitHost)
	}
	if memory > 0 {
		env = append(env, fmt.Sprintf("NODE_OPTIONS=--max-old-space-size=%d", memory/(1<<20)/2))
	}

	if err := b.runner.Run(ctx, Command{
		Name:        b.opts.RailpackBin,
		Args:        b.RailpackPrepareArgs(req, planPath, infoPath),
		Env:         env,
		Dir:         req.RepoDir,
		Stdout:      req.Logs,
		Stderr:      req.Logs,
		MemoryBytes: memory,
		NanoCPUs:    req.Config.NanoCPUs,
		Label:       "railpack prepare",
	}); err != nil {
		return fmt.Errorf("builder: railpack prepare: %w", err)
	}
	if err := b.runner.Run(ctx, Command{
		Name:        b.opts.RailpackBin,
		Args:        b.RailpackBuildArgs(req, cacheKey(req.Project)),
		Env:         env,
		Dir:         req.RepoDir,
		Stdout:      req.Logs,
		Stderr:      req.Logs,
		MemoryBytes: memory,
		NanoCPUs:    req.Config.NanoCPUs,
		Label:       "railpack build",
	}); err != nil {
		return fmt.Errorf("builder: railpack build: %w", err)
	}
	return nil
}

// LocalImageRef returns the deterministic local image name.
func LocalImageRef(slug, commit string) string {
	tag := "latest"
	commit = strings.TrimSpace(commit)
	if commit != "" {
		tag = slugPattern.ReplaceAllString(commit, "-")
		if len(tag) > 128 {
			tag = tag[:128]
		}
	}
	name := slugPattern.ReplaceAllString(strings.ToLower(slug), "-")
	name = strings.Trim(name, "-.")
	if name == "" {
		name = "app"
	}
	return "drydock/" + name + ":" + tag
}

// RemoteImageRef returns the GHCR tag convention used by the CI generator.
// The full commit SHA is used so workflow_run events can derive the same tag.
func RemoteImageRef(fullName, commit string) string {
	tag := strings.TrimSpace(commit)
	if tag == "" {
		tag = "latest"
	}
	return "ghcr.io/" + strings.ToLower(strings.TrimSpace(fullName)) + ":" + tag
}

func cacheKey(p db.Project) string {
	key := p.ID
	if key == "" {
		key = p.Slug
	}
	return slugPattern.ReplaceAllString(strings.ToLower(key), "-")
}
