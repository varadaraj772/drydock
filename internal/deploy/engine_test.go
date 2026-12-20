package deploy_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
)

type fakeRuntime struct {
	mu         sync.Mutex
	imageID    string
	network    string
	createSpec docker.ContainerSpec
	createInfo docker.ContainerInfo
	inspect    []docker.ContainerInfo
	inspectIdx int
	stopped    []string
	removed    []string
	ensureErr  error
	createErr  error
	removeErr  error

	ensureImageCalls  int
	inspectImageCalls int
	inspectImageID    string
	inspectImageErr   error
	volumes           []string
}

func (f *fakeRuntime) EnsureNetwork(_ context.Context, projectID string) (string, error) {
	if f.ensureErr != nil {
		return "", f.ensureErr
	}
	f.network = "drydock_net_" + projectID
	return f.network, nil
}

func (f *fakeRuntime) EnsureImage(_ context.Context, _, _ string) (string, error) {
	f.mu.Lock()
	f.ensureImageCalls++
	f.mu.Unlock()
	if f.ensureErr != nil {
		return "", f.ensureErr
	}
	if f.imageID == "" {
		return "sha256:candidate", nil
	}
	return f.imageID, nil
}

func (f *fakeRuntime) InspectImage(_ context.Context, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspectImageCalls++
	if f.inspectImageErr != nil {
		return "", f.inspectImageErr
	}
	if f.inspectImageID != "" {
		return f.inspectImageID, nil
	}
	return ref, nil
}

func (f *fakeRuntime) CreateAndStart(_ context.Context, spec docker.ContainerSpec) (docker.ContainerInfo, error) {
	if f.createErr != nil {
		return docker.ContainerInfo{}, f.createErr
	}
	f.mu.Lock()
	f.createSpec = spec
	info := f.createInfo
	if info.ID == "" {
		info = docker.ContainerInfo{ID: "candidate-container", Running: true, HostPort: 41000}
	}
	f.createInfo = info
	f.mu.Unlock()
	return info, nil
}

func (f *fakeRuntime) Inspect(_ context.Context, _ string) (docker.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inspect) == 0 {
		return docker.ContainerInfo{ID: "candidate-container", Running: true}, nil
	}
	idx := f.inspectIdx
	if idx >= len(f.inspect) {
		idx = len(f.inspect) - 1
	}
	f.inspectIdx++
	return f.inspect[idx], nil
}

func (f *fakeRuntime) Stop(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, id)
	return nil
}

func (f *fakeRuntime) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return f.removeErr
}

func (f *fakeRuntime) EnsureVolume(_ context.Context, name string, _ map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes = append(f.volumes, name)
	return f.ensureErr
}

type fakeProxy struct {
	mu        sync.Mutex
	ensure    []string
	swaps     []string
	deleted   []string
	swapErr   error
	ensureErr error
}

func (f *fakeProxy) EnsureRoute(_ context.Context, _, _, upstream string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.ensure = append(f.ensure, upstream)
	return nil
}

func (f *fakeProxy) SwapUpstream(_ context.Context, _, upstream string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.swapErr != nil {
		return f.swapErr
	}
	f.swaps = append(f.swaps, upstream)
	return nil
}

func (f *fakeProxy) DeleteRoute(_ context.Context, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, projectID)
	return nil
}

type fakeProber struct {
	err error
}

func (f fakeProber) Probe(context.Context, int) error { return f.err }

type fakePruner struct {
	ch chan string
}

func (f *fakePruner) PruneProject(_ context.Context, projectID string, _ int) error {
	if f.ch != nil {
		select {
		case f.ch <- projectID:
		default:
		}
	}
	return nil
}

func newDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

type fixture struct {
	db       *db.DB
	project  *db.Project
	previous *db.Deployment
	current  *db.Deployment
}

func setupFixture(t *testing.T, d *db.DB, withPrevious bool) fixture {
	t.Helper()
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Demo", "demo-"+db.NewID(""), "https://example.com/repo.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := d.GetBuildConfig(ctx, project.ID)
	cfg.HealthPath = "/health"
	cfg.ContainerPort = 3000
	cfg.MemoryBytes = 256 << 20
	cfg.NanoCPUs = 500_000_000
	cfg.MemoryLimitMB = 256
	cfg.CPUCores = 0.5
	cfg.PidsLimit = 64
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertRoute(ctx, project.ID, "app.example.com", "drydock_route_"+project.ID); err != nil {
		t.Fatal(err)
	}

	var previous *db.Deployment
	if withPrevious {
		previous = &db.Deployment{
			ProjectID: project.ID, Status: db.DeployActive, ImageRef: "old:1",
			ImageID: "sha256:old", ContainerID: "old-container", HostPort: 30001,
		}
		if err := d.CreateDeployment(ctx, previous); err != nil {
			t.Fatal(err)
		}
		if err := d.SetRouteDeployment(ctx, project.ID, previous.ID); err != nil {
			t.Fatal(err)
		}
	}

	current := &db.Deployment{ProjectID: project.ID, Status: db.DeployQueued, ImageRef: "new:2", CommitSHA: "abc123"}
	if err := d.CreateDeployment(ctx, current); err != nil {
		t.Fatal(err)
	}
	return fixture{db: d, project: project, previous: previous, current: current}
}

