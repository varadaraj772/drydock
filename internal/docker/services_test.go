package docker

import (
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
)

func TestServiceConfigsEnforceLimitsAndVolume(t *testing.T) {
	spec := ServiceSpec{
		ServiceID: "svc_1", Name: "drydock-svc-db", Image: "postgres:18-alpine",
		Env: []string{"POSTGRES_PASSWORD=secret"}, Cmd: []string{"postgres"},
		NetworkName: "drydock-internal", VolumeName: "drydock_svc_svc_1_data",
		VolumeTarget: "/var/lib/postgresql", ContainerPort: 5432, ExposePort: true,
		MemoryBytes: 256 << 20, NanoCPUs: 500_000_000, PidsLimit: 64,
		StopTimeout: 60 * time.Second,
	}
	cfg, host := serviceConfigs(spec)
	if cfg.Image != spec.Image || cfg.Hostname != spec.Name {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.StopTimeout == nil || *cfg.StopTimeout != 60 {
		t.Fatalf("stop timeout = %v", cfg.StopTimeout)
	}
	if len(host.Binds) != 1 || host.Binds[0] != "drydock_svc_svc_1_data:/var/lib/postgresql" {
		t.Fatalf("binds = %v", host.Binds)
	}
	if host.NetworkMode != container.NetworkMode("drydock-internal") {
		t.Fatalf("network = %q", host.NetworkMode)
	}
	if host.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Fatalf("restart policy = %q", host.RestartPolicy.Name)
	}
	if host.LogConfig.Type != "json-file" || host.LogConfig.Config["max-size"] != "10m" || host.LogConfig.Config["max-file"] != "3" {
		t.Fatalf("log config = %+v", host.LogConfig)
	}
	if host.Memory != spec.MemoryBytes || host.MemorySwap != spec.MemoryBytes ||
		host.NanoCPUs != spec.NanoCPUs {
		t.Fatalf("resources = %+v", host.Resources)
	}
	if host.PidsLimit == nil || *host.PidsLimit != 64 {
		t.Fatalf("pids = %v", host.PidsLimit)
	}
	bindings := host.PortBindings["5432/tcp"]
	if len(bindings) != 1 || bindings[0].HostIP != "127.0.0.1" {
		t.Fatalf("port bindings = %v", bindings)
	}
}

func TestServiceConfigsMongoConfigVolume(t *testing.T) {
	_, host := serviceConfigs(ServiceSpec{
		ServiceID: "svc_1", Name: "drydock-svc-mongo", Image: "mongo:8",
		NetworkName: "drydock-internal", VolumeName: "drydock_svc_1_data",
		VolumeTarget: "/data/db", ConfigVolumeName: "drydock_svc_1_configdb",
		ConfigVolumeTarget: "/data/configdb", ContainerPort: 27017,
	})
	if len(host.Binds) != 2 {
		t.Fatalf("mongo binds = %v", host.Binds)
	}
	if host.Binds[0] != "drydock_svc_1_data:/data/db" || host.Binds[1] != "drydock_svc_1_configdb:/data/configdb" {
		t.Fatalf("mongo binds = %v", host.Binds)
	}
}

func TestServiceConfigsNoPortByDefault(t *testing.T) {
	_, host := serviceConfigs(ServiceSpec{
		ServiceID: "svc_1", Name: "drydock-svc-db", Image: "redis:8-alpine",
		NetworkName: "drydock-internal", VolumeName: "vol", VolumeTarget: "/data",
		ContainerPort: 6379,
	})
	if len(host.PortBindings) != 0 {
		t.Fatalf("service exposed ports by default: %v", host.PortBindings)
	}
}
