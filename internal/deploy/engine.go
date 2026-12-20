// Package deploy implements Drydock's readiness-gated blue/green state
// machine. Docker and Caddy are injected as interfaces so the engine can be
// tested without a live daemon.
package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
)

// Sentinel errors returned by Deploy.
var (
	ErrDeployFailed = errors.New("deploy: failed")
	ErrRolledBack   = errors.New("deploy: rolled back")
)

type stabilityFailure struct {
	reason    string
	exitCode  int
	oomKilled bool
	err       error
}

func (f *stabilityFailure) Error() string { return f.err.Error() }

type deployFailure struct {
	reason    string
	message   string
	exitCode  int
	oomKilled bool
}

// Runtime is the Docker surface used by the engine.
type Runtime interface {
	EnsureNetwork(ctx context.Context, projectID string) (string, error)
	EnsureImage(ctx context.Context, ref, registryAuth string) (string, error)
	InspectImage(ctx context.Context, ref string) (string, error)
	CreateAndStart(ctx context.Context, spec docker.ContainerSpec) (docker.ContainerInfo, error)
	Inspect(ctx context.Context, id string) (docker.ContainerInfo, error)
	Stop(ctx context.Context, id string, timeout time.Duration) error
	Remove(ctx context.Context, id string) error
}

// Proxy is the Caddy surface used by the engine.
type Proxy interface {
	EnsureRoute(ctx context.Context, projectID, host, upstream string) error
	SwapUpstream(ctx context.Context, projectID, upstream string) error
	DeleteRoute(ctx context.Context, projectID string) error
}

// Pruner removes superseded images and stale cache after a successful deploy.
type Pruner interface {
	PruneProject(ctx context.Context, projectID string, retain int) error
}

// NodeResolver selects the Docker runtime and Caddy proxy for a project's
// assigned server. Local projects use the existing local runtime and proxy.
type NodeResolver interface {
	ResolveNode(ctx context.Context, serverID string) (Runtime, Proxy, error)
}

// HealthMode selects the readiness probe.
type HealthMode string

const (
	HealthHTTP HealthMode = "http"
	HealthTCP  HealthMode = "tcp"
)

// Options tunes timings. Zero values are replaced by production defaults.
type Options struct {
	HealthGrace       time.Duration
	HealthTimeout     time.Duration
	HealthInterval    time.Duration
	StabilityWindow   time.Duration
	StabilityInterval time.Duration
	DrainTimeout      time.Duration
	RetainImages      int
	ProberFactory     func(mode HealthMode, path string) Prober
	RootCtx           context.Context
}

// Defaults used in production.
const (
	DefaultHealthTimeout     = 60 * time.Second
	DefaultHealthInterval    = time.Second
	DefaultStabilityWindow   = 30 * time.Second
	DefaultStabilityInterval = time.Second
	DefaultDrainTimeout      = 10 * time.Second
	DefaultRetainImages      = 3
)

func (o Options) normalized() Options {
	if o.HealthTimeout <= 0 {
		o.HealthTimeout = DefaultHealthTimeout
	}
	if o.HealthInterval <= 0 {
		o.HealthInterval = DefaultHealthInterval
	}
	if o.StabilityWindow <= 0 {
		o.StabilityWindow = DefaultStabilityWindow
	}
	if o.StabilityInterval <= 0 {
		o.StabilityInterval = DefaultStabilityInterval
	}
	if o.DrainTimeout <= 0 {
		o.DrainTimeout = DefaultDrainTimeout
	}
	if o.RetainImages <= 0 {
		o.RetainImages = DefaultRetainImages
	}
	if o.ProberFactory == nil {
		o.ProberFactory = DefaultProber
	}
	if o.RootCtx == nil {
		o.RootCtx = context.Background()
	}
	return o
}

