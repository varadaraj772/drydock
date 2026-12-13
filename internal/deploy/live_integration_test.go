//go:build integration

package deploy_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdktypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/image"
	sdk "github.com/docker/docker/client"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
)

func TestLiveBlueGreenAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	cli, err := sdk.NewClientWithOpts(sdk.FromEnv, sdk.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	pingCtx, pingCancel := context.WithTimeout(ctx, 3*time.Second)
	defer pingCancel()
	if _, err := cli.Ping(pingCtx); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}
	info, err := cli.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	arch := "amd64"
	if strings.Contains(info.Architecture, "arm") || strings.Contains(info.Architecture, "aarch64") {
		arch = "arm64"
	}
	imageRef := buildAppImage(t, ctx, cli, arch)
	t.Cleanup(func() {
		_, _ = cli.ImageRemove(context.Background(), imageRef, image.RemoveOptions{Force: true, PruneChildren: true})
	})

	socket, frontURL, stopCaddy := startCaddy(t, ctx)
	defer stopCaddy()
	caddyClient := caddy.New(socket, caddy.WithTimeout(5*time.Second))

	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	project, err := d.CreateProject(ctx, "Integration", "integration-"+db.NewID(""), "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := d.GetBuildConfig(ctx, project.ID)
	cfg.BuildMode = db.BuildModeLocal
	cfg.HealthPath = "/"
	cfg.ContainerPort = 3000
	cfg.MemoryBytes = 128 << 20
	cfg.NanoCPUs = 500_000_000
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	host := "it-" + project.ID + ".example.com"
	if err := d.UpsertRoute(ctx, project.ID, host, "drydock_route_"+project.ID); err != nil {
		t.Fatal(err)
	}

	dockerClient, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	defer dockerClient.Close()
	engine := deploy.New(d, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{
		HealthTimeout:     15 * time.Second,
		HealthInterval:    100 * time.Millisecond,
		StabilityWindow:   3 * time.Second,
		StabilityInterval: 100 * time.Millisecond,
		DrainTimeout:      2 * time.Second,
	})
	t.Cleanup(func() {
		_ = caddyClient.DeleteRoute(context.Background(), project.ID)
		if deployments, err := d.ListDeployments(context.Background(), project.ID, 20); err == nil {
			seen := map[string]bool{}
			for _, dep := range deployments {
				if dep.ContainerID == "" || seen[dep.ContainerID] {
					continue
				}
				seen[dep.ContainerID] = true
				_ = dockerClient.Stop(context.Background(), dep.ContainerID, 2*time.Second)
				_ = dockerClient.Remove(context.Background(), dep.ContainerID)
			}
		}
		_ = cli.NetworkRemove(context.Background(), "drydock_net_"+project.ID)
	})

	first, err := engine.Deploy(ctx, deploy.Request{
		ProjectID: project.ID, ImageRef: imageRef, CommitSHA: "v1",
		Env: []string{"VERSION=v1"},
	})
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	if first.Status != db.DeployActive {
		t.Fatalf("first status = %s", first.Status)
	}
	if got := getBody(t, frontURL, host); got != "v1" {
		t.Fatalf("first body = %q", got)
	}

	second, err := engine.Deploy(ctx, deploy.Request{
		ProjectID: project.ID, ImageRef: imageRef, CommitSHA: "v2",
		Env: []string{"VERSION=v2"},
	})
	if err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	if second.Status != db.DeployActive {
		t.Fatalf("second status = %s", second.Status)
	}
	if got := getBody(t, frontURL, host); got != "v2" {
		t.Fatalf("second body = %q", got)
	}

	longWindow := deploy.New(d, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{
		HealthTimeout:     15 * time.Second,
		HealthInterval:    100 * time.Millisecond,
		StabilityWindow:   30 * time.Second,
		StabilityInterval: 100 * time.Millisecond,
		DrainTimeout:      2 * time.Second,
	})
	third, err := longWindow.Deploy(ctx, deploy.Request{
		ProjectID: project.ID, ImageRef: imageRef, CommitSHA: "v3",
		Env: []string{"VERSION=v3", "CRASH_AFTER=1s"},
	})
	if !errors.Is(err, deploy.ErrRolledBack) {
		t.Fatalf("crash deploy error = %v", err)
	}
	if third.Status != db.DeployRolledBack {
		t.Fatalf("crash status = %s", third.Status)
	}
	if got := getBody(t, frontURL, host); got != "v2" {
		t.Fatalf("traffic did not return to previous release: %q", got)
	}
	active, err := d.ActiveDeployment(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if active.ID != second.ID {
		t.Fatalf("active deployment = %s, want %s", active.ID, second.ID)
	}
}

func getBody(t *testing.T, frontURL, host string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, frontURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxy status = %d body = %s", resp.StatusCode, body)
	}
	return strings.TrimSpace(string(body))
}

func buildAppImage(t *testing.T, ctx context.Context, cli *sdk.Client, arch string) string {
	t.Helper()
	dir := t.TempDir()
	source := `package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

func main() {
	version := os.Getenv("VERSION")
	if version == "" {
		version = "ok"
	}
	if after := os.Getenv("CRASH_AFTER"); after != "" {
		if duration, err := time.ParseDuration(after); err == nil {
			go func() {
				time.Sleep(duration)
				os.Exit(1)
			}()
		}
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, version)
	})
	_ = http.ListenAndServe(":"+port, nil)
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", filepath.Join(dir, "server"), "main.go")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fixture server: %v\n%s", err, output)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeTar := func(name string, mode int64, data []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeTar("Dockerfile", 0o644, []byte("FROM scratch\nCOPY server /server\nENV PORT=3000\nENTRYPOINT [\"/server\"]\n"))
	server, err := os.ReadFile(filepath.Join(dir, "server"))
	if err != nil {
		t.Fatal(err)
	}
	writeTar("server", 0o755, server)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	tag := fmt.Sprintf("drydock-it-app:%d", time.Now().UnixNano())
	resp, err := cli.ImageBuild(ctx, bytes.NewReader(buf.Bytes()), sdktypes.ImageBuildOptions{
		Tags: []string{tag}, Dockerfile: "Dockerfile", Remove: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	for {
		var message struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&message); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode build output: %v", err)
		}
		if message.Error != "" {
			t.Fatalf("docker build failed: %s", message.Error)
		}
	}
	return tag
}

func startCaddy(t *testing.T, ctx context.Context) (string, string, func()) {
	t.Helper()
	bin, err := exec.LookPath("caddy")
	if err != nil {
		t.Skip("caddy binary not found")
	}
	dir, err := os.MkdirTemp("", "drydock-it-caddy-")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "admin.sock")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	configPath := filepath.Join(dir, "caddy.json")
	config := fmt.Sprintf(`{
		"admin": {"listen": "unix/%s"},
		"apps": {"http": {"servers": {"drydock": {"listen": ["127.0.0.1:%d"], "automatic_https": {"disable": true}, "routes": []}}}}
	}`, socket, port)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "run", "--config", configPath)
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = os.RemoveAll(dir)
	}
	t.Cleanup(stop)

	client := caddy.New(socket, caddy.WithTimeout(5*time.Second))
	deadline := time.Now().Add(8 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, time.Second)
		err := client.Ping(pingCtx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("caddy did not start: %v\n%s", err, logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return socket, fmt.Sprintf("http://127.0.0.1:%d/", port), stop
}
