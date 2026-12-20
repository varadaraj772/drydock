// Package pipeline orchestrates source fetch, local builds, image deploys,
// rollback and live logs.
package pipeline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/logstream"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/redact"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// ErrRemoteBuild indicates a remote-mode project must be deployed by CI.
var ErrRemoteBuild = errors.New("pipeline: project uses remote builds")

// ErrImageProject indicates an image-source project cannot be source-built.
var ErrImageProject = errors.New("pipeline: project deploys a prebuilt image")

// ErrNoPreviousImage indicates there is no stable rollback checkpoint.
var ErrNoPreviousImage = errors.New("pipeline: no previous healthy image available")

// ErrNoLocalImage indicates a config reload has no active or checkpointed
// local image to reuse.
var ErrNoLocalImage = errors.New("pipeline: no active or checkpointed local image available; deploy the project once first")

// ImageBuilder is the builder surface used by the pipeline.
type ImageBuilder interface {
	Fetch(ctx context.Context, req builder.FetchRequest) error
	Build(ctx context.Context, req builder.BuildRequest) (*builder.BuildResult, error)
}

// Deployer is the deploy engine surface used by the pipeline.
type Deployer interface {
	Deploy(ctx context.Context, req deploy.Request) (*db.Deployment, error)
}

// VolumeRemover removes a named volume when an initial template deployment
// fails before becoming active.
type VolumeRemover interface {
	RemoveVolume(ctx context.Context, name string) error
}

// RouteDeleter removes a project route from the reverse proxy.
type RouteDeleter interface {
	DeleteRoute(ctx context.Context, projectID string) error
}

// SecretProvider is the secrets surface used by the pipeline.
type SecretProvider interface {
	BuildEnv(ctx context.Context, projectID string) ([]string, error)
	RuntimeEnv(ctx context.Context, projectID string) ([]string, error)
	Redactor() *redact.Redactor
	NewRedactor(ctx context.Context) (*redact.Redactor, error)
}

// TokenSource issues GitHub installation tokens for private source fetch.
type TokenSource interface {
	InstallationToken(ctx context.Context, installationID int64) (string, time.Time, error)
}

// ServiceProvider supplies linked database add-on environment variables.
type ServiceProvider interface {
	HasLinks(ctx context.Context, projectID string) (bool, error)
	EnsureInternalNetwork(ctx context.Context) (string, error)
	EnvForProject(ctx context.Context, projectID string) ([]string, error)
}

// RegistryProvider resolves encrypted registry credentials for image pulls.
type RegistryProvider interface {
	AuthForProject(ctx context.Context, project *db.Project) (string, error)
}

// Notifier delivers deployment lifecycle events.
type Notifier interface {
	Enqueue(notify.Event)
}

// Options wires the pipeline.
type Options struct {
	DB            *db.DB
	Secrets       SecretProvider
	Builder       ImageBuilder
	Deployer      Deployer
	Tokens        TokenSource
	Services      ServiceProvider
	Registry      RegistryProvider
	Notifier      Notifier
	Hub           *logstream.Hub
	DataDir       string
	Logger        *slog.Logger
	RootCtx       context.Context
	VolumeRemover VolumeRemover
	RouteDeleter  RouteDeleter
}

// Pipeline launches background build and deploy jobs.
type Pipeline struct {
	db            *db.DB
	secrets       SecretProvider
	builder       ImageBuilder
	deployer      Deployer
	tokens        TokenSource
	services      ServiceProvider
	registry      RegistryProvider
	notifier      Notifier
	hub           *logstream.Hub
	dataDir       string
	log           *slog.Logger
	root          context.Context
	volumeRemover VolumeRemover
	routeDeleter  RouteDeleter

	lockMu sync.Mutex
	locks  map[string]*projectGate
	wg     sync.WaitGroup
}

// projectGate serialises builds and deploys for one project. Waiting is
// context-aware so shutdown can cancel queued work.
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