// Request describes one deployment attempt. Env must contain decrypted runtime
// variables only; build-time variables are not passed here.
type Request struct {
	ProjectID     string
	DeploymentID  string
	ImageRef      string
	CommitSHA     string
	Host          string
	Env           []string
	Command       []string
	RegistryAuth  string
	HealthMode    HealthMode
	HealthPath    string
	ExtraNetworks []string
	Volumes       []string
	CapAdd        []string

	// ConfigOnly reuses an existing local image ID instead of pulling or
	// building. The deployment still runs the normal readiness, proxy swap,
	// stability and rollback path.
	ConfigOnly bool
	ImageID    string
}

// Engine executes deployments.
type Engine struct {
	DB      *db.DB
	Runtime Runtime
	Proxy   Proxy
	Nodes   NodeResolver
	Pruner  Pruner
	Logger  *slog.Logger
	Report  func(context.Context, string, string)
	Options Options

	lockMu sync.Mutex
	locks  map[string]*projectGate
}

// projectGate serialises deployments for one project without holding a mutex
// while a caller waits. Waiting is context-aware so shutdown can cancel it.
type projectGate struct {
	token chan struct{}
}

func newProjectGate() *projectGate {
	gate := &projectGate{token: make(chan struct{}, 1)}
	gate.token <- struct{}{}
	return gate
}

func (g *projectGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-g.token:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *projectGate) release() {
	g.token <- struct{}{}
}

// New builds an engine.
func New(database *db.DB, runtime Runtime, proxy Proxy, opts Options) *Engine {
	logger := slog.Default()
	return &Engine{
		DB:      database,
		Runtime: runtime,
		Proxy:   proxy,
		Logger:  logger,
		Options: opts.normalized(),
		locks:   make(map[string]*projectGate),
	}
}

