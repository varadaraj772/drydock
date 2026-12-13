package secrets_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func setup(t *testing.T) (*db.DB, *secrets.Manager, *crypto.Cipher) {
	t.Helper()
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })

	key := make([]byte, crypto.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return database, secrets.New(database, cipher), cipher
}

func project(t *testing.T, d *db.DB) *db.Project {
	t.Helper()
	p, err := d.CreateProject(context.Background(), "Demo", "demo-"+db.NewID(""), "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnvEncryptedAtRest(t *testing.T) {
	d, m, _ := setup(t)
	ctx := context.Background()
	p := project(t, d)

	const value = "postgres://app:s3cr3t@db:5432/app"
	if err := m.SetEnv(ctx, p.ID, "DATABASE_URL", value, false); err != nil {
		t.Fatal(err)
	}
	got, err := m.GetEnv(ctx, p.ID, "DATABASE_URL")
	if err != nil {
		t.Fatal(err)
	}
	if got != value {
		t.Fatalf("value = %q", got)
	}

	rows, err := d.ListEnvVars(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if bytes.Contains(rows[0].ValueEnc, []byte(value)) || bytes.Contains(rows[0].ValueEnc, []byte("s3cr3t")) {
		t.Fatal("plaintext found in database ciphertext")
	}
	if rows[0].ValueEnc[0] != 1 {
		t.Fatalf("envelope version = %d", rows[0].ValueEnc[0])
	}

	if _, err := m.GetEnv(ctx, p.ID, "MISSING"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("missing env error = %v", err)
	}
}

func TestBuildAndRuntimeSeparation(t *testing.T) {
	d, m, _ := setup(t)
	ctx := context.Background()
	p := project(t, d)

	if err := m.SetEnv(ctx, p.ID, "BUILD_FLAG", "build-only", true); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnv(ctx, p.ID, "RUNTIME_SECRET", "runtime-only", false); err != nil {
		t.Fatal(err)
	}

	runtimeEnv, err := m.RuntimeEnv(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(runtimeEnv) != 1 || runtimeEnv[0] != "RUNTIME_SECRET=runtime-only" {
		t.Fatalf("runtime env = %v", runtimeEnv)
	}
	buildEnv, err := m.BuildEnv(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(buildEnv) != 1 || buildEnv[0] != "BUILD_FLAG=build-only" {
		t.Fatalf("build env = %v", buildEnv)
	}
}

func TestRedactionIndexRefresh(t *testing.T) {
	d, m, cipher := setup(t)
	ctx := context.Background()
	p := project(t, d)

	if err := m.SetEnv(ctx, p.ID, "API_TOKEN", "tok_live_123456", false); err != nil {
		t.Fatal(err)
	}
	if err := m.PutInstanceSecret(ctx, "github_app_pem", "pem", []byte("-----BEGIN KEY-----\nabc123\n-----END KEY-----")); err != nil {
		t.Fatal(err)
	}

	pem := "-----BEGIN KEY-----\nabc123\n-----END KEY-----"
	for _, line := range []string{
		"auth tok_live_123456 used",
		"key " + pem,
	} {
		got := m.Redactor().RedactString(line)
		if strings.Contains(got, "tok_live_123456") || strings.Contains(got, "abc123") {
			t.Fatalf("secret leaked: %q -> %q", line, got)
		}
	}

	// A restart only has ciphertext; Refresh must rebuild the index.
	manager2 := secrets.New(d, cipher)
	if err := manager2.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := manager2.Redactor().RedactString("tok_live_123456"); got != "[REDACTED]" {
		t.Fatalf("refreshed redactor = %q", got)
	}
}

func TestInstanceSecretRoundTrip(t *testing.T) {
	_, m, _ := setup(t)
	ctx := context.Background()

	pem := []byte("-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----")
	if err := m.PutInstanceSecret(ctx, "github_pem", "pem", pem); err != nil {
		t.Fatal(err)
	}
	got, err := m.GetInstanceSecret(ctx, "github_pem")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, pem) {
		t.Fatal("instance secret round trip mismatch")
	}
	if err := m.DeleteInstanceSecret(ctx, "github_pem"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GetInstanceSecret(ctx, "github_pem"); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted secret error = %v", err)
	}
}

func TestTamperedCiphertextFailsClosed(t *testing.T) {
	d, m, _ := setup(t)
	ctx := context.Background()
	p := project(t, d)
	if err := m.SetEnv(ctx, p.ID, "TOKEN", "abc", false); err != nil {
		t.Fatal(err)
	}
	rows, _ := d.ListEnvVars(ctx, p.ID)
	tampered := append([]byte(nil), rows[0].ValueEnc...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := d.Writer().ExecContext(ctx, `UPDATE env_vars SET value_enc = ? WHERE id = ?`, tampered, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GetEnv(ctx, p.ID, "TOKEN"); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	if err := m.Refresh(ctx); err == nil {
		t.Fatal("Refresh accepted tampered ciphertext")
	}
}

func TestValidateEnvKey(t *testing.T) {
	for _, key := range []string{"DATABASE_URL", "PORT", "_PRIVATE", "A1"} {
		if err := secrets.ValidateEnvKey(key); err != nil {
			t.Errorf("%s rejected: %v", key, err)
		}
	}
	for _, key := range []string{"", "1PORT", "WITH-DASH", "WITH SPACE", "X=Y"} {
		if err := secrets.ValidateEnvKey(key); err == nil {
			t.Errorf("%q accepted", key)
		}
	}
}
