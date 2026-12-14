package builder

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
)

type fakeRunner struct {
	commands []Command
	err      error
}

func (f *fakeRunner) Run(_ context.Context, cmd Command) error {
	f.commands = append(f.commands, cmd)
	return f.err
}

func testProject() db.Project {
	return db.Project{ID: "prj_abc", Slug: "demo-app", RepoFullName: "acme/demo"}
}

func testConfig() db.BuildConfig {
	return db.BuildConfig{
		ProjectID: "prj_abc", BuildMode: db.BuildModeLocal, DockerfilePath: "Dockerfile",
		BuildCmd: "npm run build", StartCmd: "node dist/server.js", InstallCmd: "npm ci",
		OutputDir: "dist", HealthPath: "/", ContainerPort: 3000,
		MemoryBytes: 512 << 20, NanoCPUs: 1_000_000_000,
	}
}

func TestRailpackBuildUsesCacheKeyAndOverrides(t *testing.T) {
	runner := &fakeRunner{}
	b := New(Options{RailpackBin: "railpack"})
	b.SetRunner(runner)
	req := BuildRequest{
		Project: testProject(), Config: testConfig(), RepoDir: t.TempDir(),
		ImageRef: "drydock/demo:abc", BuildEnv: []string{"NPM_TOKEN=secret"}, Logs: io.Discard,
	}
	result, err := b.Build(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Tier != "railpack" {
		t.Fatalf("tier = %q", result.Tier)
	}
	if len(runner.commands) != 2 {
		t.Fatalf("commands = %d", len(runner.commands))
	}
	prepare := strings.Join(runner.commands[0].Args, " ")
	if !strings.Contains(prepare, "prepare") || !strings.Contains(prepare, "--plan-out") || !strings.Contains(prepare, "--info-out") {
		t.Fatalf("prepare args = %s", prepare)
	}
	build := strings.Join(runner.commands[1].Args, " ")
	for _, want := range []string{"build", "--cache-key prj_abc", "--build-cmd", "--start-cmd", "RAILPACK_INSTALL_CMD=npm ci", "RAILPACK_SPA_OUTPUT_DIR=dist", "--env NPM_TOKEN"} {
		if !strings.Contains(build, want) {
			t.Fatalf("build args missing %q: %s", want, build)
		}
	}
	if strings.Contains(build, "secret") {
		t.Fatal("build secret value appeared in command arguments")
	}
	if !strings.Contains(strings.Join(runner.commands[1].Env, " "), "NPM_TOKEN=secret") {
		t.Fatal("build secret not passed through process env")
	}
}

func TestDockerfileTier(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	b := New(Options{DockerBin: "docker"})
	b.SetRunner(runner)
	req := BuildRequest{
		Project: testProject(), Config: testConfig(), RepoDir: dir,
		ImageRef: "drydock/demo:abc", BuildEnv: []string{"A=1"}, Logs: io.Discard,
	}
	result, err := b.Build(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Tier != "dockerfile" {
		t.Fatalf("tier = %q", result.Tier)
	}
	args := strings.Join(runner.commands[0].Args, " ")
	if !strings.Contains(args, "buildx build") || !strings.Contains(args, "--build-arg A=1") {
		t.Fatalf("args = %s", args)
	}
	for _, want := range []string{"--resource memory=536870912", "--resource cpu-quota=100000"} {
		if !strings.Contains(args, want) {
			t.Fatalf("resource limit missing %q: %s", want, args)
		}
	}
}

func TestBuildMemoryGuard(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	b := New(Options{DockerBin: "docker", BuildMemoryBytes: 1024 << 20})
	b.SetRunner(runner)
	cfg := testConfig()
	cfg.BuildMemoryLimitMB = 2048
	req := BuildRequest{
		Project: testProject(), Config: cfg, RepoDir: dir,
		ImageRef: "drydock/demo:abc", Logs: io.Discard,
	}
	if _, err := b.Build(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(runner.commands[0].Args, " ")
	if !strings.Contains(args, "--resource memory=2147483648") {
		t.Fatalf("project build memory missing: %s", args)
	}
	if runner.commands[0].MemoryBytes != 2048<<20 {
		t.Fatalf("process memory = %d", runner.commands[0].MemoryBytes)
	}

	cfg.BuildMemoryLimitMB = 0
	req.Config = cfg
	runner.commands = nil
	if _, err := b.Build(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	args = strings.Join(runner.commands[0].Args, " ")
	if !strings.Contains(args, "--resource memory=1073741824") {
		t.Fatalf("global build memory fallback missing: %s", args)
	}
}

func TestLocalImageRef(t *testing.T) {
	if got := LocalImageRef("My App", "1234567890abcdef"); got != "drydock/my-app:1234567890abcdef" {
		t.Fatalf("ref = %q", got)
	}
	if got := RemoteImageRef("Acme/Demo", "abcdef"); got != "ghcr.io/acme/demo:abcdef" {
		t.Fatalf("remote ref = %q", got)
	}
}

func TestGenerateWorkflow(t *testing.T) {
	yaml, err := GenerateWorkflow(WorkflowRequest{
		BaseURL: "https://drydock.example.com", FullName: "acme/demo",
		Branch: "develop", ProjectSlug: "demo", BuildCmd: "npm run build",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"branches:", "develop", "/api/webhooks/build", "steps.meta.outputs.image", "railpack build", "DRYDOCK_WEBHOOK_SECRET", "demo"} {
		if !strings.Contains(yaml, want) {
			t.Fatalf("workflow missing %q:\n%s", want, yaml)
		}
	}
	if strings.Contains(yaml, "-----BEGIN") {
		t.Fatal("workflow contains private key material")
	}
}