// Deploy drives the candidate from QUEUED to ACTIVE, or rolls it back.
func (e *Engine) Deploy(ctx context.Context, req Request) (*db.Deployment, error) {
	if e.DB == nil {
		return nil, errors.New("deploy: database is required")
	}
	if req.ProjectID == "" {
		return nil, errors.New("deploy: project id is required")
	}
	// This per-project gate is the only lock held across runtime waits. It is
	// scoped to one project, so unrelated projects, API reads and webhook
	// writes continue while a release is in flight. No DB transaction or
	// shared mutex is held here.
	unlock, err := e.lockProject(ctx, req.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("deploy: wait for project: %w", err)
	}
	defer unlock()

	project, err := e.DB.GetProject(ctx, req.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("deploy: load project: %w", err)
	}
	build, err := e.DB.GetBuildConfig(ctx, project.ID)
	if err != nil {
		return nil, fmt.Errorf("deploy: load build config: %w", err)
	}
	runtimeRuntime, proxy := e.Runtime, e.Proxy
	if e.Nodes != nil {
		resolvedRuntime, resolvedProxy, err := e.Nodes.ResolveNode(ctx, project.ServerID)
		if err != nil {
			return nil, fmt.Errorf("deploy: resolve node %s: %w", project.ServerID, err)
		}
		runtimeRuntime, proxy = resolvedRuntime, resolvedProxy
	}
	if runtimeRuntime == nil || proxy == nil {
		return nil, errors.New("deploy: database, runtime and proxy are required")
	}
	fail := func(fctx context.Context, dep *db.Deployment, stage string, cause error) (*db.Deployment, error) {
		return e.failWithRuntime(runtimeRuntime, fctx, dep, stage, cause)
	}

	dep, err := e.prepareDeployment(ctx, project.ID, req)
	if err != nil {
		return nil, err
	}

	host, err := e.ensureRoute(ctx, project.ID, req.Host)
	if err != nil {
		return fail(ctx, dep, "route", err)
	}

	previous, err := e.DB.ActiveDeployment(ctx, project.ID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return fail(ctx, dep, "active deployment", err)
	}
	if errors.Is(err, db.ErrNotFound) || (previous != nil && previous.ID == dep.ID) {
		previous = nil
	}
	if previous != nil && previous.HostPort <= 0 {
		// Without a dialable previous upstream there is nothing to roll back to.
		previous = nil
	}
	if previous != nil {
		dep.PreviousDeploymentID = previous.ID
		if err := e.DB.SetDeploymentPrevious(ctx, dep.ID, previous.ID); err != nil {
			return fail(ctx, dep, "record previous deployment", err)
		}
	}

	if dep.Status != db.DeployQueued && dep.Status != db.DeployBuilding {
		if err := e.transition(ctx, dep, db.DeployQueued); err != nil {
			return fail(ctx, dep, "queue", err)
		}
	}

	if req.ConfigOnly {
		imageID := dep.ImageID
		if imageID == "" {
			imageID = req.ImageID
		}
		resolved, err := runtimeRuntime.InspectImage(ctx, imageID)
		if err != nil {
			return fail(ctx, dep, "local image", fmt.Errorf(
				"no local image is available for config reload; deploy the project once first: %w", err))
		}
		dep.ImageID = resolved
		if err := e.DB.UpdateDeployment(ctx, dep); err != nil {
			return fail(ctx, dep, "record image", err)
		}
	} else {
		// PULLING
		if err := e.transition(ctx, dep, db.DeployPulling); err != nil {
			return fail(ctx, dep, "pull state", err)
		}
		imageID, err := runtimeRuntime.EnsureImage(ctx, dep.ImageRef, req.RegistryAuth)
		if err != nil {
			return fail(ctx, dep, "pull image", err)
		}
		dep.ImageID = imageID
		if err := e.DB.UpdateDeployment(ctx, dep); err != nil {
			return fail(ctx, dep, "record image", err)
		}
		// Track the pulled image immediately so failed candidates can be pruned
		// by a later GC pass instead of leaking on disk.
		if err := e.DB.RecordImage(ctx, project.ID, dep.ImageRef, dep.ImageID); err != nil {
			e.Logger.Warn("record candidate image failed", "project", project.ID, "err", err)
		}
	}

	// STARTING_CANDIDATE
	if err := e.transition(ctx, dep, db.DeployStarting); err != nil {
		return fail(ctx, dep, "start state", err)
	}
	network, err := runtimeRuntime.EnsureNetwork(ctx, project.ID)
	if err != nil {
		return fail(ctx, dep, "network", err)
	}
	var volumeMounts []docker.VolumeMount
	if len(req.Volumes) > 0 {
		ensurer, ok := runtimeRuntime.(interface {
			EnsureVolume(ctx context.Context, name string, labels map[string]string) error
		})
		if !ok {
			return fail(ctx, dep, "volume", errors.New("runtime does not support persistent volumes"))
		}
		seen := make(map[string]struct{}, len(req.Volumes))
		for _, target := range req.Volumes {
			if _, exists := seen[target]; exists {
				continue
			}
			seen[target] = struct{}{}
			name, err := docker.ProjectVolumeName(project.ID, target)
			if err != nil {
				return fail(ctx, dep, "volume", err)
			}
			if err := ensurer.EnsureVolume(ctx, name, map[string]string{
				docker.LabelManagedBy: docker.ManagedByValue,
				docker.LabelProject:   project.ID,
				"drydock.target":      target,
			}); err != nil {
				return fail(ctx, dep, "volume", err)
			}
			volumeMounts = append(volumeMounts, docker.VolumeMount{Name: name, Target: target})
		}
	}
	containerName, err := docker.ContainerName(project.ID, dep.ID)
	if err != nil {
		return fail(ctx, dep, "container name", err)
	}
	memory, cpus := build.MemoryBytes, build.NanoCPUs
	if memory <= 0 {
		memory = 512 << 20
	}
	if cpus <= 0 {
		cpus = 1_000_000_000
	}
	imageForContainer := dep.ImageRef
	if req.ConfigOnly && dep.ImageID != "" {
		imageForContainer = dep.ImageID
	}
	info, err := runtimeRuntime.CreateAndStart(ctx, docker.ContainerSpec{
		ProjectID:     project.ID,
		DeploymentID:  dep.ID,
		Name:          containerName,
		Image:         imageForContainer,
		Cmd:           req.Command,
		Env:           req.Env,
		NetworkName:   network,
		ContainerPort: build.ContainerPort,
		MemoryBytes:   memory,
		NanoCPUs:      cpus,
		PidsLimit:     build.PidsLimit,
		ExtraNetworks: req.ExtraNetworks,
		Volumes:       volumeMounts,
		CapAdd:        append([]string(nil), req.CapAdd...),
	})
	if err != nil {
		return fail(ctx, dep, "start candidate", err)
	}
	dep.ContainerID = info.ID
	dep.HostPort = info.HostPort
	if err := e.DB.SetDeploymentRuntime(ctx, dep.ID, dep.ImageRef, dep.ImageID, info.ID, info.HostPort); err != nil {
		return fail(ctx, dep, "record candidate", err)
	}

	// HEALTH_CHECKING
	if err := e.transition(ctx, dep, db.DeployHealthChecking); err != nil {
		return fail(ctx, dep, "health state", err)
	}
	mode := req.HealthMode
	if mode == "" {
		mode = HealthHTTP
	}
	healthPath := req.HealthPath
	if healthPath == "" {
		healthPath = build.HealthPath
	}
	if healthPath == "" || healthPath == "tcp" {
		mode = HealthTCP
	}
	if err := e.waitHealthy(ctx, e.Options.ProberFactory(mode, healthPath), info.HostPort); err != nil {
		return fail(ctx, dep, "health check", err)
	}

	// SWITCHING_PROXY
	if err := e.transition(ctx, dep, db.DeploySwitchingProxy); err != nil {
		return fail(ctx, dep, "proxy state", err)
	}
	candidateDial := docker.DialAddress(info.HostPort)
	routeRestore := func(rctx context.Context) error {
		if previous != nil {
			return proxy.EnsureRoute(rctx, project.ID, host, docker.DialAddress(previous.HostPort))
		}
		return proxy.DeleteRoute(rctx, project.ID)
	}
	switchErr := error(nil)
	if previous != nil {
		// Pin the route to the known-good upstream first so a failed swap can
		// never leave traffic pointing at a half-registered candidate.
		if err := proxy.EnsureRoute(ctx, project.ID, host, docker.DialAddress(previous.HostPort)); err != nil {
			switchErr = fmt.Errorf("pin previous upstream: %w", err)
		} else if err := proxy.SwapUpstream(ctx, project.ID, candidateDial); err != nil {
			switchErr = err
		}
	} else if err := proxy.EnsureRoute(ctx, project.ID, host, candidateDial); err != nil {
		switchErr = err
	}
	if switchErr != nil {
		rctx, cancel := cleanupContext()
		if restoreErr := routeRestore(rctx); restoreErr != nil {
			e.Logger.Error("restore previous route after failed swap", "project", project.ID, "err", restoreErr)
		}
		cancel()
		return fail(ctx, dep, "switch proxy", switchErr)
	}

	// DRAINING_OLD: watch the new container while the old one still runs.
	if err := e.transition(ctx, dep, db.DeployDrainingOld); err != nil {
		return fail(ctx, dep, "drain state", err)
	}
	if err := e.monitorStability(ctx, runtimeRuntime, info.ID, info.RestartCount); err != nil {
		failure := deployFailure{
			reason:  "stability",
			message: "post-switch stability: " + err.Error(),
		}
		var stableErr *stabilityFailure
		if errors.As(err, &stableErr) {
			failure.reason = stableErr.reason
			failure.exitCode = stableErr.exitCode
			failure.oomKilled = stableErr.oomKilled
		}
		return e.rollback(dep, previous, host, failure, runtimeRuntime, proxy)
	}

	// ACTIVE
	if previous != nil && previous.ContainerID != "" {
		drainCtx, cancel := cleanupContext()
		if err := runtimeRuntime.Stop(drainCtx, previous.ContainerID, e.Options.DrainTimeout); err != nil {
			e.Logger.Warn("stop previous container failed", "deployment", previous.ID, "err", err)
		}
		if err := runtimeRuntime.Remove(drainCtx, previous.ContainerID); err != nil {
			e.Logger.Warn("remove previous container failed", "deployment", previous.ID, "err", err)
		}
		cancel()
	}
	if previous != nil {
		if err := e.DB.SetDeploymentStatus(ctx, previous.ID, db.DeploySuperseded, previous.Error); err != nil {
			e.Logger.Warn("mark previous deployment superseded failed", "deployment", previous.ID, "err", err)
		}
	}
	if err := e.DB.SetRouteDeployment(ctx, project.ID, dep.ID); err != nil {
		e.Logger.Warn("record route deployment failed", "project", project.ID, "err", err)
	}
	if err := e.DB.RecordImage(ctx, project.ID, dep.ImageRef, dep.ImageID); err != nil {
		e.Logger.Warn("record image failed", "project", project.ID, "err", err)
	}
	if err := e.transition(ctx, dep, db.DeployActive); err != nil {
		return fail(ctx, dep, "activate", err)
	}
	eventType := "deploy"
	if req.ConfigOnly {
		eventType = "reload"
	}
	e.recordEvent(ctx, project.ID, eventType, dep.ImageRef)
	if previous != nil && previous.ImageRef != "" {
		configJSON, _ := json.Marshal(build)
		if err := e.DB.SetProjectPreviousHealthy(ctx, project.ID, previous.ImageRef, previous.ImageID, previous.CommitSHA, string(configJSON)); err != nil {
			e.Logger.Warn("record previous healthy checkpoint failed", "project", project.ID, "err", err)
		}
	}

	if e.Pruner != nil && !req.ConfigOnly {
		go e.prune(project.ID)
	}
	return dep, nil
}