func testEngine(d *db.DB, rt *fakeRuntime, px *fakeProxy, pr *fakePruner, prober deploy.Prober) *deploy.Engine {
	opts := deploy.Options{
		HealthTimeout:     100 * time.Millisecond,
		HealthInterval:    time.Millisecond,
		StabilityWindow:   25 * time.Millisecond,
		StabilityInterval: time.Millisecond,
		DrainTimeout:      time.Second,
		RetainImages:      3,
		ProberFactory:     func(deploy.HealthMode, string) deploy.Prober { return prober },
	}
	e := deploy.New(d, rt, px, opts)
	if pr != nil {
		e.Pruner = pr
	}
	return e
}

func TestDeploySuccessSwapsAndDrainsOld(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	pr := &fakePruner{ch: make(chan string, 1)}
	e := testEngine(d, rt, px, pr, fakeProber{})

	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID:    f.project.ID,
		DeploymentID: f.current.ID,
		Env:          []string{"DATABASE_URL=postgres://secret"},
	})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if dep.Status != db.DeployActive {
		t.Fatalf("status = %s, want ACTIVE", dep.Status)
	}
	if rt.createSpec.Env[0] != "DATABASE_URL=postgres://secret" {
		t.Fatalf("runtime env not passed to container: %v", rt.createSpec.Env)
	}
	if rt.createSpec.MemoryBytes != 256<<20 || rt.createSpec.NanoCPUs != 500_000_000 {
		t.Fatalf("resource limits = %d/%d", rt.createSpec.MemoryBytes, rt.createSpec.NanoCPUs)
	}
	if rt.createSpec.PidsLimit != 64 {
		t.Fatalf("pids limit = %d, want 64", rt.createSpec.PidsLimit)
	}
	if rt.createSpec.NetworkName != rt.network {
		t.Fatalf("network = %q", rt.createSpec.NetworkName)
	}

	if len(rt.stopped) != 1 || rt.stopped[0] != "old-container" {
		t.Fatalf("old container not drained: %v", rt.stopped)
	}
	if len(rt.removed) != 1 || rt.removed[0] != "old-container" {
		t.Fatalf("old container not removed: %v", rt.removed)
	}
	if len(px.swaps) != 1 || px.swaps[0] != "127.0.0.1:41000" {
		t.Fatalf("proxy swaps = %v", px.swaps)
	}
	if len(px.ensure) == 0 || px.ensure[len(px.ensure)-1] != "127.0.0.1:30001" {
		t.Fatalf("route was not pinned to previous before swap: %v", px.ensure)
	}

	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployActive {
		t.Fatalf("stored status = %s", stored.Status)
	}
	prev, _ := d.GetDeployment(context.Background(), f.previous.ID)
	if prev.Status != db.DeploySuperseded {
		t.Fatalf("previous status = %s, want SUPERSEDED", prev.Status)
	}
	route, _ := d.GetRoute(context.Background(), f.project.ID)
	if route.CurrentDeploymentID != f.current.ID {
		t.Fatalf("route deployment = %q", route.CurrentDeploymentID)
	}
	project, _ := d.GetProject(context.Background(), f.project.ID)
	if project.PreviousHealthyImageRef != "old:1" || project.PreviousHealthyImageID != "sha256:old" || project.PreviousHealthyConfig == "" {
		t.Fatalf("previous healthy checkpoint = %+v", project)
	}
	if events := metricEvents(t, d, f.project.ID); !contains(events, "deploy") {
		t.Fatalf("deploy marker missing: %v", events)
	}
	images, _ := d.ListProjectImages(context.Background(), f.project.ID)
	if len(images) != 1 || images[0].ImageID != "sha256:candidate" {
		t.Fatalf("image records = %+v", images)
	}

	select {
	case got := <-pr.ch:
		if got != f.project.ID {
			t.Fatalf("pruned project %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("pruner was not invoked")
	}
}

func TestDeployMountsPersistentVolumes(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, false)
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{})
	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
		Volumes: []string{"/app/data"},
	})
	if err != nil {
		t.Fatalf("deploy with volume: %v", err)
	}
	if dep.Status != db.DeployActive {
		t.Fatalf("status = %s", dep.Status)
	}
	wantVolume, err := docker.ProjectVolumeName(f.project.ID, "/app/data")
	if err != nil {
		t.Fatal(err)
	}
	if len(rt.volumes) != 1 || rt.volumes[0] != wantVolume {
		t.Fatalf("ensured volumes = %v, want %s", rt.volumes, wantVolume)
	}
	if len(rt.createSpec.Volumes) != 1 || rt.createSpec.Volumes[0].Name != wantVolume ||
		rt.createSpec.Volumes[0].Target != "/app/data" {
		t.Fatalf("container volumes = %+v", rt.createSpec.Volumes)
	}
}

