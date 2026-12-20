package pipeline_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/redact"
)

type fakeBuilder struct {
	mu        sync.Mutex
	fetched   int
	builds    int
	buildErr  error
	lastBuild builder.BuildRequest
	gate      chan struct{}
	entered   chan struct{}
}

func (f *fakeBuilder) Fetch(context.Context, builder.FetchRequest) error {
	if f.entered != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetched++
	return nil
}

func (f *fakeBuilder) Build(_ context.Context, req builder.BuildRequest) (*builder.BuildResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds++
	f.lastBuild = req
	if f.buildErr != nil {
		return nil, f.buildErr
	}
	return &builder.BuildResult{ImageRef: req.ImageRef, Tier: "railpack"}, nil
}

type fakeDeployer struct {
	mu     sync.Mutex
	reqs   []deploy.Request
	ch     chan deploy.Request
	err    error
	db     *db.DB
	status string
}

func (f *fakeDeployer) Deploy(ctx context.Context, req deploy.Request) (*db.Deployment, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.ch != nil {
		f.ch <- req
	}
	status := f.status
	if status == "" {
		status = db.DeployActive
	}
	if f.db != nil {
		if dep, err := f.db.GetDeployment(ctx, req.DeploymentID); err == nil {
			dep.Status = status
			if f.err != nil {
				dep.Error = f.err.Error()
			}
			_ = f.db.UpdateDeployment(ctx, dep)
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return &db.Deployment{ID: req.DeploymentID, ProjectID: req.ProjectID, Status: status}, nil
}

type fakeServices struct{}

func (fakeServices) HasLinks(context.Context, string) (bool, error) { return true, nil }
func (fakeServices) EnsureInternalNetwork(context.Context) (string, error) {
	return "drydock-internal", nil
}
func (fakeServices) EnvForProject(context.Context, string) ([]string, error) {
	return []string{"DATABASE_URL=postgres://app:secret@drydock-svc-db:5432/app"}, nil
}

type fakeSecrets struct {
	r *redact.Redactor
}

func (f fakeSecrets) BuildEnv(context.Context, string) ([]string, error) {
	return []string{"BUILD_ONLY=1"}, nil
}
func (f fakeSecrets) RuntimeEnv(context.Context, string) ([]string, error) {
	return []string{"RUNTIME_SECRET=runtime-value"}, nil
}
func (f fakeSecrets) Redactor() *redact.Redactor { return f.r }
func (f fakeSecrets) NewRedactor(context.Context) (*redact.Redactor, error) {
	return f.r, nil
}

func fixture(t *testing.T, mode string) (*db.DB, *db.Project, *db.Deployment) {
	t.Helper()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()
	p, err := d.CreateProject(ctx, "Pipeline", "pipeline-"+db.NewID(""), "https://github.com/acme/demo.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := d.GetBuildConfig(ctx, p.ID)
	cfg.BuildMode = mode
	cfg.HealthPath = "/"
	cfg.ContainerPort = 3000
	_ = d.SaveBuildConfig(ctx, *cfg)
	_ = d.UpsertRoute(ctx, p.ID, "pipe.example.com", "drydock_route_"+p.ID)
	old := &db.Deployment{ProjectID: p.ID, Status: db.DeployActive, ImageRef: "old:1", ImageID: "sha256:old", HostPort: 30001}
	if err := d.CreateDeployment(ctx, old); err != nil {
		t.Fatal(err)
	}
	return d, p, old
}

func newPipeline(d *db.DB, b *fakeBuilder, dep *fakeDeployer, mode string) *pipeline.Pipeline {
	return pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Builder: b, Deployer: dep,
		DataDir: tTemp(), RootCtx: context.Background(),
	})
}

func tTemp() string { return filepath.Join("/tmp", "drydock-pipe-"+db.NewID("")) }

func TestBuildAndDeployLocal(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeLocal)
	b := &fakeBuilder{}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := newPipeline(d, b, dep, db.BuildModeLocal)
	defer p.Wait()

	created, err := p.BuildAndDeploy(context.Background(), project.ID, "abcdef123456")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-dep.ch:
		if len(req.Env) != 1 || req.Env[0] != "RUNTIME_SECRET=runtime-value" {
			t.Fatalf("runtime env = %v", req.Env)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy not called")
	}
	p.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fetched != 1 || b.builds != 1 {
		t.Fatalf("fetches=%d builds=%d", b.fetched, b.builds)
	}
	if len(b.lastBuild.BuildEnv) != 1 || b.lastBuild.BuildEnv[0] != "BUILD_ONLY=1" {
		t.Fatalf("build env = %v", b.lastBuild.BuildEnv)
	}
	stored, _ := d.GetDeployment(context.Background(), created.ID)
	if stored.ImageRef == "" {
		t.Fatal("image ref not recorded")
	}
}

