package state_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/state"
)

func openDB(t *testing.T, dir string) *db.DB {
	t.Helper()
	d, err := db.Open(context.Background(), db.Options{Path: filepath.Join(dir, "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func testCipher(t *testing.T) *crypto.Cipher {
	t.Helper()
	key := bytes.Repeat([]byte{9}, crypto.KeySize)
	c, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func seed(t *testing.T, d *db.DB, manager *secrets.Manager) (*db.Project, *db.Project) {
	t.Helper()
	ctx := context.Background()
	zeta, err := d.CreateProject(ctx, "Zeta", "zeta", "https://example.com/zeta.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	alpha, err := d.CreateProject(ctx, "Alpha", "alpha", "https://example.com/alpha.git", "develop", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := d.GetBuildConfig(ctx, zeta.ID)
	cfg.InstallCmd = "npm ci"
	cfg.BuildCmd = "npm run build"
	cfg.StartCmd = "node server.js"
	cfg.OutputDir = "dist"
	cfg.HealthPath = "/healthz"
	cfg.ContainerPort = 8080
	cfg.MemoryBytes = 768 << 20
	cfg.NanoCPUs = 1_500_000_000
	cfg.MemoryLimitMB = 768
	cfg.CPUCores = 1.5
	cfg.PidsLimit = 200
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertRoute(ctx, zeta.ID, "zeta.example.com", "drydock_route_"+zeta.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertRoute(ctx, alpha.ID, "alpha.example.com", "drydock_route_"+alpha.ID); err != nil {
		t.Fatal(err)
	}
	if manager != nil {
		if err := manager.SetEnv(ctx, zeta.ID, "DATABASE_URL", "postgres://super-secret-value", false); err != nil {
			t.Fatal(err)
		}
		if err := manager.SetEnv(ctx, zeta.ID, "NEXT_PUBLIC_API", "https://api.example.com", true); err != nil {
			t.Fatal(err)
		}
		if err := manager.PutInstanceSecret(ctx, "github_pem", "pem", []byte("-----BEGIN KEY-----\nvery-secret\n-----END KEY-----")); err != nil {
			t.Fatal(err)
		}
	}
	return zeta, alpha
}

func TestSnapshotDeterministicAndSecretFree(t *testing.T) {
	d := openDB(t, t.TempDir())
	manager := secrets.New(d, testCipher(t))
	seed(t, d, manager)

	s1, err := state.BuildSnapshot(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	first, err := state.Encode(s1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := state.BuildSnapshot(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	second, err := state.Encode(s2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("snapshot is not deterministic:\n%s\n---\n%s", first, second)
	}
	if !bytes.Contains(first, []byte(`slug = "alpha"`)) {
		t.Fatalf("alpha missing:\n%s", first)
	}
	if bytes.Index(first, []byte(`slug = "alpha"`)) > bytes.Index(first, []byte(`slug = "zeta"`)) {
		t.Fatalf("projects not sorted:\n%s", first)
	}
	for _, secret := range []string{"super-secret-value", "very-secret", "postgres://"} {
		if bytes.Contains(first, []byte(secret)) {
			t.Fatalf("TOML leaked secret %q:\n%s", secret, first)
		}
	}
	if !bytes.Contains(first, []byte(`key = "DATABASE_URL"`)) {
		t.Fatalf("env key metadata missing:\n%s", first)
	}
	if !bytes.Contains(first, []byte(`key = "NEXT_PUBLIC_API"`)) {
		t.Fatalf("build-time env key metadata missing:\n%s", first)
	}
	for _, want := range []string{"memory_limit_mb = 768", "cpu_cores = 1.5", "pids_limit = 200"} {
		if !bytes.Contains(first, []byte(want)) {
			t.Fatalf("resource field %q missing:\n%s", want, first)
		}
	}
}

func TestRestoreRoundTripWithBundle(t *testing.T) {
	dir1 := t.TempDir()
	d1 := openDB(t, dir1)
	cipher := testCipher(t)
	manager1 := secrets.New(d1, cipher)
	seed(t, d1, manager1)

	original, err := state.BuildSnapshot(context.Background(), d1)
	if err != nil {
		t.Fatal(err)
	}
	encodedBefore, err := state.Encode(original)
	if err != nil {
		t.Fatal(err)
	}
	appPEM := []byte("-----BEGIN TEST KEY-----\ndummy\n-----END TEST KEY-----")
	pemEnc, err := manager1.SealInstance("github_app_pem", "pem", appPEM)
	if err != nil {
		t.Fatal(err)
	}
	webhookEnc, err := manager1.SealInstance("github_webhook_secret", "webhook_secret", []byte("webhook-value"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d1.UpsertGitHubApp(context.Background(), db.GitHubApp{
		ID: "default", AppID: 123, Slug: "drydock-test", PEMEnc: pemEnc, WebhookSecretEnc: webhookEnc,
	}); err != nil {
		t.Fatal(err)
	}
	bundle, err := state.ExportBundle(context.Background(), d1, manager1)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.GitHubApp == nil || bundle.GitHubApp.AppID != 123 {
		t.Fatalf("github app missing from bundle: %+v", bundle.GitHubApp)
	}
	sealed, err := state.EncryptBundle(cipher, bundle)
	if err != nil {
		t.Fatal(err)
	}
	decodedBundle, err := state.DecryptBundle(cipher, sealed)
	if err != nil {
		t.Fatal(err)
	}

	d2 := openDB(t, t.TempDir())
	restorer := state.NewRestorer(d2)
	report, err := restorer.Restore(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	if report.Projects != 2 || report.Builds != 2 || report.Routes != 2 || report.EnvKeys != 2 {
		t.Fatalf("report = %+v", report)
	}

	manager2 := secrets.New(d2, cipher)
	envCount, secretCount, err := state.ApplyBundle(context.Background(), d2, manager2, decodedBundle, report.IDMap)
	if err != nil {
		t.Fatal(err)
	}
	if envCount != 2 || secretCount != 1 {
		t.Fatalf("applied env=%d secrets=%d", envCount, secretCount)
	}

	restored, err := state.BuildSnapshot(context.Background(), d2)
	if err != nil {
		t.Fatal(err)
	}
	encodedAfter, err := state.Encode(restored)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encodedBefore, encodedAfter) {
		t.Fatalf("round trip mismatch:\n--- before ---\n%s\n--- after ---\n%s", encodedBefore, encodedAfter)
	}

	zeta := findSlug(t, restored, "zeta")
	value, err := manager2.GetEnv(context.Background(), zeta.ID, "DATABASE_URL")
	if err != nil {
		t.Fatal(err)
	}
	if value != "postgres://super-secret-value" {
		t.Fatalf("env value = %q", value)
	}
	pem, err := manager2.GetInstanceSecret(context.Background(), "github_pem")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(pem, []byte("very-secret")) {
		t.Fatalf("instance secret not restored: %q", pem)
	}
	restoredApp, err := d2.GetGitHubApp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restoredApp.AppID != 123 || restoredApp.Slug != "drydock-test" {
		t.Fatalf("github app not restored: %+v", restoredApp)
	}
	restoredPEM, err := manager2.OpenInstance("github_app_pem", "pem", restoredApp.PEMEnc)
	if err != nil || !bytes.Equal(restoredPEM, appPEM) {
		t.Fatalf("github app pem mismatch: %v", err)
	}

	// Every restored env value must be encrypted at rest.
	rows, err := d2.ListEnvVars(context.Background(), zeta.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if bytes.Contains(row.ValueEnc, []byte("super-secret-value")) {
			t.Fatal("restored env value stored in plaintext")
		}
	}
}

func findSlug(t *testing.T, s state.Snapshot, slug string) state.Project {
	t.Helper()
	for _, p := range s.Projects {
		if p.Slug == slug {
			return p
		}
	}
	t.Fatalf("slug %s missing", slug)
	return state.Project{}
}

func TestWriteFileAtomicPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "drydock.toml")
	snap := state.Snapshot{FormatVersion: state.FormatVersion, Projects: []state.Project{{
		ID: "prj_abc", Name: "Demo", Slug: "demo", Branch: "main",
		Build: state.Build{Mode: "remote", DockerfilePath: "Dockerfile", HealthPath: "/", ContainerPort: 3000, MemoryBytes: 1 << 29, NanoCPUs: 1e9},
		Route: &state.Route{Host: "demo.example.com"},
	}}}
	if err := state.WriteFile(path, snap); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %04o", perm)
	}
	loaded, err := state.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Projects) != 1 || loaded.Projects[0].Route.Host != "demo.example.com" {
		t.Fatalf("loaded = %+v", loaded)
	}
}

func TestDecodeRejectsUnknownAndDuplicate(t *testing.T) {
	if _, err := state.Decode([]byte("format_version = 1\nbogus = true\n")); err == nil {
		t.Fatal("unknown key accepted")
	}
	dup := `
format_version = 1
[[projects]]
id = "prj_a"
name = "A"
slug = "same"
branch = "main"
[[projects]]
id = "prj_b"
name = "B"
slug = "same"
branch = "main"
`
	if _, err := state.Decode([]byte(dup)); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate slug error = %v", err)
	}
}

func TestBundleWrongKeyFails(t *testing.T) {
	bundle := state.SecretBundle{Version: state.BundleVersion}
	sealed, err := state.EncryptBundle(testCipher(t), bundle)
	if err != nil {
		t.Fatal(err)
	}
	otherKey := bytes.Repeat([]byte{3}, crypto.KeySize)
	other, _ := crypto.NewCipher(otherKey)
	if _, err := state.DecryptBundle(other, sealed); err == nil {
		t.Fatal("bundle decrypted with wrong key")
	}
}