type fakeNodeResolver struct {
	serverID string
	runtime  deploy.Runtime
	proxy    deploy.Proxy
	err      error
}

func (f *fakeNodeResolver) ResolveNode(_ context.Context, serverID string) (deploy.Runtime, deploy.Proxy, error) {
	f.serverID = serverID
	return f.runtime, f.proxy, f.err
}

func TestDeployUsesNodeResolverForProjectServer(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, false)
	project, err := d.GetProject(context.Background(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	project.ServerID = "srv_remote"
	if err := d.UpdateProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	resolver := &fakeNodeResolver{runtime: rt, proxy: px}
	e := testEngine(d, rt, px, nil, fakeProber{})
	e.Runtime = nil
	e.Proxy = nil
	e.Nodes = resolver
	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if err != nil {
		t.Fatalf("deploy via resolver: %v", err)
	}
	if dep.Status != db.DeployActive || resolver.serverID != "srv_remote" {
		t.Fatalf("deploy status=%s resolved server=%q", dep.Status, resolver.serverID)
	}
	if len(rt.removed) != 0 || len(px.swaps) != 0 {
		// Fresh candidate without previous deployment still ensures a route.
	}
	if len(px.ensure) == 0 {
		t.Fatalf("node proxy was not used: %+v", px)
	}
}

func TestConfigReloadUsesLocalImageAndRecordsEvent(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{inspectImageID: "sha256:local"}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{})

	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
		ConfigOnly: true, ImageID: "sha256:local",
		Env: []string{"NEW_SECRET=reloaded"},
	})
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if dep.Status != db.DeployActive {
		t.Fatalf("status = %s, want ACTIVE", dep.Status)
	}
	if rt.ensureImageCalls != 0 {
		t.Fatalf("EnsureImage called %d times on config reload", rt.ensureImageCalls)
	}
	if rt.inspectImageCalls != 1 {
		t.Fatalf("InspectImage called %d times, want 1", rt.inspectImageCalls)
	}
	if rt.createSpec.Image != "sha256:local" {
		t.Fatalf("container image = %q, want local image ID", rt.createSpec.Image)
	}
	if rt.createSpec.Env[0] != "NEW_SECRET=reloaded" {
		t.Fatalf("reloaded env not passed: %v", rt.createSpec.Env)
	}
	if rt.createSpec.MemoryBytes != 256<<20 || rt.createSpec.NanoCPUs != 500_000_000 || rt.createSpec.PidsLimit != 64 {
		t.Fatalf("resource limits not reused: %+v", rt.createSpec)
	}
	if len(px.swaps) != 1 || px.swaps[0] != "127.0.0.1:41000" {
		t.Fatalf("proxy swaps = %v", px.swaps)
	}
	project, _ := d.GetProject(context.Background(), f.project.ID)
	if project.PreviousHealthyImageID != "sha256:old" {
		t.Fatalf("checkpoint not recorded: %+v", project)
	}
	events := metricEvents(t, d, f.project.ID)
	if !contains(events, "reload") {
		t.Fatalf("reload metric event missing: %v", events)
	}
}

func TestConfigReloadMissingLocalImageFails(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{inspectImageErr: errors.New("not found")}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{})

	_, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
		ConfigOnly: true, ImageID: "sha256:gone",
	})
	if !errors.Is(err, deploy.ErrDeployFailed) {
		t.Fatalf("error = %v, want ErrDeployFailed", err)
	}
	if rt.ensureImageCalls != 0 {
		t.Fatalf("EnsureImage called on missing local image")
	}
	if len(px.swaps) != 0 {
		t.Fatalf("proxy swapped on missing local image: %v", px.swaps)
	}
	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployFailed || stored.FailureReason != "local_image" {
		t.Fatalf("stored failure = %+v", stored)
	}
}

