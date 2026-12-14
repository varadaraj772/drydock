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
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/redact"
)

type fakeBuilder struct {
	mu        sync.Mutex
	fetched   int
	builds    int
	buildErr  error
	lastBuild builder.BuildRequest
}

func (f *fakeBuilder) Fetch(context.Context, builder.FetchRequest) error {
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
	mu   sync.Mutex
	reqs []deploy.Request
	ch   chan deploy.Request
	err  error
}

func (f *fakeDeployer) Deploy(_ context.Context, req deploy.Request) (*db.Deployment, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.ch != nil {
		f.ch <- req
	}
	if f.err != nil {
		return nil, f.err
	}
	return &db.Deployment{ID: req.DeploymentID, ProjectID: req.ProjectID, Status: db.DeployActive}, nil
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
