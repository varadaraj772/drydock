//go:build integration

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
)

func TestLiveDockerHardeningAndNetwork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	client, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Ping(ctx); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}

	projectID := fmt.Sprintf("prj_it_%d", time.Now().UnixNano())
	networkName, err := client.EnsureNetwork(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.cli.NetworkRemove(context.Background(), networkName)
	})
	inspectedNetwork, err := client.cli.NetworkInspect(ctx, networkName, network.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if inspectedNetwork.Driver != "bridge" || inspectedNetwork.Labels[LabelManagedBy] != ManagedByValue {
		t.Fatalf("network = %+v", inspectedNetwork)
	}

	imageRef := "caddy:2-alpine"
	if _, err := client.EnsureImage(ctx, imageRef, ""); err != nil {
		t.Skipf("cannot use %s: %v", imageRef, err)
	}
	name, _ := ContainerName(projectID, "dep_it")
	info, err := client.CreateAndStart(ctx, ContainerSpec{
		ProjectID: projectID, DeploymentID: "dep_it", Name: name,
		Image: imageRef, Cmd: []string{"caddy", "respond", "--listen", ":3000", "drydock integration"},
		NetworkName: networkName, ContainerPort: 3000, MemoryBytes: 128 << 20, NanoCPUs: 500_000_000,
		Labels: map[string]string{"drydock.test": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Stop(context.Background(), info.ID, 2*time.Second)
		_ = client.Remove(context.Background(), info.ID)
	})
	if !info.Running || info.HostPort == 0 {
		t.Fatalf("container info = %+v", info)
	}

	raw, err := client.cli.ContainerInspect(ctx, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	hc := raw.HostConfig
	if hc == nil {
		t.Fatal("missing host config")
	}
	if len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" {
		t.Fatalf("cap drop = %v", hc.CapDrop)
	}
	if len(hc.SecurityOpt) != 1 || hc.SecurityOpt[0] != "no-new-privileges" {
		t.Fatalf("security opt = %v", hc.SecurityOpt)
	}
	if hc.Memory != 128<<20 || hc.NanoCPUs != 500_000_000 {
		t.Fatalf("limits = %d/%d", hc.Memory, hc.NanoCPUs)
	}
	bindings := hc.PortBindings["3000/tcp"]
	if len(bindings) != 1 || bindings[0].HostIP != "127.0.0.1" {
		t.Fatalf("port bindings = %+v", bindings)
	}
	if raw.Config.Labels[LabelProject] != projectID || raw.Config.Labels[LabelDeployment] != "dep_it" {
		t.Fatalf("labels = %v", raw.Config.Labels)
	}

	var body []byte
	deadline := time.Now().Add(8 * time.Second)
	for {
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/", info.HostPort))
		if err == nil {
			body, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "drydock integration") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("container did not serve HTTP: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Build a throwaway image, then prove image removal works for GC.
	imageTag := fmt.Sprintf("drydock-it-label:%d", time.Now().UnixNano())
	buildImage := func() io.Reader {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		content := []byte("FROM scratch\nLABEL org.drydock.test=1\n")
		_ = tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(content))})
		_, _ = tw.Write(content)
		_ = tw.Close()
		return bytes.NewReader(buf.Bytes())
	}
	buildResp, err := client.cli.ImageBuild(ctx, buildImage(), types.ImageBuildOptions{
		Tags: []string{imageTag}, Remove: true, Dockerfile: "Dockerfile",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, buildResp.Body)
	buildResp.Body.Close()
	if _, err := client.cli.ImageInspect(ctx, imageTag); err != nil {
		t.Fatalf("built image missing: %v", err)
	}
	if err := client.RemoveImage(ctx, imageTag); err != nil {
		t.Fatal(err)
	}
	if _, err := client.cli.ImageInspect(ctx, imageTag); err == nil {
		t.Fatal("image still present after removal")
	}
	if _, err := client.BuildCachePrune(ctx); err != nil {
		t.Fatal(err)
	}

	list, err := client.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", LabelProject+"="+projectID))})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("managed containers = %d", len(list))
	}
}
