package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

const serverUsage = `Server commands:
  drydock server add <name> --ssh user@host [--port 22] [--key ~/.ssh/id_ed25519]
  drydock server add <name> --agent
  drydock server list [--json]
  drydock server remove <name>
`

func serverCmd(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(serverUsage)
		return nil
	}
	switch args[0] {
	case "add":
		return serverAddCmd(cfg, args[1:])
	case "list":
		return serverListCmd(cfg, args[1:])
	case "remove":
		return serverRemoveCmd(cfg, args[1:])
	default:
		return fmt.Errorf("unknown server command %q", args[0])
	}
}

type cliServerDTO struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	Mode                 string     `json:"mode"`
	Host                 string     `json:"host,omitempty"`
	SSHPort              int        `json:"ssh_port,omitempty"`
	SSHUser              string     `json:"ssh_user,omitempty"`
	Status               string     `json:"status"`
	LastSeenAt           *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	SSHKeyConfigured     bool       `json:"ssh_key_configured"`
	AgentTokenConfigured bool       `json:"agent_token_configured"`
}

func cliServerDTOFrom(server *db.Server) cliServerDTO {
	dto := cliServerDTO{
		ID: server.ID, Name: server.Name, Mode: server.Mode,
		Host: server.Host, SSHPort: server.SSHPort, SSHUser: server.SSHUser,
		Status: server.Status, CreatedAt: server.CreatedAt,
		SSHKeyConfigured: len(server.SSHKeyEnc) > 0, AgentTokenConfigured: len(server.AgentTokenHash) > 0,
	}
	if !server.LastSeenAt.IsZero() {
		t := server.LastSeenAt
		dto.LastSeenAt = &t
	}
	return dto
}

func serverAddCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock server add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	sshTarget := fs.String("ssh", "", "SSH user@host target")
	port := fs.Int("port", 22, "SSH port")
	keyPath := fs.String("key", "~/.ssh/id_ed25519", "SSH private key path")
	knownHosts := fs.String("known-hosts", "~/.ssh/known_hosts", "known_hosts path for host key verification")
	fingerprint := fs.String("fingerprint", "", "explicit SHA256 host key fingerprint")
	agentMode := fs.Bool("agent", false, "register an outbound agent node")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock server add <name> (--ssh user@host | --agent)")
	}
	name := strings.TrimSpace(positional[0])
	if name == "" || name == db.ServerModeLocal {
		return errors.New("server name is required and cannot be local")
	}
	if (*sshTarget == "") == !*agentMode {
		return errors.New("specify exactly one of --ssh user@host or --agent")
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	server := &db.Server{
		ID: db.NewID("srv"), Name: name, SSHPort: *port,
		Status: db.ServerStatusPending,
	}
	if *agentMode {
		server.Mode = db.ServerModeAgent
		token, hash, err := node.GenerateJoinToken()
		if err != nil {
			return err
		}
		server.AgentTokenHash = hash
		if err := database.CreateServer(ctx, server); err != nil {
			return err
		}
		command := fmt.Sprintf("drydock agent --join %s --control-plane %s",
			token, defaultControlPlaneURL(cfg))
		fmt.Printf("server added: %s (%s, agent)\n", server.Name, server.ID)
		fmt.Printf("join token (shown once; rotates on server re-add): %s\n", token)
		fmt.Printf("run on worker: %s\n", command)
		return nil
	}
	user, host, ok := splitSSHTarget(*sshTarget)
	if !ok {
		return errors.New("--ssh must use user@host")
	}
	if *port <= 0 || *port > 65535 {
		return errors.New("--port must be between 1 and 65535")
	}
	expandedKey := expandHome(*keyPath)
	keyBytes, err := os.ReadFile(expandedKey)
	if err != nil {
		return fmt.Errorf("read ssh key %s: %w", expandedKey, err)
	}
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		return err
	}
	secretManager := secrets.New(database, cipher)
	sealed, err := secretManager.SealInstance(
		secrets.ServerSSHKeyName(server.ID), secrets.ServerSSHKeyKind, keyBytes,
	)
	crypto.Zero(keyBytes)
	if err != nil {
		return err
	}
	server.Mode = db.ServerModeSSH
	server.Host = host
	server.SSHPort = *port
	server.SSHUser = user
	server.SSHKeyEnc = sealed
	server.SSHKnownHosts = expandHome(*knownHosts)
	server.SSHHostFingerprint = strings.TrimSpace(*fingerprint)
	if err := database.CreateServer(ctx, server); err != nil {
		return err
	}
	if err := secretManager.Refresh(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "warning: refresh redaction index: %v\n", err)
	}
	fmt.Printf("server added: %s (%s, ssh %s@%s:%d)\n", server.Name, server.ID, server.SSHUser, server.Host, server.SSHPort)
	return nil
}

func splitSSHTarget(target string) (string, string, bool) {
	value := strings.TrimSpace(target)
	user, host, ok := strings.Cut(value, "@")
	if !ok || strings.TrimSpace(user) == "" || strings.TrimSpace(host) == "" {
		return "", "", false
	}
	return strings.TrimSpace(user), strings.TrimSpace(host), true
}

func expandHome(path string) string {
	value := strings.TrimSpace(path)
	if value == "~" || strings.HasPrefix(value, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if value == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(value, "~/"))
		}
	}
	return value
}

func serverListCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock server list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit servers as JSON")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 0 {
		return errors.New("usage: drydock server list [--json]")
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	servers, err := database.ListServers(ctx)
	if err != nil {
		return err
	}
	out := make([]cliServerDTO, 0, len(servers))
	for i := range servers {
		out = append(out, cliServerDTOFrom(&servers[i]))
	}
	if *jsonOut {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(out)
	}
	fmt.Printf("%-16s %-8s %-24s %-10s %s\n", "NAME", "MODE", "HOST", "STATUS", "LAST SEEN")
	for _, server := range out {
		host := server.Host
		if server.Mode == db.ServerModeSSH && server.SSHUser != "" {
			host = fmt.Sprintf("%s@%s:%d", server.SSHUser, server.Host, server.SSHPort)
		}
		if host == "" {
			host = "-"
		}
		lastSeen := "-"
		if server.LastSeenAt != nil {
			lastSeen = server.LastSeenAt.UTC().Format(time.RFC3339)
		}
		fmt.Printf("%-16s %-8s %-24s %-10s %s\n", server.Name, server.Mode, host, server.Status, lastSeen)
	}
	return nil
}

func serverRemoveCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock server remove", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock server remove <name>")
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	server, err := database.GetServer(ctx, positional[0])
	if errors.Is(err, db.ErrNotFound) {
		server, err = database.GetServerByName(ctx, positional[0])
	}
	if err != nil {
		return err
	}
	return removeServerRecord(ctx, database, server, nil)
}

func removeServerRecord(ctx context.Context, database *db.DB, server *db.Server, nodes *node.Manager) error {
	if server.ID == db.ServerModeLocal || server.Mode == db.ServerModeLocal {
		return errors.New("default local server cannot be removed")
	}
	count, err := database.CountProjectsByServer(ctx, server.ID)
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("server %s still has %d assigned projects; reassign or delete them before removal", server.Name, count)
	}
	if nodes != nil {
		if err := nodes.Remove(server.ID); err != nil {
			return err
		}
	}
	if err := database.DeleteServer(ctx, server.ID); err != nil {
		return err
	}
	fmt.Printf("server removed: %s (%s)\n", server.Name, server.ID)
	return nil
}
