package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func cliServerFixture(t *testing.T) (config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key")
	if err := os.WriteFile(keyPath, make([]byte, crypto.KeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "drydock.db")
	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return config.Config{
		DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath, ListenAddr: ":8080",
	}, dbPath
}

func TestServerCLIAddListRedactionAndRemoveGuard(t *testing.T) {
	cfg, dbPath := cliServerFixture(t)
	out, err := captureStdout(t, func() error {
		return serverAddCmd(cfg, []string{"edge", "--agent"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "server added: edge") ||
		!strings.Contains(out, "drydock agent --join ") ||
		!strings.Contains(out, "--control-plane http://127.0.0.1:8080") {
		t.Fatalf("agent add output = %s", out)
	}
	var token string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "join token") {
			_, token, _ = strings.Cut(line, ": ")
			token = strings.TrimSpace(token)
		}
	}
	if token == "" {
		t.Fatalf("join token missing from output: %s", out)
	}

	rawKey := "TEST-PRIVATE-KEY-MATERIAL"
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, []byte(rawKey), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error {
		return serverAddCmd(cfg, []string{
			"sshbox", "--ssh", "root@10.1.2.3", "--port", "2222",
			"--key", keyPath, "--known-hosts", "/tmp/known_hosts",
			"--fingerprint", "SHA256:test",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "server added: sshbox") || strings.Contains(out, rawKey) {
		t.Fatalf("ssh add output = %s", out)
	}

	jsonOut, err := captureStdout(t, func() error { return serverListCmd(cfg, []string{"--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, rawKey, "ssh_key_encrypted", "agent_token_hash", "ssh_key"} {
		if secret == "ssh_key" {
			if strings.Contains(jsonOut, `"ssh_key"`) || strings.Contains(jsonOut, `"ssh_key":`) {
				t.Fatalf("list leaked field %q: %s", secret, jsonOut)
			}
			continue
		}
		if strings.Contains(jsonOut, secret) {
			t.Fatalf("list leaked %q: %s", secret, jsonOut)
		}
	}
	var listed []map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &listed); err != nil {
		t.Fatalf("list --json: %v: %s", err, jsonOut)
	}
	if len(listed) != 3 {
		t.Fatalf("servers = %d, want 3 (local, edge, sshbox)", len(listed))
	}
	humanOut, err := captureStdout(t, func() error { return serverListCmd(cfg, nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(humanOut, "sshbox") || !strings.Contains(humanOut, "root@10.1.2.3:2222") {
		t.Fatalf("human list = %s", humanOut)
	}

	database, err := db.Open(context.Background(), db.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	agentServer, err := database.GetServerByName(ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}
	if string(agentServer.AgentTokenHash) != string(node.HashJoinToken(token)) ||
		strings.Contains(string(agentServer.AgentTokenHash), token) {
		t.Fatal("join token hash not stored correctly")
	}
	sshServer, err := database.GetServerByName(ctx, "sshbox")
	if err != nil {
		t.Fatal(err)
	}
	if sshServer.Mode != db.ServerModeSSH || sshServer.Host != "10.1.2.3" || sshServer.SSHPort != 2222 ||
		sshServer.SSHUser != "root" || sshServer.SSHHostFingerprint != "SHA256:test" {
		t.Fatalf("ssh server record = %+v", sshServer)
	}
	if strings.Contains(string(sshServer.SSHKeyEnc), rawKey) {
		t.Fatal("SSH key stored plaintext")
	}
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	decrypted, err := secretManager.OpenInstance(
		secrets.ServerSSHKeyName(sshServer.ID), secrets.ServerSSHKeyKind, sshServer.SSHKeyEnc,
	)
	if err != nil || string(decrypted) != rawKey {
		t.Fatalf("decrypted SSH key = %q err=%v", decrypted, err)
	}

	project, err := database.CreateProject(ctx, "Remote Project", "remote-project", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	project.ServerID = sshServer.ID
	if err := database.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return serverRemoveCmd(cfg, []string{"sshbox"}) })
	if err == nil || !strings.Contains(err.Error(), "assigned projects") || strings.Contains(out, "server removed") {
		t.Fatalf("remove assigned server err=%v out=%q", err, out)
	}
	if _, err := database.GetServer(ctx, sshServer.ID); err != nil {
		t.Fatalf("assigned server was deleted: %v", err)
	}
	project.ServerID = db.ServerModeLocal
	if err := database.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return serverRemoveCmd(cfg, []string{"sshbox"}) })
	if err != nil || !strings.Contains(out, "server removed: sshbox") {
		t.Fatalf("remove unassigned server err=%v out=%q", err, out)
	}
	if _, err := database.GetServer(ctx, sshServer.ID); err == nil {
		t.Fatal("removed server still exists")
	}
	if _, err := captureStdout(t, func() error { return serverRemoveCmd(cfg, []string{"local"}) }); err == nil {
		t.Fatal("local server removal succeeded")
	}
}

func TestAgentCLIRequiresJoinAndControlPlane(t *testing.T) {
	if err := agentCmd(config.Config{}, []string{}); err == nil {
		t.Fatal("agent without join/control flags succeeded")
	}
	if err := agentCmd(config.Config{}, []string{"--join", "token"}); err == nil {
		t.Fatal("agent without control plane succeeded")
	}
}
