package addons_test

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

type fakeRuntime struct {
	exists        bool
	createSpec    docker.ServiceSpec
	volumeRemoved string
	stopped       bool
}

func (f *fakeRuntime) EnsureInternalNetwork(context.Context) (string, error) {
	return "drydock-internal", nil
}
func (f *fakeRuntime) EnsureVolume(context.Context, string, map[string]string) error { return nil }
func (f *fakeRuntime) CreateService(_ context.Context, spec docker.ServiceSpec) (docker.ContainerInfo, error) {
	f.createSpec = spec
	f.exists = true
	return docker.ContainerInfo{ID: "svc-container", Running: true}, nil
}
func (f *fakeRuntime) StartContainer(context.Context, string) error {
	f.exists = true
	return nil
}
func (f *fakeRuntime) Inspect(context.Context, string) (docker.ContainerInfo, error) {
	if !f.exists {
		return docker.ContainerInfo{}, docker.ErrNotFound
	}
	return docker.ContainerInfo{ID: "svc-container", Running: true}, nil
}
func (f *fakeRuntime) InspectPort(context.Context, string, int) (docker.ContainerInfo, error) {
	return f.Inspect(context.Background(), "")
}
func (f *fakeRuntime) Stop(context.Context, string, time.Duration) error {
	f.stopped = true
	return nil
}
func (f *fakeRuntime) Remove(context.Context, string) error {
	f.exists = false
	return nil
}
func (f *fakeRuntime) RemoveVolume(_ context.Context, name string) error {
	f.volumeRemoved = name
	return nil
}
func (f *fakeRuntime) Exec(context.Context, string, []string, []string, io.Reader, io.Writer, io.Writer) error {
	return nil
}
func (f *fakeRuntime) CopyFromContainer(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("data")), nil
}
func (f *fakeRuntime) CopyToContainer(context.Context, string, string, io.Reader) error { return nil }

func serviceTestManager(t *testing.T) (*addons.Manager, *fakeRuntime, *secrets.Manager, *db.DB) {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	cipher, err := crypto.NewCipher(bytes.Repeat([]byte{3}, crypto.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(d, cipher)
	runtime := &fakeRuntime{}
	return addons.New(d, runtime, secretManager, nil), runtime, secretManager, d
}

func TestManagerCreateEncryptsAndAppliesPostgresDefaults(t *testing.T) {
	manager, runtime, secretManager, d := serviceTestManager(t)
	service, err := manager.Create(context.Background(), addons.CreateInput{
		Name: "primary", Engine: db.ServicePostgres, Password: "supersecret",
		MemoryLimitMB: 256, CPUCores: 0.5, PidsLimit: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.createSpec.VolumeTarget != "/var/lib/postgresql" {
		t.Fatalf("volume target = %q", runtime.createSpec.VolumeTarget)
	}
	if runtime.createSpec.MemoryBytes != 256<<20 || runtime.createSpec.NanoCPUs != 500_000_000 || runtime.createSpec.PidsLimit != 64 {
		t.Fatalf("service limits = %+v", runtime.createSpec)
	}
	if !strings.Contains(strings.Join(runtime.createSpec.Env, "\n"), "POSTGRES_PASSWORD=supersecret") {
		t.Fatalf("service env = %v", runtime.createSpec.Env)
	}
	stored, err := d.GetService(context.Background(), service.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored.PasswordEnc, []byte("supersecret")) {
		t.Fatal("password stored in plaintext")
	}
	if redacted := secretManager.Redactor().RedactString("supersecret"); redacted == "supersecret" {
		t.Fatal("service password missing from redaction index")
	}
}

func TestManagerDeleteVolumeRequiresFlag(t *testing.T) {
	manager, runtime, _, _ := serviceTestManager(t)
	service, err := manager.Create(context.Background(), addons.CreateInput{
		Name: "cache", Engine: db.ServiceRedis, Password: "pw",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete(context.Background(), service, false); err != nil {
		t.Fatal(err)
	}
	if runtime.volumeRemoved != "" {
		t.Fatalf("volume removed without explicit flag: %s", runtime.volumeRemoved)
	}

	manager2, runtime2, _, _ := serviceTestManager(t)
	service2, err := manager2.Create(context.Background(), addons.CreateInput{
		Name: "cache", Engine: db.ServiceRedis, Password: "pw",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager2.Delete(context.Background(), service2, true); err != nil {
		t.Fatal(err)
	}
	if runtime2.volumeRemoved != service2.VolumeName {
		t.Fatalf("volume removal = %q, want %q", runtime2.volumeRemoved, service2.VolumeName)
	}
}