func (e *Engine) prepareDeployment(ctx context.Context, projectID string, req Request) (*db.Deployment, error) {
	if req.DeploymentID != "" {
		dep, err := e.DB.GetDeployment(ctx, req.DeploymentID)
		if err != nil {
			return nil, fmt.Errorf("deploy: load deployment: %w", err)
		}
		if dep.ProjectID != projectID {
			return nil, errors.New("deploy: deployment does not belong to project")
		}
		if req.ImageRef != "" && dep.ImageRef == "" {
			dep.ImageRef = req.ImageRef
		}
		if req.CommitSHA != "" && dep.CommitSHA == "" {
			dep.CommitSHA = req.CommitSHA
		}
		if req.ImageID != "" && dep.ImageID == "" {
			dep.ImageID = req.ImageID
		}
		if req.ConfigOnly && dep.ImageID == "" {
			return nil, errors.New("deploy: config reload requires an existing local image")
		}
		if dep.ImageRef == "" {
			return nil, errors.New("deploy: image reference is required")
		}
		return dep, nil
	}
	if req.ImageRef == "" {
		return nil, errors.New("deploy: image reference is required")
	}
	if req.ConfigOnly && req.ImageID == "" {
		return nil, errors.New("deploy: config reload requires an existing local image")
	}
	dep := &db.Deployment{
		ProjectID: projectID,
		Status:    db.DeployQueued,
		ImageRef:  req.ImageRef,
		CommitSHA: req.CommitSHA,
		ImageID:   req.ImageID,
	}
	if err := e.DB.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	return dep, nil
}

