package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func startCLISSHMock(t *testing.T, imagesJSON string) (host string, port int, fingerprint string) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	serverCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	serverCfg.AddHostKey(hostSigner)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(raw, serverCfg)
				if err != nil {
					_ = raw.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChannel := range chans {
					if newChannel.ChannelType() != "direct-streamlocal@openssh.com" {
						_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, channelReqs, err := newChannel.Accept()
					if err != nil {
						continue
					}
					go ssh.DiscardRequests(channelReqs)
					go func() {
						defer channel.Close()
						reader := bufio.NewReader(channel)
						requestLine, err := reader.ReadString('\n')
						if err != nil {
							return
						}
						for {
							line, err := reader.ReadString('\n')
							if err != nil {
								return
							}
							if line == "\r\n" || line == "\n" {
								break
							}
						}
						body := "[]"
						if strings.Contains(requestLine, "/images/json") {
							body = imagesJSON
						}
						_, _ = fmt.Fprintf(channel,
							"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
							len(body), body)
					}()
				}
			}()
		}
	}()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatal(err)
	}
	return host, port, ssh.FingerprintSHA256(hostSigner.PublicKey())
}

func TestPruneCommandServerDryRunScopesProtectedImages(t *testing.T) {
	imagesJSON := `[
		{"Id":"sha256:local-active","RepoTags":[],"RepoDigests":[],"Size":10},
		{"Id":"sha256:local-rollback","RepoTags":[],"RepoDigests":[],"Size":20},
		{"Id":"sha256:remote-active","RepoTags":[],"RepoDigests":[],"Size":30},
		{"Id":"sha256:remote-rollback","RepoTags":[],"RepoDigests":[],"Size":40}
	]`
	host, port, fingerprint := startCLISSHMock(t, imagesJSON)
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
	ctx := context.Background()
	cipher, err := crypto.NewCipher(make([]byte, crypto.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	secretManager := secrets.New(database, cipher)
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(hostPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	clientKey := pem.EncodeToMemory(block)
	serverID := db.NewID("srv")
	sealedKey, err := secretManager.SealInstance(
		secrets.ServerSSHKeyName(serverID), secrets.ServerSSHKeyKind, clientKey,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateServer(ctx, &db.Server{
		ID: serverID, Name: "ssh-remote", Mode: db.ServerModeSSH,
		Host: host, SSHPort: port, SSHUser: "tester", SSHKeyEnc: sealedKey,
		SSHHostFingerprint: fingerprint, Status: db.ServerStatusOnline,
	}); err != nil {
		t.Fatal(err)
	}
	localProject, err := database.CreateProject(ctx, "Local", "local-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetProjectPreviousHealthy(ctx, localProject.ID,
		"local:rollback", "sha256:local-rollback", "old1", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDeployment(ctx, &db.Deployment{
		ProjectID: localProject.ID, Status: db.DeployActive,
		ImageRef: "local:active", ImageID: "sha256:local-active",
	}); err != nil {
		t.Fatal(err)
	}
	remoteProject, err := database.CreateProject(ctx, "Remote", "remote-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	remoteProject.ServerID = serverID
	if err := database.UpdateProject(ctx, remoteProject); err != nil {
		t.Fatal(err)
	}
	if err := database.SetProjectPreviousHealthy(ctx, remoteProject.ID,
		"remote:rollback", "sha256:remote-rollback", "old2", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateDeployment(ctx, &db.Deployment{
		ProjectID: remoteProject.ID, Status: db.DeployActive,
		ImageRef: "remote:active", ImageID: "sha256:remote-active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath}
	out, err := captureStdout(t, func() error {
		return pruneCmd(cfg, []string{"--server", "ssh-remote", "--dry-run"})
	})
	if err != nil {
		t.Fatalf("prune remote dry run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "dangling_images=2") ||
		!strings.Contains(out, "reclaimable_bytes=30") ||
		!strings.Contains(out, "protected_images=2") {
		t.Fatalf("remote scoped prune output = %s", out)
	}
}
