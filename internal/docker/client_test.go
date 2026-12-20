package docker

import (
	"testing"

	"github.com/docker/docker/api/types/container"
)

func testSpec() ContainerSpec {
	return ContainerSpec{
		ProjectID:     "prj_abc",
		DeploymentID:  "dep_123",
		Name:          "drydock-prj_abc-dep_123",
		Image:         "ghcr.io/example/app:latest",
		Env:           []string{"DATABASE_URL=postgres://secret"},
		Labels:        map[string]string{LabelManagedBy: "attacker", "custom": "yes"},
		NetworkName:   "drydock_net_prj_abc",
		ContainerPort: 3000,
		MemoryBytes:   256 << 20,
		NanoCPUs:      500_000_000,
		PidsLimit:     128,
	}
}

func TestContainerConfigsEnforceIsolation(t *testing.T) {
	spec := testSpec()
	cfg, host := containerConfigs(spec)

	if cfg.Image != spec.Image {
		t.Fatalf("image = %q", cfg.Image)
	}
	if len(cfg.Env) != 1 || cfg.Env[0] != spec.Env[0] {
		t.Fatalf("env = %v", cfg.Env)
	}
	if cfg.Labels[LabelManagedBy] != ManagedByValue {
		t.Fatalf("managed-by = %q", cfg.Labels[LabelManagedBy])
	}
	if cfg.Labels[LabelProject] != spec.ProjectID || cfg.Labels[LabelDeployment] != spec.DeploymentID {
		t.Fatalf("labels = %v", cfg.Labels)
	}
	if cfg.Labels["custom"] != "yes" {
		t.Fatalf("custom label lost: %v", cfg.Labels)
	}

	if len(host.CapDrop) != 1 || host.CapDrop[0] != "ALL" {
		t.Fatalf("CapDrop = %v", host.CapDrop)
	}
	if len(host.SecurityOpt) != 1 || host.SecurityOpt[0] != "no-new-privileges" {
		t.Fatalf("SecurityOpt = %v", host.SecurityOpt)
	}
	if host.Memory != spec.MemoryBytes || host.MemorySwap != spec.MemoryBytes {
		t.Fatalf("memory = %d swap = %d", host.Memory, host.MemorySwap)
	}
	if host.NanoCPUs != spec.NanoCPUs {
		t.Fatalf("nano cpus = %d", host.NanoCPUs)
	}
	if host.LogConfig.Type != "json-file" || host.LogConfig.Config["max-size"] != "10m" || host.LogConfig.Config["max-file"] != "3" {
		t.Fatalf("log config = %+v", host.LogConfig)
	}
	if host.PidsLimit == nil || *host.PidsLimit != 128 {
		t.Fatalf("pids limit = %v", host.PidsLimit)
	}
	if host.NetworkMode != container.NetworkMode(spec.NetworkName) {
		t.Fatalf("network = %q", host.NetworkMode)
	}
	if host.Privileged {
		t.Fatal("container is privileged")
	}
	if host.AutoRemove {
		t.Fatal("AutoRemove would hide crashed candidates")
	}
	if host.RestartPolicy.Name != container.RestartPolicyDisabled {
		t.Fatalf("restart policy = %q", host.RestartPolicy.Name)
	}

	bindings := host.PortBindings["3000/tcp"]
	if len(bindings) != 1 {
		t.Fatalf("bindings = %v", bindings)
	}
	if bindings[0].HostIP != "127.0.0.1" {
		t.Fatalf("host ip = %q, want loopback", bindings[0].HostIP)
	}
	if bindings[0].HostPort != "" {
		t.Fatalf("host port = %q, want Docker-allocated", bindings[0].HostPort)
	}
	if _, ok := cfg.ExposedPorts["3000/tcp"]; !ok {
		t.Fatalf("exposed ports = %v", cfg.ExposedPorts)
	}
}

func TestContainerConfigsDefaultPort(t *testing.T) {
	spec := testSpec()
	spec.ContainerPort = 0
	_, host := containerConfigs(spec)
	if _, ok := host.PortBindings["3000/tcp"]; !ok {
		t.Fatalf("default port missing: %v", host.PortBindings)
	}
}

func TestSpecValidationRequiresLimits(t *testing.T) {
	for name, mutate := range map[string]func(*ContainerSpec){
		"no image":   func(s *ContainerSpec) { s.Image = "" },
		"no network": func(s *ContainerSpec) { s.NetworkName = "" },
		"no memory":  func(s *ContainerSpec) { s.MemoryBytes = 0 },
		"no cpu":     func(s *ContainerSpec) { s.NanoCPUs = 0 },
		"bad pids":   func(s *ContainerSpec) { s.PidsLimit = -1 },
		"bad name":   func(s *ContainerSpec) { s.Name = "../escape" },
	} {
		t.Run(name, func(t *testing.T) {
			spec := testSpec()
			mutate(&spec)
			if err := spec.validate(); err == nil {
				t.Fatalf("%s accepted", name)
			}
		})
	}
	if err := testSpec().validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
}