func TestBuildAndDeployInjectsLinkedServiceEnv(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeLocal)
	b := &fakeBuilder{}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Builder: b, Deployer: dep,
		Services: fakeServices{}, DataDir: tTemp(), RootCtx: context.Background(),
	})
	if _, err := p.BuildAndDeploy(context.Background(), project.ID, "linked-commit"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-dep.ch:
		env := strings.Join(req.Env, "\n")
		if !strings.Contains(env, "DATABASE_URL=postgres://app:secret@drydock-svc-db:5432/app") {
			t.Fatalf("linked service env missing: %v", req.Env)
		}
		if len(req.ExtraNetworks) != 1 || req.ExtraNetworks[0] != "drydock-internal" {
			t.Fatalf("extra networks = %v", req.ExtraNetworks)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy not called")
	}
	p.Wait()
}

func TestDeployImagePassesPersistentVolumes(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeRemote)
	cfg, err := d.GetBuildConfig(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Volumes = []string{"/data", "/config"}
	if err := d.SaveBuildConfig(context.Background(), *cfg); err != nil {
		t.Fatal(err)
	}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := newPipeline(d, &fakeBuilder{}, dep, db.BuildModeRemote)
	defer p.Wait()
	if _, err := p.DeployImage(context.Background(), project.ID, "app:1", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-dep.ch:
		if len(req.Volumes) != 2 || req.Volumes[0] != "/data" || req.Volumes[1] != "/config" {
			t.Fatalf("deploy volumes = %v", req.Volumes)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy not called")
	}
}

func TestRollbackProjectUsesPreviousHealthyImage(t *testing.T) {
	d, project, old := fixture(t, db.BuildModeRemote)
	dep := &fakeDeployer{}
	p := newPipeline(d, &fakeBuilder{}, dep, db.BuildModeRemote)
	if _, err := p.RollbackProject(context.Background(), project.ID); !errors.Is(err, pipeline.ErrNoPreviousImage) {
		t.Fatalf("missing previous image error = %v", err)
	}
	if err := d.SetProjectPreviousHealthy(context.Background(), project.ID, old.ImageRef, old.ImageID, "abc123", "{}"); err != nil {
		t.Fatal(err)
	}
	created, err := p.RollbackProject(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if created.ImageRef != old.ImageRef || created.CommitSHA != "abc123" {
		t.Fatalf("rollback deployment = %+v", created)
	}
	stored, err := d.GetDeployment(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ImageRef != old.ImageRef {
		t.Fatalf("stored image = %q", stored.ImageRef)
	}
}

func TestBuildAndDeployCoalescesDuplicatePush(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeLocal)
	b := &fakeBuilder{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	dep := &fakeDeployer{}
	p := newPipeline(d, b, dep, db.BuildModeLocal)
	defer p.Wait()

	first, err := p.BuildAndDeploy(context.Background(), project.ID, "same-commit")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("build did not start")
	}
	second, err := p.BuildAndDeploy(context.Background(), project.ID, "same-commit")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatalf("duplicate push created deployment %s, want %s", second.ID, first.ID)
	}
	close(b.gate)
	p.Wait()
	b.mu.Lock()
	builds := b.builds
	b.mu.Unlock()
	if builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
	deps, err := d.ListDeployments(context.Background(), project.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range deps {
		if item.CommitSHA == "same-commit" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate deployments for commit = %d", count)
	}
}

func TestBuildFailureMarksFailed(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeLocal)
	b := &fakeBuilder{buildErr: errors.New("compile failed")}
	dep := &fakeDeployer{}
	p := newPipeline(d, b, dep, db.BuildModeLocal)
	created, err := p.BuildAndDeploy(context.Background(), project.ID, "deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	p.Wait()
	stored, _ := d.GetDeployment(context.Background(), created.ID)
	if stored.Status != db.DeployFailed || !strings.Contains(stored.Error, "compile failed") {
		t.Fatalf("deployment = %+v", stored)
	}
	logs, _ := d.ListLogs(context.Background(), created.ID, 0, 100)
	found := false
	for _, e := range logs {
		if strings.Contains(e.Line, "compile failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("failure log missing: %+v", logs)
	}
	dep.mu.Lock()
	defer dep.mu.Unlock()
	if len(dep.reqs) != 0 {
		t.Fatal("deployer called after build failure")
	}
}

func TestRemoteModeRequiresCI(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeRemote)
	p := newPipeline(d, &fakeBuilder{}, &fakeDeployer{}, db.BuildModeRemote)
	if _, err := p.BuildAndDeploy(context.Background(), project.ID, "abc"); !errors.Is(err, pipeline.ErrRemoteBuild) {
		t.Fatalf("error = %v", err)
	}
	queued, err := p.QueueRemote(context.Background(), project.ID, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if queued.Status != db.DeployQueued {
		t.Fatalf("queued status = %s", queued.Status)
	}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p2 := newPipeline(d, &fakeBuilder{}, dep, db.BuildModeRemote)
	if _, err := p2.AcceptRemote(context.Background(), project.ID, "abc", "ghcr.io/acme/demo:abc"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-dep.ch:
		if req.DeploymentID != queued.ID {
			t.Fatalf("accept remote deployed %s, want %s", req.DeploymentID, queued.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote deploy not started")
	}
	p2.Wait()
}

type fakeNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (f *fakeNotifier) Enqueue(event notify.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *fakeNotifier) snapshot() []notify.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notify.Event(nil), f.events...)
}

type fakeRegistry struct {
	auth string
}

func (f fakeRegistry) AuthForProject(context.Context, *db.Project) (string, error) {
	return f.auth, nil
}

func TestImageProjectRejectsSourceBuild(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeLocal)
	project.SourceType = db.SourceImage
	project.ImageRef = "ghcr.io/acme/app:1"
	if err := d.UpdateProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	p := newPipeline(d, &fakeBuilder{}, &fakeDeployer{}, db.BuildModeLocal)
	if _, err := p.BuildAndDeploy(context.Background(), project.ID, "abc"); !errors.Is(err, pipeline.ErrImageProject) {
		t.Fatalf("error = %v", err)
	}
}

func TestDeployProjectImageUsesRegistryAuth(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeRemote)
	project.SourceType = db.SourceImage
	project.ImageRef = "ghcr.io/acme/app:2"
	project.RegistryID = "reg_test"
	if err := d.UpdateProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	deployer := &fakeDeployer{db: d, ch: make(chan deploy.Request, 1)}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: deployer,
		Registry: fakeRegistry{auth: "registry-auth"}, DataDir: tTemp(), RootCtx: context.Background(),
	})
	created, err := p.DeployProjectImage(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-deployer.ch:
		if req.RegistryAuth != "registry-auth" {
			t.Fatalf("registry auth = %q", req.RegistryAuth)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy not called")
	}
	p.Wait()
	stored, err := d.GetDeployment(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ImageRef != "ghcr.io/acme/app:2" {
		t.Fatalf("image ref = %q", stored.ImageRef)
	}
}

func TestReloadProjectUsesActiveLocalImageAndLatestEnv(t *testing.T) {
	d, project, old := fixture(t, db.BuildModeRemote)
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: dep,
		Services: fakeServices{}, DataDir: tTemp(), RootCtx: context.Background(),
	})
	created, err := p.ReloadProject(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if created.ImageID != old.ImageID || created.ImageRef != old.ImageRef {
		t.Fatalf("reload deployment = %+v, want image %s/%s", created, old.ImageRef, old.ImageID)
	}
	select {
	case req := <-dep.ch:
		if !req.ConfigOnly || req.ImageID != old.ImageID {
			t.Fatalf("reload request = %+v", req)
		}
		env := strings.Join(req.Env, "\n")
		if !strings.Contains(env, "RUNTIME_SECRET=runtime-value") ||
			!strings.Contains(env, "DATABASE_URL=postgres://app:secret@drydock-svc-db:5432/app") {
			t.Fatalf("reload env missing values: %v", req.Env)
		}
		if len(req.ExtraNetworks) != 1 || req.ExtraNetworks[0] != "drydock-internal" {
			t.Fatalf("reload networks = %v", req.ExtraNetworks)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not reach deployer")
	}
	p.Wait()
}

func TestReloadProjectFallsBackToCheckpoint(t *testing.T) {
	d, project, old := fixture(t, db.BuildModeRemote)
	// Remove active deployment so the reload must use the checkpoint.
	if _, err := d.Writer().ExecContext(context.Background(), `UPDATE deployments SET status = ? WHERE project_id = ?`, db.DeploySuperseded, project.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.SetProjectPreviousHealthy(context.Background(), project.ID, old.ImageRef, old.ImageID, "checkpoint-1", "{}"); err != nil {
		t.Fatal(err)
	}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: dep,
		DataDir: tTemp(), RootCtx: context.Background(),
	})
	created, err := p.ReloadProject(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if created.ImageID != old.ImageID || created.ImageRef != old.ImageRef || created.CommitSHA != "checkpoint-1" {
		t.Fatalf("checkpoint reload = %+v", created)
	}
	select {
	case req := <-dep.ch:
		if !req.ConfigOnly || req.ImageID != old.ImageID {
			t.Fatalf("reload request = %+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reload did not reach deployer")
	}
	p.Wait()
}

func TestReloadProjectRequiresLocalImage(t *testing.T) {
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(context.Background(), "Fresh", "fresh", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: &fakeDeployer{},
		DataDir: tTemp(), RootCtx: context.Background(),
	})
	if _, err := p.ReloadProject(context.Background(), project.ID); !errors.Is(err, pipeline.ErrNoLocalImage) {
		t.Fatalf("error = %v, want ErrNoLocalImage", err)
	}
}

func TestDeploymentNotifications(t *testing.T) {
	cases := []struct {
		name       string
		deployer   *fakeDeployer
		wantEvent  string
		wantStage  string
		wantStatus string
	}{
		{
			name:       "succeeded",
			deployer:   &fakeDeployer{},
			wantEvent:  notify.EventDeploySucceeded,
			wantStatus: db.DeployActive,
		},
		{
			name: "failed",
			deployer: &fakeDeployer{
				err: errors.New("health check: connection refused"), status: db.DeployFailed,
			},
			wantEvent: notify.EventDeployFailed, wantStage: "health check", wantStatus: db.DeployFailed,
		},
		{
			name: "rolled back",
			deployer: &fakeDeployer{
				err: errors.New("post-switch stability: restart loop"), status: db.DeployRolledBack,
			},
			wantEvent: notify.EventDeployRolledBack, wantStage: "post-switch stability", wantStatus: db.DeployRolledBack,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, project, _ := fixture(t, db.BuildModeRemote)
			tc.deployer.db = d
			notifier := &fakeNotifier{}
			p := pipeline.New(pipeline.Options{
				DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: tc.deployer,
				Notifier: notifier, DataDir: tTemp(), RootCtx: context.Background(),
			})
			if _, err := p.DeployImage(context.Background(), project.ID, "ghcr.io/acme/app:3", ""); err != nil {
				t.Fatal(err)
			}
			p.Wait()
			events := notifier.snapshot()
			if len(events) != 1 {
				t.Fatalf("events = %+v", events)
			}
			event := events[0]
			if event.Name != tc.wantEvent || event.Deployment.Status != tc.wantStatus {
				t.Fatalf("unexpected event: %+v", event)
			}
			if tc.wantStage != "" {
				if event.Diagnostics == nil || event.Diagnostics.Stage != tc.wantStage {
					t.Fatalf("diagnostics = %+v", event.Diagnostics)
				}
			}
		})
	}
}