// New builds a pipeline.
func New(opts Options) *Pipeline {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Hub == nil {
		opts.Hub = logstream.NewHub()
	}
	if opts.RootCtx == nil {
		opts.RootCtx = context.Background()
	}
	return &Pipeline{
		db: opts.DB, secrets: opts.Secrets, builder: opts.Builder, deployer: opts.Deployer,
		tokens: opts.Tokens, services: opts.Services, registry: opts.Registry, notifier: opts.Notifier,
		hub: opts.Hub, dataDir: opts.DataDir, log: opts.Logger,
		root: opts.RootCtx, volumeRemover: opts.VolumeRemover, routeDeleter: opts.RouteDeleter,
		locks: make(map[string]*projectGate),
	}
}

// Hub returns the shared log hub.
func (p *Pipeline) Hub() *logstream.Hub { return p.hub }

// Wait blocks for background jobs during shutdown.
func (p *Pipeline) Wait() { p.wg.Wait() }

// BuildAndDeploy queues a local source build and deploy.
func (p *Pipeline) BuildAndDeploy(ctx context.Context, projectID, commit string) (*db.Deployment, error) {
	project, cfg, err := p.projectConfig(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project.SourceType == db.SourceImage {
		return nil, ErrImageProject
	}
	if cfg.BuildMode == db.BuildModeRemote {
		return nil, ErrRemoteBuild
	}
	if commit != "" {
		if existing, findErr := p.db.FindDeploymentByCommit(ctx, projectID, commit); findErr == nil && deploymentInProgress(existing.Status) {
			return existing, nil
		}
	}
	dep := &db.Deployment{
		ProjectID: projectID,
		Status:    db.DeployBuilding,
		CommitSHA: commit,
	}
	if err := p.db.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	tag := commit
	if tag == "" {
		tag = dep.ID
	}
	dep.ImageRef = builder.LocalImageRef(project.Slug, tag)
	if err := p.db.UpdateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.start(func() { p.runBuild(project.ID, dep.ID) })
	return dep, nil
}

// DeployImage queues a deployment from an existing image.
func (p *Pipeline) DeployImage(ctx context.Context, projectID, imageRef, commit string) (*db.Deployment, error) {
	if imageRef == "" {
		return nil, errors.New("pipeline: image reference is required")
	}
	dep := &db.Deployment{
		ProjectID: projectID,
		Status:    db.DeployQueued,
		CommitSHA: commit,
		ImageRef:  imageRef,
	}
	if err := p.db.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.start(func() { p.runDeploy(projectID, dep.ID) })
	return dep, nil
}

// DeployProjectImage deploys the project's configured prebuilt image.
func (p *Pipeline) DeployProjectImage(ctx context.Context, projectID string) (*db.Deployment, error) {
	project, err := p.db.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(project.ImageRef) == "" {
		return nil, errors.New("pipeline: project has no image reference")
	}
	return p.DeployImage(ctx, projectID, project.ImageRef, "")
}

// QueueRemote records a push and waits for the CI image webhook.
func (p *Pipeline) QueueRemote(ctx context.Context, projectID, commit string) (*db.Deployment, error) {
	project, cfg, err := p.projectConfig(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if cfg.BuildMode != db.BuildModeRemote {
		return p.BuildAndDeploy(ctx, projectID, commit)
	}
	if existing, err := p.db.FindDeploymentByCommit(ctx, projectID, commit); err == nil && deploymentInProgress(existing.Status) {
		return existing, nil
	}
	if existing, err := p.db.FindQueuedDeploymentByCommit(ctx, projectID, commit); err == nil {
		return existing, nil
	}
	image := builder.RemoteImageRef(project.RepoFullName, commit)
	dep := &db.Deployment{
		ProjectID: projectID,
		Status:    db.DeployQueued,
		CommitSHA: commit,
		ImageRef:  image,
	}
	if err := p.db.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.writeLog(projectID, dep.ID, "Waiting for the remote CI image "+image)
	return dep, nil
}

// AcceptRemote starts a queued remote deployment once CI has pushed its image.
func (p *Pipeline) AcceptRemote(ctx context.Context, projectID, commit, imageRef string) (*db.Deployment, error) {
	if imageRef == "" {
		return nil, errors.New("pipeline: image reference is required")
	}
	// CI can notify both through a custom build webhook and a workflow_run
	// event. Treat the second notification as idempotent.
	if existing, err := p.db.FindDeploymentByCommit(ctx, projectID, commit); err == nil && existing.ImageRef == imageRef {
		switch existing.Status {
		case db.DeployQueued:
			existing.ImageRef = imageRef
			existing.Status = db.DeployPulling
			if err := p.db.UpdateDeployment(ctx, existing); err != nil {
				return nil, err
			}
			p.writeLog(projectID, existing.ID, "Remote image received: "+imageRef)
			p.start(func() { p.runDeploy(projectID, existing.ID) })
			return existing, nil
		case db.DeployActive, db.DeployBuilding, db.DeployPulling, db.DeployStarting,
			db.DeployHealthChecking, db.DeploySwitchingProxy, db.DeployDrainingOld:
			return existing, nil
		}
	}
	dep, err := p.db.FindQueuedDeploymentByCommit(ctx, projectID, commit)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return p.DeployImage(ctx, projectID, imageRef, commit)
		}
		return nil, err
	}
	dep.ImageRef = imageRef
	dep.Status = db.DeployPulling
	if err := p.db.UpdateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.writeLog(projectID, dep.ID, "Remote image received: "+imageRef)
	p.start(func() { p.runDeploy(projectID, dep.ID) })
	return dep, nil
}