func TestConfigReloadHealthFailureKeepsPrevious(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{inspectImageID: "sha256:local"}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{err: errors.New("unhealthy")})

	_, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
		ConfigOnly: true, ImageID: "sha256:local",
	})
	if !errors.Is(err, deploy.ErrDeployFailed) {
		t.Fatalf("error = %v, want ErrDeployFailed", err)
	}
	if len(px.swaps) != 0 || len(px.ensure) != 0 {
		t.Fatalf("proxy changed on failed reload: ensure=%v swaps=%v", px.ensure, px.swaps)
	}
	prev, _ := d.GetDeployment(context.Background(), f.previous.ID)
	if prev.Status != db.DeployActive {
		t.Fatalf("previous deployment = %s, want ACTIVE", prev.Status)
	}
	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployFailed || stored.FailureReason != "health_probe" {
		t.Fatalf("stored failure = %+v", stored)
	}
}

func TestHealthFailureNeverSwitchesProxy(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{err: errors.New("connection refused")})

	_, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if !errors.Is(err, deploy.ErrDeployFailed) {
		t.Fatalf("error = %v, want ErrDeployFailed", err)
	}
	if len(px.swaps) != 0 || len(px.ensure) != 0 {
		t.Fatalf("proxy changed on health failure: ensure=%v swaps=%v", px.ensure, px.swaps)
	}
	if len(rt.removed) != 1 || rt.removed[0] != "candidate-container" {
		t.Fatalf("candidate not removed: %v", rt.removed)
	}
	if len(rt.stopped) != 0 {
		t.Fatalf("previous container stopped on failed deploy: %v", rt.stopped)
	}
	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployFailed {
		t.Fatalf("status = %s, want FAILED", stored.Status)
	}
	if stored.FailureReason != "health_probe" {
		t.Fatalf("failure reason = %q, want health_probe", stored.FailureReason)
	}
	prev, _ := d.GetDeployment(context.Background(), f.previous.ID)
	if prev.Status != db.DeployActive {
		t.Fatalf("previous status = %s, want ACTIVE", prev.Status)
	}
	route, _ := d.GetRoute(context.Background(), f.project.ID)
	if route.CurrentDeploymentID != f.previous.ID {
		t.Fatalf("route moved during failed health check: %q", route.CurrentDeploymentID)
	}
}

func TestPostSwitchCrashRollsBack(t *testing.T) {
	cases := []struct {
		name   string
		info   docker.ContainerInfo
		reason string
		exit   int
		oom    bool
	}{
		{"exited non-zero", docker.ContainerInfo{ID: "candidate-container", Running: false, ExitCode: 1}, "exit_code", 1, false},
		{"restart loop", docker.ContainerInfo{ID: "candidate-container", Running: true, RestartCount: 1}, "restart_loop", 0, false},
		{"oom killed", docker.ContainerInfo{ID: "candidate-container", Running: false, OOMKilled: true, ExitCode: 137}, "oom_killed", 137, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newDB(t)
			f := setupFixture(t, d, true)
			rt := &fakeRuntime{inspect: []docker.ContainerInfo{tc.info}}
			px := &fakeProxy{}
			e := testEngine(d, rt, px, nil, fakeProber{})

			_, err := e.Deploy(context.Background(), deploy.Request{
				ProjectID: f.project.ID, DeploymentID: f.current.ID,
			})
			if !errors.Is(err, deploy.ErrRolledBack) {
				t.Fatalf("error = %v, want ErrRolledBack", err)
			}
			if len(px.swaps) != 2 {
				t.Fatalf("swaps = %v, want candidate then previous", px.swaps)
			}
			if px.swaps[0] != "127.0.0.1:41000" || px.swaps[1] != "127.0.0.1:30001" {
				t.Fatalf("rollback upstream wrong: %v", px.swaps)
			}
			if len(rt.removed) != 1 || rt.removed[0] != "candidate-container" {
				t.Fatalf("candidate not removed: %v", rt.removed)
			}
			if len(rt.stopped) != 0 {
				t.Fatalf("previous container was stopped during rollback: %v", rt.stopped)
			}
			stored, _ := d.GetDeployment(context.Background(), f.current.ID)
			if stored.Status != db.DeployRolledBack {
				t.Fatalf("status = %s, want ROLLED_BACK", stored.Status)
			}
			if stored.Error == "" {
				t.Fatal("rollback reason not recorded")
			}
			if stored.FailureReason != tc.reason || stored.FailureExitCode != tc.exit || stored.FailureOOMKilled != tc.oom {
				t.Fatalf("failure diagnostics = %q/%d/%v, want %q/%d/%v",
					stored.FailureReason, stored.FailureExitCode, stored.FailureOOMKilled,
					tc.reason, tc.exit, tc.oom)
			}
			events := metricEvents(t, d, f.project.ID)
			if !contains(events, "rollback") {
				t.Fatalf("rollback marker missing: %v", events)
			}
			crashEvent := "exit"
			if tc.oom {
				crashEvent = "oom_kill"
			}
			if !contains(events, crashEvent) {
				t.Fatalf("%s marker missing: %v", crashEvent, events)
			}
			prev, _ := d.GetDeployment(context.Background(), f.previous.ID)
			if prev.Status != db.DeployActive {
				t.Fatalf("previous status = %s, want ACTIVE", prev.Status)
			}
			route, _ := d.GetRoute(context.Background(), f.project.ID)
			if route.CurrentDeploymentID != f.previous.ID {
				t.Fatalf("route not restored: %q", route.CurrentDeploymentID)
			}
		})
	}
}