func (e *Engine) ensureRoute(ctx context.Context, projectID, requestedHost string) (string, error) {
	route, err := e.DB.GetRoute(ctx, projectID)
	host := requestedHost
	if err == nil {
		if host == "" {
			host = route.Host
		}
	} else if !errors.Is(err, db.ErrNotFound) {
		return "", err
	}
	if host == "" {
		return "", errors.New("project has no route host")
	}
	caddyID := "drydock_route_" + projectID
	if err == nil && route.Host == host && route.CaddyID == caddyID {
		return host, nil
	}
	if err := e.DB.UpsertRoute(ctx, projectID, host, caddyID); err != nil {
		return "", err
	}
	return host, nil
}

func (e *Engine) transition(ctx context.Context, dep *db.Deployment, status string) error {
	dep.Status = status
	if err := e.DB.UpdateDeployment(ctx, dep); err != nil {
		return fmt.Errorf("record %s: %w", status, err)
	}
	e.report(ctx, dep.ID, status)
	return nil
}

func (e *Engine) report(ctx context.Context, deploymentID, status string) {
	if e.Report != nil {
		e.Report(context.WithoutCancel(ctx), deploymentID, status)
	}
}

func (e *Engine) recordEvent(ctx context.Context, projectID, eventType, detail string) {
	if e.DB == nil || projectID == "" {
		return
	}
	if err := e.DB.InsertMetricEvent(ctx, projectID, eventType, detail); err != nil {
		e.Logger.Warn("record metric event failed", "project", projectID, "event", eventType, "err", err)
	}
}

