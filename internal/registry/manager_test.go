package registry_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func testManager(t *testing.T) (*registry.Manager, *db.DB) {
	t.Helper()
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	manager := secrets.New(database, cipher)
	return registry.New(database, manager), database
}

func TestCreateAndAuthHeader(t *testing.T) {
	manager, database := testManager(t)
	ctx := context.Background()
	record, err := manager.Create(ctx, registry.CreateInput{
		Name: "GHCR", Host: "https://ghcr.io/", Username: "owner", Password: "token-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Host != "ghcr.io" {
		t.Fatalf("host = %q, want ghcr.io", record.Host)
	}
	stored, err := database.GetRegistry(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored.PasswordEnc) == "token-value" {
		t.Fatal("registry password was stored in plaintext")
	}
	header, err := manager.AuthHeader(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["username"] != "owner" || payload["password"] != "token-value" || payload["serveraddress"] != "ghcr.io" {
		t.Fatalf("unexpected auth payload: %+v", payload)
	}
}

func TestUpdateAndProjectAuth(t *testing.T) {
	manager, database := testManager(t)
	ctx := context.Background()
	record, err := manager.Create(ctx, registry.CreateInput{
		Name: "private", Host: "registry.example.com:5000", Username: "bot", Password: "old",
	})
	if err != nil {
		t.Fatal(err)
	}
	password := "new-secret"
	host := "registry.example.com"
	updated, err := manager.Update(ctx, record.ID, registry.UpdateInput{Password: &password, Host: &host})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Host != host {
		t.Fatalf("host = %q, want %q", updated.Host, host)
	}
	project, err := database.CreateProject(ctx, "app", "app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	project.RegistryID = record.ID
	if err := database.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	auth, err := manager.AuthForProject(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if auth == "" {
		t.Fatal("expected registry auth for project")
	}
}

func TestNormalizeHostRejectsInvalid(t *testing.T) {
	for _, value := range []string{"", "   ", "https://", "bad host"} {
		if _, err := registry.NormalizeHost(value); err == nil {
			t.Fatalf("NormalizeHost(%q) accepted invalid host", value)
		}
	}
}