func TestFirstDeployCreatesRoute(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, false)
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{})

	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dep.Status != db.DeployActive {
		t.Fatalf("status = %s", dep.Status)
	}
	if len(px.swaps) != 0 {
		t.Fatalf("first deploy should create, not swap: %v", px.swaps)
	}
	if len(px.ensure) != 1 || px.ensure[0] != "127.0.0.1:41000" {
		t.Fatalf("route ensure = %v", px.ensure)
	}
}

func TestSwitchFailureLeavesPreviousTraffic(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{}
	px := &fakeProxy{swapErr: errors.New("caddy unreachable")}
	e := testEngine(d, rt, px, nil, fakeProber{})

	_, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if !errors.Is(err, deploy.ErrDeployFailed) {
		t.Fatalf("error = %v", err)
	}
	if len(rt.removed) != 1 || rt.removed[0] != "candidate-container" {
		t.Fatalf("candidate must be cleaned up: %v", rt.removed)
	}
	// Pin old before swap and restore old after the failed swap.
	if len(px.ensure) != 2 || px.ensure[0] != "127.0.0.1:30001" || px.ensure[1] != "127.0.0.1:30001" {
		t.Fatalf("previous upstream not restored: %v", px.ensure)
	}
	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployFailed {
		t.Fatalf("status = %s", stored.Status)
	}
	if len(rt.stopped) != 0 {
		t.Fatalf("previous stopped: %v", rt.stopped)
	}
}

func TestDeployImagePullFailure(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, true)
	rt := &fakeRuntime{ensureErr: errors.New("manifest unknown")}
	px := &fakeProxy{}
	e := testEngine(d, rt, px, nil, fakeProber{})

	_, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if !errors.Is(err, deploy.ErrDeployFailed) {
		t.Fatalf("error = %v", err)
	}
	stored, _ := d.GetDeployment(context.Background(), f.current.ID)
	if stored.Status != db.DeployFailed {
		t.Fatalf("status = %s", stored.Status)
	}
	if len(px.ensure) != 0 || len(px.swaps) != 0 {
		t.Fatal("proxy touched on pull failure")
	}
}

func metricEvents(t *testing.T, d *db.DB, projectID string) []string {
	t.Helper()
	rows, err := d.ListProjectMetrics(context.Background(), projectID, time.Time{}, 200)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, row := range rows {
		if row.EventType != "sample" {
			events = append(events, row.EventType)
		}
	}
	return events
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestDeployUsesLocalNodeResolver(t *testing.T) {
	d := newDB(t)
	f := setupFixture(t, d, false)
	project, err := d.GetProject(context.Background(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	project.ServerID = db.ServerModeLocal
	if err := d.UpdateProject(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	px := &fakeProxy{}
	resolver := &fakeNodeResolver{runtime: rt, proxy: px}
	e := testEngine(d, rt, px, nil, fakeProber{})
	e.Runtime = nil
	e.Proxy = nil
	e.Nodes = resolver
	dep, err := e.Deploy(context.Background(), deploy.Request{
		ProjectID: f.project.ID, DeploymentID: f.current.ID,
	})
	if err != nil {
		t.Fatalf("local deploy via resolver: %v", err)
	}
	if dep.Status != db.DeployActive || resolver.serverID != db.ServerModeLocal {
		t.Fatalf("local deploy status=%s resolved=%q", dep.Status, resolver.serverID)
	}
}