// fail cleans up a candidate before any traffic switch and records FAILED.
func (e *Engine) failWithRuntime(runtime Runtime, _ context.Context, dep *db.Deployment, stage string, cause error) (*db.Deployment, error) {
	ctx, cancel := cleanupContext()
	defer cancel()
	if dep.ContainerID != "" && runtime != nil {
		if err := runtime.Remove(ctx, dep.ContainerID); err != nil {
			e.Logger.Warn("remove failed candidate", "container", dep.ContainerID, "err", err)
		}
	}
	reason := stage + ": " + cause.Error()
	dep.Status = db.DeployFailed
	dep.Error = reason
	dep.FailureReason = failureReasonForStage(stage)
	dep.FailureExitCode = 0
	dep.FailureOOMKilled = false
	if err := e.DB.UpdateDeployment(ctx, dep); err != nil {
		e.Logger.Error("record failed deployment", "deployment", dep.ID, "err", err)
	}
	e.report(ctx, dep.ID, db.DeployFailed)
	return dep, fmt.Errorf("%w: %s", ErrDeployFailed, reason)
}

func (e *Engine) rollback(dep *db.Deployment, previous *db.Deployment, host string, failure deployFailure, runtime Runtime, proxy Proxy) (*db.Deployment, error) {
	ctx, cancel := cleanupContext()
	defer cancel()

	routeErr := error(nil)
	if previous != nil {
		upstream := docker.DialAddress(previous.HostPort)
		if err := proxy.SwapUpstream(ctx, dep.ProjectID, upstream); err != nil {
			routeErr = err
			if err := proxy.EnsureRoute(ctx, dep.ProjectID, host, upstream); err != nil {
				routeErr = fmt.Errorf("%v; fallback ensure failed: %w", routeErr, err)
			}
		}
		_ = e.DB.SetRouteDeployment(ctx, dep.ProjectID, previous.ID)
	} else {
		if err := proxy.DeleteRoute(ctx, dep.ProjectID); err != nil {
			routeErr = err
		}
		_ = e.DB.SetRouteDeployment(ctx, dep.ProjectID, "")
	}
	if dep.ContainerID != "" {
		if err := runtime.Remove(ctx, dep.ContainerID); err != nil {
			e.Logger.Warn("remove rolled back candidate", "container", dep.ContainerID, "err", err)
		}
	}
	reason := failure.message
	if reason == "" {
		reason = "post-switch stability failure"
	}
	if routeErr != nil {
		reason += "; proxy restore failed: " + routeErr.Error()
	}
	dep.Status = db.DeployRolledBack
	dep.Error = reason
	dep.FailureReason = failure.reason
	dep.FailureExitCode = failure.exitCode
	dep.FailureOOMKilled = failure.oomKilled
	if dep.FailureReason == "" {
		dep.FailureReason = "stability"
	}
	if err := e.DB.UpdateDeployment(ctx, dep); err != nil {
		e.Logger.Error("record rolled back deployment", "deployment", dep.ID, "err", err)
	}
	if failure.oomKilled {
		e.recordEvent(ctx, dep.ProjectID, "oom_kill", fmt.Sprintf("exit_code=%d", failure.exitCode))
	} else if failure.reason == "exit_code" || failure.reason == "restart_loop" {
		e.recordEvent(ctx, dep.ProjectID, "exit", fmt.Sprintf("exit_code=%d", failure.exitCode))
	}
	e.recordEvent(ctx, dep.ProjectID, "rollback", dep.FailureReason)
	e.report(ctx, dep.ID, db.DeployRolledBack)
	return dep, fmt.Errorf("%w: %s", ErrRolledBack, reason)
}