func TestRollbackCreatesNewDeployment(t *testing.T) {
	d, _, old := fixture(t, db.BuildModeRemote)
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := newPipeline(d, &fakeBuilder{}, dep, db.BuildModeRemote)
	created, err := p.Rollback(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if created.ImageRef != old.ImageRef {
		t.Fatalf("image = %q", created.ImageRef)
	}
	select {
	case <-dep.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("rollback deploy not started")
	}
	p.Wait()
}

type fakeVolumeRemover struct {
	mu      sync.Mutex
	removed []string
}

func (f *fakeVolumeRemover) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, name)
	return nil
}

func (f *fakeVolumeRemover) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removed...)
}

type fakeRouteDeleter struct {
	mu      sync.Mutex
	deleted []string
}

func (f *fakeRouteDeleter) DeleteRoute(_ context.Context, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, projectID)
	return nil
}

func (f *fakeRouteDeleter) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

func TestDeployImagePassesCapAddAndClearsTemplatePending(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeRemote)
	cfg, err := d.GetBuildConfig(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CapAdd = []string{"CHOWN", "SETGID", "SETUID"}
	if err := d.SaveBuildConfig(context.Background(), *cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.SetProjectTemplateInitialPending(context.Background(), project.ID, true); err != nil {
		t.Fatal(err)
	}
	dep := &fakeDeployer{ch: make(chan deploy.Request, 1)}
	p := newPipeline(d, &fakeBuilder{}, dep, db.BuildModeRemote)
	defer p.Wait()
	if _, err := p.DeployImage(context.Background(), project.ID, "app:1", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-dep.ch:
		if len(req.CapAdd) != 3 || req.CapAdd[0] != "CHOWN" || req.CapAdd[2] != "SETUID" {
			t.Fatalf("deploy cap_add = %v", req.CapAdd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy not called")
	}
	p.Wait()
	stored, err := d.GetProject(context.Background(), project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.TemplateInitialPending {
		t.Fatal("template initial pending flag was not cleared after success")
	}
}

func TestFailedInitialTemplateDeployCleansUpProjectVolumesAndRoute(t *testing.T) {
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Template App", "template-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := d.GetBuildConfig(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Volumes = []string{"/app/data"}
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertRoute(ctx, project.ID, "template.example.com", "drydock_route_"+project.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.SetProjectTemplateInitialPending(ctx, project.ID, true); err != nil {
		t.Fatal(err)
	}
	remover := &fakeVolumeRemover{}
	routes := &fakeRouteDeleter{}
	deployer := &fakeDeployer{db: d, err: errors.New("health check: connection refused"), status: db.DeployFailed}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: deployer,
		VolumeRemover: remover, RouteDeleter: routes,
		DataDir: tTemp(), RootCtx: context.Background(),
	})
	if _, err := p.DeployImage(ctx, project.ID, "louislam/uptime-kuma:1", ""); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if _, err := d.GetProject(ctx, project.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("failed template project was not removed: %v", err)
	}
	wantVolume, err := docker.ProjectVolumeName(project.ID, "/app/data")
	if err != nil {
		t.Fatal(err)
	}
	if got := remover.snapshot(); len(got) != 1 || got[0] != wantVolume {
		t.Fatalf("removed volumes = %v, want %s", got, wantVolume)
	}
	if got := routes.snapshot(); len(got) != 1 || got[0] != project.ID {
		t.Fatalf("deleted routes = %v, want %s", got, project.ID)
	}
}

func TestFailedLaterDeployKeepsHealthyTemplateProject(t *testing.T) {
	d, project, _ := fixture(t, db.BuildModeRemote)
	remover := &fakeVolumeRemover{}
	routes := &fakeRouteDeleter{}
	deployer := &fakeDeployer{db: d, err: errors.New("health check: connection refused"), status: db.DeployFailed}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: fakeSecrets{r: redact.New()}, Deployer: deployer,
		VolumeRemover: remover, RouteDeleter: routes,
		DataDir: tTemp(), RootCtx: context.Background(),
	})
	if _, err := p.DeployImage(context.Background(), project.ID, "app:2", ""); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if _, err := d.GetProject(context.Background(), project.ID); err != nil {
		t.Fatalf("established project was removed after later failure: %v", err)
	}
	if len(remover.snapshot()) != 0 || len(routes.snapshot()) != 0 {
		t.Fatalf("established project cleaned up: volumes=%v routes=%v", remover.snapshot(), routes.snapshot())
	}
}

type failingRuntimeSecrets struct {
	fakeSecrets
}

func (failingRuntimeSecrets) RuntimeEnv(context.Context, string) ([]string, error) {
	return nil, errors.New("runtime env failed")
}

func TestFailedTemplatePreparationCleansUpProject(t *testing.T) {
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Template Prep", "template-prep", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := d.GetBuildConfig(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Volumes = []string{"/app/data"}
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.SetProjectTemplateInitialPending(ctx, project.ID, true); err != nil {
		t.Fatal(err)
	}
	remover := &fakeVolumeRemover{}
	routes := &fakeRouteDeleter{}
	p := pipeline.New(pipeline.Options{
		DB: d, Secrets: failingRuntimeSecrets{fakeSecrets{r: redact.New()}},
		Deployer: &fakeDeployer{}, VolumeRemover: remover, RouteDeleter: routes,
		DataDir: tTemp(), RootCtx: context.Background(),
	})
	if _, err := p.DeployImage(ctx, project.ID, "louislam/uptime-kuma:1", ""); err != nil {
		t.Fatal(err)
	}
	p.Wait()
	if _, err := d.GetProject(ctx, project.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("failed template project was not cleaned up: %v", err)
	}
	wantVolume, err := docker.ProjectVolumeName(project.ID, "/app/data")
	if err != nil {
		t.Fatal(err)
	}
	if got := remover.snapshot(); len(got) != 1 || got[0] != wantVolume {
		t.Fatalf("removed volumes = %v, want %s", got, wantVolume)
	}
	if got := routes.snapshot(); len(got) != 1 || got[0] != project.ID {
		t.Fatalf("deleted routes = %v, want %s", got, project.ID)
	}
}