func TestNetworkName(t *testing.T) {
	name, err := NetworkName("prj_abc")
	if err != nil {
		t.Fatal(err)
	}
	if name != "drydock_net_prj_abc" {
		t.Fatalf("name = %q", name)
	}
	for _, bad := range []string{"", "a/b", "../x", "has space"} {
		if _, err := NetworkName(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestContainerName(t *testing.T) {
	name, err := ContainerName("prj_abc", "dep_123")
	if err != nil {
		t.Fatal(err)
	}
	if name != "drydock-prj_abc-dep_123" {
		t.Fatalf("name = %q", name)
	}
	if _, err := ContainerName("prj_abc", "bad/id"); err == nil {
		t.Fatal("unsafe deployment id accepted")
	}
}

func TestComputeStats(t *testing.T) {
	raw := container.StatsResponse{
		CPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 300},
			SystemUsage: 2000,
			OnlineCPUs:  2,
		},
		PreCPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 100},
			SystemUsage: 1000,
		},
		MemoryStats: container.MemoryStats{
			Usage: 80 << 20,
			Limit: 256 << 20,
			Stats: map[string]uint64{"rss": 64 << 20},
		},
	}
	stats := computeStats(raw)
	if stats.CPUPercent != 40 {
		t.Fatalf("cpu percent = %v, want 40", stats.CPUPercent)
	}
	if stats.MemoryRSSBytes != 64<<20 || stats.MemoryLimitBytes != 256<<20 {
		t.Fatalf("memory stats = %+v", stats)
	}
}

func TestDialAddress(t *testing.T) {
	if got := DialAddress(41000); got != "127.0.0.1:41000" {
		t.Fatalf("dial = %q", got)
	}
}

func TestProjectVolumeNameAndContainerBinds(t *testing.T) {
	name, err := ProjectVolumeName("prj_abc123", "/app/data")
	if err != nil {
		t.Fatal(err)
	}
	again, err := ProjectVolumeName("prj_abc123", "/app/data")
	if err != nil || again != name {
		t.Fatalf("volume name not deterministic: %q vs %q err=%v", name, again, err)
	}
	if !safeName.MatchString(name) {
		t.Fatalf("volume name %q is not Docker safe", name)
	}
	otherTarget, _ := ProjectVolumeName("prj_abc123", "/app/config")
	otherProject, _ := ProjectVolumeName("prj_other", "/app/data")
	if otherTarget == name || otherProject == name {
		t.Fatalf("volume names collided: %q %q %q", name, otherTarget, otherProject)
	}
	for _, bad := range []string{"", "relative", "/", "/a/../b", "/has space", "/with:colon"} {
		if ValidateVolumePath(bad) {
			t.Fatalf("unsafe volume path %q accepted", bad)
		}
		if _, err := ProjectVolumeName("prj_abc123", bad); err == nil {
			t.Fatalf("unsafe volume target %q accepted", bad)
		}
	}

	spec := testSpec()
	spec.Volumes = []VolumeMount{{Name: name, Target: "/app/data"}}
	if err := spec.validate(); err != nil {
		t.Fatalf("valid volume mount rejected: %v", err)
	}
	_, host := containerConfigs(spec)
	if len(host.Binds) != 1 || host.Binds[0] != name+":/app/data" {
		t.Fatalf("container binds = %v, want %s:/app/data", host.Binds, name)
	}
	duplicate := testSpec()
	duplicate.Volumes = []VolumeMount{
		{Name: name, Target: "/app/data"},
		{Name: name + "_2", Target: "/app/data"},
	}
	if err := duplicate.validate(); err == nil {
		t.Fatal("duplicate volume target accepted")
	}
	badMount := testSpec()
	badMount.Volumes = []VolumeMount{{Name: "../escape", Target: "/app/data"}}
	if err := badMount.validate(); err == nil {
		t.Fatal("unsafe volume name accepted")
	}
}

func TestContainerConfigsExplicitCapAddKeepsDropAll(t *testing.T) {
	spec := testSpec()
	spec.CapAdd = []string{"CHOWN", "SETGID", "SETUID"}
	_, host := containerConfigs(spec)
	if len(host.CapDrop) != 1 || host.CapDrop[0] != "ALL" {
		t.Fatalf("CapDrop = %v, want unconditional ALL", host.CapDrop)
	}
	if len(host.CapAdd) != 3 || host.CapAdd[0] != "CHOWN" || host.CapAdd[2] != "SETUID" {
		t.Fatalf("CapAdd = %v", host.CapAdd)
	}
	if len(host.SecurityOpt) != 1 || host.SecurityOpt[0] != "no-new-privileges" {
		t.Fatalf("SecurityOpt = %v", host.SecurityOpt)
	}
}

func TestCapAddValidationAllowlist(t *testing.T) {
	for _, capability := range []string{"CHOWN", "NET_BIND_SERVICE", "SETGID", "SETUID"} {
		if err := ValidateCapAdd(capability); err != nil {
			t.Fatalf("%q rejected: %v", capability, err)
		}
	}
	for _, capability := range []string{"ALL", "SYS_ADMIN", "NET_ADMIN", "setuid", "", "CAP_SETUID"} {
		if err := ValidateCapAdd(capability); err == nil {
			t.Fatalf("%q accepted", capability)
		}
	}
	spec := testSpec()
	spec.CapAdd = []string{"SETUID", "SETUID"}
	if err := spec.validate(); err == nil {
		t.Fatal("duplicate cap_add accepted")
	}
	spec.CapAdd = []string{"SYS_ADMIN"}
	if err := spec.validate(); err == nil {
		t.Fatal("privileged cap_add accepted")
	}
}