func (e *Engine) monitorStability(ctx context.Context, runtime Runtime, containerID string, baselineRestarts int) error {
	deadline := time.Now().Add(e.Options.StabilityWindow)
	for {
		info, err := runtime.Inspect(ctx, containerID)
		if err != nil {
			return &stabilityFailure{reason: "inspect_failed", err: fmt.Errorf("inspect candidate: %w", err)}
		}
		switch {
		case info.OOMKilled:
			return &stabilityFailure{
				reason: "oom_killed", exitCode: info.ExitCode, oomKilled: true,
				err: errors.New("candidate was OOM killed"),
			}
		case info.Restarting || info.RestartCount > baselineRestarts:
			return &stabilityFailure{
				reason: "restart_loop", exitCode: info.ExitCode,
				err: fmt.Errorf("candidate restart loop (restarts %d)", info.RestartCount),
			}
		case !info.Running:
			return &stabilityFailure{
				reason: "exit_code", exitCode: info.ExitCode,
				err: fmt.Errorf("candidate exited with code %d", info.ExitCode),
			}
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		wait := e.Options.StabilityInterval
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return &stabilityFailure{reason: "stability_interrupted", err: ctx.Err()}
		case <-t.C:
		}
	}
}

func (e *Engine) waitHealthy(ctx context.Context, prober Prober, port int) error {
	if e.Options.HealthGrace > 0 {
		t := time.NewTimer(e.Options.HealthGrace)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	deadline := time.Now().Add(e.Options.HealthTimeout)
	var last error
	for {
		if err := prober.Probe(ctx, port); err == nil {
			return nil
		} else {
			last = err
		}
		if !time.Now().Before(deadline) {
			if last == nil {
				last = errors.New("health check timed out")
			}
			return fmt.Errorf("health check timed out after %s: %w", e.Options.HealthTimeout, last)
		}
		wait := e.Options.HealthInterval
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (e *Engine) prune(projectID string) {
	ctx, cancel := context.WithTimeout(e.Options.RootCtx, 2*time.Minute)
	defer cancel()
	if err := e.Pruner.PruneProject(ctx, projectID, e.Options.RetainImages); err != nil {
		e.Logger.Warn("image prune failed", "project", projectID, "err", err)
	}
}

func (e *Engine) lockProject(ctx context.Context, projectID string) (func(), error) {
	e.lockMu.Lock()
	if e.locks == nil {
		e.locks = make(map[string]*projectGate)
	}
	gate, ok := e.locks[projectID]
	if !ok {
		gate = newProjectGate()
		e.locks[projectID] = gate
	}
	e.lockMu.Unlock()
	if err := gate.acquire(ctx); err != nil {
		return nil, err
	}
	return gate.release, nil
}

func cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 20*time.Second)
}

func failureReasonForStage(stage string) string {
	stage = strings.ReplaceAll(stage, " ", "_")
	stage = strings.ReplaceAll(stage, "-", "_")
	if stage == "" {
		return "unknown"
	}
	switch stage {
	case "health_check":
		return "health_probe"
	case "switch_proxy":
		return "proxy_switch"
	case "start_candidate":
		return "start_candidate"
	}
	return stage
}