// RollbackProject deploys the project's last healthy image without a rebuild.
func (p *Pipeline) RollbackProject(ctx context.Context, projectID string) (*db.Deployment, error) {
	project, err := p.db.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project.PreviousHealthyImageRef == "" {
		return nil, ErrNoPreviousImage
	}
	return p.DeployImage(ctx, projectID, project.PreviousHealthyImageRef, project.PreviousHealthyCommit)
}

// ReloadProject runs a fast config-only blue/green deploy from the project's
// active or checkpointed local image without rebuilding or repulling.
func (p *Pipeline) ReloadProject(ctx context.Context, projectID string) (*db.Deployment, error) {
	project, err := p.db.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	imageRef, imageID, commit := "", "", ""
	active, err := p.db.ActiveDeployment(ctx, projectID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	if err == nil && active != nil && active.ImageID != "" && active.ImageRef != "" {
		imageRef, imageID, commit = active.ImageRef, active.ImageID, active.CommitSHA
	}
	if imageID == "" && project.PreviousHealthyImageID != "" && project.PreviousHealthyImageRef != "" {
		imageRef = project.PreviousHealthyImageRef
		imageID = project.PreviousHealthyImageID
		commit = project.PreviousHealthyCommit
	}
	if imageID == "" || imageRef == "" {
		return nil, ErrNoLocalImage
	}
	dep := &db.Deployment{
		ProjectID: projectID,
		Status:    db.DeployQueued,
		CommitSHA: commit,
		ImageRef:  imageRef,
		ImageID:   imageID,
	}
	if err := p.db.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.writeLog(projectID, dep.ID, "Config reload requested using local image "+imageRef)
	p.start(func() { p.runReload(projectID, dep.ID, imageID) })
	return dep, nil
}

// Rollback redeploys an earlier image through the blue/green engine.
func (p *Pipeline) Rollback(ctx context.Context, target *db.Deployment) (*db.Deployment, error) {
	if target == nil || target.ProjectID == "" {
		return nil, errors.New("pipeline: deployment is required")
	}
	if target.ImageRef == "" {
		return nil, errors.New("pipeline: target has no image to roll back to")
	}
	dep := &db.Deployment{
		ProjectID:            target.ProjectID,
		Status:               db.DeployQueued,
		CommitSHA:            target.CommitSHA,
		ImageRef:             target.ImageRef,
		PreviousDeploymentID: target.ID,
	}
	if err := p.db.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	p.writeLog(target.ProjectID, dep.ID, "Rollback requested to image "+target.ImageRef)
	p.start(func() { p.runDeploy(target.ProjectID, dep.ID) })
	return dep, nil
}

func (p *Pipeline) runBuild(projectID, deploymentID string) {
	// Serialise only this project's build and deploy work. The gate is
	// context-aware and never holds a database transaction or global mutex.
	unlock, err := p.lock(p.root, projectID)
	if err != nil {
		p.log.Warn("build lock canceled", "project", projectID, "deployment", deploymentID, "err", err)
		return
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(p.root, 2*time.Hour)
	defer cancel()

	project, cfg, err := p.projectConfig(ctx, projectID)
	if err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	dep, err := p.db.GetDeployment(ctx, deploymentID)
	if err != nil {
		p.log.Error("load build deployment", "deployment", deploymentID, "err", err)
		return
	}
	sink := p.sink(ctx, deploymentID)
	defer sink.Close()
	p.writeLogWriter(deploymentID, sink, "Build started for "+project.RepoFullName)

	src := filepath.Join(p.dataDir, "builds", deploymentID)
	defer os.RemoveAll(src)
	token := p.sourceToken(ctx, project)
	ref := dep.CommitSHA
	if ref == "" {
		ref = project.Branch
	}
	if err := p.builder.Fetch(ctx, builder.FetchRequest{
		FullName: project.RepoFullName,
		Ref:      ref,
		Token:    token,
		Dest:     src,
	}); err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	buildEnv, err := p.secrets.BuildEnv(ctx, projectID)
	if err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	result, err := p.builder.Build(ctx, builder.BuildRequest{
		Project:      *project,
		DeploymentID: dep.ID,
		Config:       *cfg,
		RepoDir:      src,
		ImageRef:     dep.ImageRef,
		CommitSHA:    dep.CommitSHA,
		BuildEnv:     buildEnv,
		Logs:         sink,
	})
	if err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	p.writeLogWriter(deploymentID, sink, "Build complete via "+result.Tier+": "+result.ImageRef)
	sink.Close()
	p.runDeployLocked(projectID, deploymentID)
}

func (p *Pipeline) runDeploy(projectID, deploymentID string) {
	unlock, err := p.lock(p.root, projectID)
	if err != nil {
		p.log.Warn("deploy lock canceled", "project", projectID, "deployment", deploymentID, "err", err)
		return
	}
	defer unlock()
	p.runDeployLocked(projectID, deploymentID)
}

func (p *Pipeline) runReload(projectID, deploymentID, imageID string) {
	unlock, err := p.lock(p.root, projectID)
	if err != nil {
		p.log.Warn("reload lock canceled", "project", projectID, "deployment", deploymentID, "err", err)
		return
	}
	defer unlock()
	p.runDeployLockedWithOptions(projectID, deploymentID, true, imageID)
}

func (p *Pipeline) runDeployLocked(projectID, deploymentID string) {
	p.runDeployLockedWithOptions(projectID, deploymentID, false, "")
}

func (p *Pipeline) runDeployLockedWithOptions(projectID, deploymentID string, configOnly bool, imageID string) {
	ctx, cancel := context.WithTimeout(p.root, 45*time.Minute)
	defer cancel()

	project, cfg, err := p.projectConfig(ctx, projectID)
	if err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	env, err := p.secrets.RuntimeEnv(ctx, projectID)
	if err != nil {
		p.failBuild(deploymentID, err)
		return
	}
	var extraNetworks []string
	if p.services != nil {
		linked, err := p.services.HasLinks(ctx, projectID)
		if err != nil {
			p.failBuild(deploymentID, err)
			return
		}
		if linked {
			serviceEnv, err := p.services.EnvForProject(ctx, projectID)
			if err != nil {
				p.failBuild(deploymentID, err)
				return
			}
			env = append(env, serviceEnv...)
			network, err := p.services.EnsureInternalNetwork(ctx)
			if err != nil {
				p.failBuild(deploymentID, err)
				return
			}
			extraNetworks = []string{network}
		}
	}
	action := "Deploying candidate for "
	if configOnly {
		action = "Reloading configuration for "
	}
	p.writeLog(projectID, deploymentID, action+project.Slug)
	_, err = p.deployer.Deploy(ctx, deploy.Request{
		ProjectID:     projectID,
		DeploymentID:  deploymentID,
		Env:           env,
		RegistryAuth:  p.registryAuth(ctx, project),
		ExtraNetworks: extraNetworks,
		Volumes:       append([]string(nil), cfg.Volumes...),
		CapAdd:        append([]string(nil), cfg.CapAdd...),
		ConfigOnly:    configOnly,
		ImageID:       imageID,
	})
	if err != nil {
		p.writeLog(projectID, deploymentID, "Deploy finished with error: "+err.Error())
	} else {
		p.writeLog(projectID, deploymentID, "Deployment active")
	}
	p.emitDeploymentEvent(projectID, deploymentID)
	if err == nil {
		if project.TemplateInitialPending {
			if clearErr := p.db.SetProjectTemplateInitialPending(ctx, project.ID, false); clearErr != nil {
				p.log.Warn("clear template initial pending flag failed", "project", project.ID, "err", clearErr)
			}
		}
		return
	}
	if project.TemplateInitialPending {
		p.cleanupFailedTemplateProject(project, cfg)
	}
}

func (p *Pipeline) cleanupFailedTemplateProject(project *db.Project, cfg *db.BuildConfig) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if p.routeDeleter != nil {
		if err := p.routeDeleter.DeleteRoute(ctx, project.ID); err != nil {
			p.log.Warn("remove Caddy route for failed template project failed", "project", project.ID, "err", err)
		}
	}
	if p.volumeRemover != nil && cfg != nil {
		for _, target := range cfg.Volumes {
			name, err := docker.ProjectVolumeName(project.ID, target)
			if err != nil {
				p.log.Warn("derive volume name for failed template project failed", "project", project.ID, "target", target, "err", err)
				continue
			}
			if err := p.volumeRemover.RemoveVolume(ctx, name); err != nil {
				p.log.Warn("remove volume for failed template project failed", "project", project.ID, "volume", name, "err", err)
			}
		}
	}
	if err := p.db.DeleteProject(ctx, project.ID); err != nil {
		p.log.Error("remove failed template project failed", "project", project.ID, "err", err)
		return
	}
	p.log.Info("cleaned up failed initial template deployment", "project", project.ID, "slug", project.Slug)
}

// emitDeploymentEvent sends a terminal deployment outcome to notification
// targets. The call is non-blocking.
func (p *Pipeline) emitDeploymentEvent(projectID, deploymentID string) {
	if p.notifier == nil {
		return
	}
	ctx, cancel := context.WithTimeout(p.root, 5*time.Second)
	defer cancel()
	dep, err := p.db.GetDeployment(ctx, deploymentID)
	if err != nil {
		p.log.Warn("load deployment for notification failed", "deployment", deploymentID, "err", err)
		return
	}
	project, err := p.db.GetProject(ctx, projectID)
	if err != nil {
		p.log.Warn("load project for notification failed", "project", projectID, "err", err)
		return
	}
	name := ""
	switch dep.Status {
	case db.DeployActive:
		name = notify.EventDeploySucceeded
	case db.DeployRolledBack:
		name = notify.EventDeployRolledBack
	case db.DeployFailed:
		name = notify.EventDeployFailed
	default:
		return
	}
	event := notify.Event{
		Name:      name,
		Timestamp: time.Now().UTC(),
		Project:   notify.Project{ID: project.ID, Name: project.Name, Slug: project.Slug},
		Deployment: notify.Deployment{
			ID: dep.ID, Status: dep.Status, ImageRef: dep.ImageRef,
			CommitSHA: dep.CommitSHA, Error: dep.Error,
		},
	}
	if dep.Status != db.DeployActive {
		stage, message := splitStage(dep.Error)
		event.Diagnostics = &notify.Diagnostics{
			Stage: stage, Error: message, ContainerID: dep.ContainerID, HostPort: dep.HostPort,
		}
	}
	p.notifier.Enqueue(event)
}

func splitStage(message string) (string, string) {
	stage, rest, ok := strings.Cut(message, ": ")
	if !ok {
		return "deploy", message
	}
	return stage, rest
}

func (p *Pipeline) projectConfig(ctx context.Context, projectID string) (*db.Project, *db.BuildConfig, error) {
	project, err := p.db.GetProject(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := p.db.GetBuildConfig(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	return project, cfg, nil
}

func (p *Pipeline) registryAuth(ctx context.Context, project *db.Project) string {
	if p.registry != nil && strings.TrimSpace(project.RegistryID) != "" {
		auth, err := p.registry.AuthForProject(ctx, project)
		if err != nil {
			p.log.Warn("registry credential failed", "project", project.ID, "registry", project.RegistryID, "err", err)
			return ""
		}
		return auth
	}
	return p.githubRegistryAuth(ctx, project)
}

func (p *Pipeline) githubRegistryAuth(ctx context.Context, project *db.Project) string {
	if p.tokens == nil || project.InstallationID == nil || *project.InstallationID == 0 {
		return ""
	}
	token, _, err := p.tokens.InstallationToken(ctx, *project.InstallationID)
	if err != nil || token == "" {
		return ""
	}
	payload, err := json.Marshal(map[string]string{
		"username": "x-access-token", "password": token, "serveraddress": "ghcr.io",
	})
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(payload)
}

func (p *Pipeline) sourceToken(ctx context.Context, project *db.Project) string {
	if p.tokens == nil || project.InstallationID == nil || *project.InstallationID == 0 {
		return ""
	}
	token, _, err := p.tokens.InstallationToken(ctx, *project.InstallationID)
	if err != nil {
		p.log.Warn("github installation token failed", "project", project.ID, "err", err)
		return ""
	}
	return token
}

func (p *Pipeline) failBuild(deploymentID string, cause error) {
	ctx, cancel := context.WithTimeout(p.root, 10*time.Second)
	defer cancel()
	if dep, err := p.db.GetDeployment(ctx, deploymentID); err == nil {
		dep.Status = db.DeployFailed
		dep.Error = cause.Error()
		_ = p.db.UpdateDeployment(ctx, dep)
		p.writeLog(dep.ProjectID, deploymentID, "Failed: "+cause.Error())
		p.emitDeploymentEvent(dep.ProjectID, deploymentID)
		if project, projectErr := p.db.GetProject(ctx, dep.ProjectID); projectErr == nil && project.TemplateInitialPending {
			cfg, _ := p.db.GetBuildConfig(ctx, dep.ProjectID)
			p.cleanupFailedTemplateProject(project, cfg)
		}
	} else {
		p.log.Error("record build failure", "deployment", deploymentID, "err", err)
	}
}

func (p *Pipeline) sink(ctx context.Context, deploymentID string) *logstream.Sink {
	r, err := p.secrets.NewRedactor(ctx)
	if err != nil {
		p.log.Warn("redactor creation failed; using empty redactor", "err", err)
		r = redact.New()
	}
	return logstream.NewSink(p.db, p.hub, r, deploymentID, "stdout")
}

func (p *Pipeline) writeLogWriter(deploymentID string, w io.Writer, line string) {
	if r := p.secrets.Redactor(); r != nil {
		line = r.RedactString(line)
	}
	_, _ = io.WriteString(w, line+"\n")
	_ = deploymentID
}

func (p *Pipeline) writeLog(projectID, deploymentID, line string) {
	if r := p.secrets.Redactor(); r != nil {
		line = r.RedactString(line)
	}
	if len(line) > logstream.MaxLineBytes {
		line = line[:logstream.MaxLineBytes] + " [truncated]"
	}
	ctx, cancel := context.WithTimeout(p.root, 5*time.Second)
	defer cancel()
	entry, err := p.db.AppendLog(ctx, deploymentID, "stdout", line)
	if err != nil {
		p.log.Warn("append log failed", "deployment", deploymentID, "err", err)
		return
	}
	p.hub.Publish(*entry)
	_ = projectID
}

// ReportStatus is installed on the deploy engine to stream stage changes.
func (p *Pipeline) ReportStatus(ctx context.Context, deploymentID, status string) {
	if dep, err := p.db.GetDeployment(ctx, deploymentID); err == nil {
		p.writeLog(dep.ProjectID, deploymentID, "Stage: "+status)
	}
}

func deploymentInProgress(status string) bool {
	switch status {
	case db.DeployQueued, db.DeployBuilding, db.DeployPulling, db.DeployStarting,
		db.DeployHealthChecking, db.DeploySwitchingProxy, db.DeployDrainingOld:
		return true
	default:
		return false
	}
}

func (p *Pipeline) start(fn func()) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		fn()
	}()
}

func (p *Pipeline) lock(ctx context.Context, projectID string) (func(), error) {
	p.lockMu.Lock()
	gate := p.locks[projectID]
	if gate == nil {
		gate = newProjectGate()
		p.locks[projectID] = gate
	}
	p.lockMu.Unlock()
	if err := gate.acquire(ctx); err != nil {
		return nil, err
	}
	return gate.release, nil
}

// Ensure compile-time compatibility.
var (
	_ ImageBuilder   = (*builder.Builder)(nil)
	_ SecretProvider = (*secrets.Manager)(nil)
)
