// Command drydock is the operator CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/buildinfo"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"log/slog"

	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	diag "github.com/varadaraj772/drydock/internal/doctor"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/prune"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/state"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "drydock:", err)
		os.Exit(1)
	}
}

const usage = `Drydock CLI

Usage:
  drydock <command> [flags]

Commands:
  serve      Run the drydockd daemon
  doctor     Check host, Docker, Caddy, key and SQLite diagnostics
  export     Write drydock.toml topology and optional encrypted secrets
  restore    Reconcile TOML or restore a SQLite snapshot
  backup     Write, list, prune, upload-test or pull scheduled SQLite snapshots
  prune      Safely prune dangling Docker images and optional build cache
  reload     Reload config and secrets on the active local image
  rollback   Redeploy the last healthy image without rebuilding
  deploy     Deploy an existing project, optionally on another server
  deploy-image  Deploy a prebuilt OCI image to a project
  server     Manage local, SSH and outbound agent nodes
  agent      Run the outbound worker tunnel for agent nodes
  template   List, inspect or deploy embedded one-click app templates
  domain     Check DNS, ports, Caddy and TLS for a domain
  import     Preview or apply Compose, Dokku or Coolify imports
  mcp        Serve Model Context Protocol tools over stdio
  service    Manage optional database services
  upgrade    Install a newer drydock release
  version    Print build information
  help       Show this help

Export flags:
  --out PATH          TOML destination, or - for stdout
  --with-secrets      Include an encrypted secret bundle
  --bundle PATH       Encrypted bundle destination (required with --with-secrets)

Backup commands:
  drydock backup --out PATH              Write an online SQLite snapshot
  drydock backup list                    List scheduled backup files
  drydock backup prune --keep N          Keep the newest N timestamped backup sets
  drydock backup test-s3                 Test the configured S3 bucket connection
  drydock backup pull KEY|latest [--out PATH]  Download a remote backup object

Server commands:
  drydock server add <name> --ssh user@host [--port 22] [--key ~/.ssh/id_ed25519]
  drydock server add <name> --agent
  drydock server list [--json]
  drydock server remove <name>
  drydock agent --join <token> --control-plane <url>
  drydock deploy PROJECT [--server <name>]

Template commands:
  drydock template list [--json]
  drydock template show <id> [--json]
  drydock template deploy <id> --name <project> [--domain <domain>] [--dry-run]

Prune flags:
  --dry-run             Report reclaimable Docker space without deleting anything
  --include-build-cache Also prune unused BuildKit build cache
  --server NAME         Target server name or ID (default local)
  --daemon-url URL      drydockd HTTP API URL for agent nodes

Import flags:
  --from SOURCE         Normalized source: compose, dokku or coolify
  --dry-run             Preview without mutating SQLite, Docker or Caddy
  --apply               Apply validated Compose, Dokku or Coolify projects via daemon API
  --json                Emit the normalized preview or apply summary as JSON
  --server NAME         Target server name or ID for --apply (default local)
  --daemon-url URL      drydockd HTTP API URL for --apply
  --skip-existing       Skip existing or duplicate project slugs during --apply

Restore flags:
  --in PATH           TOML source, or - for stdin
  --bundle PATH       Encrypted secret bundle to apply
  --snapshot PATH     SQLite snapshot to replace the target database

Common flags:
  --db PATH             SQLite database path
  --master-key PATH     AES master key path
  --caddy-socket PATH   Caddy admin Unix socket
`

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	cfg := config.Load()
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(buildinfo.String())
		return nil
	case "serve":
		return serve(rest)
	case "upgrade":
		return upgradeCmd(rest)
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	case "doctor":
		return doctor(cfg, rest)
	case "export":
		return exportCmd(cfg, rest)
	case "restore":
		return restoreCmd(cfg, rest)
	case "backup":
		return backupCmd(cfg, rest)
	case "prune":
		return pruneCmd(cfg, rest)
	case "reload":
		return reloadCmd(cfg, rest)
	case "rollback":
		return rollbackCmd(cfg, rest)
	case "deploy":
		return deployCmd(cfg, rest)
	case "deploy-image":
		return deployImageCmd(cfg, rest)
	case "server":
		return serverCmd(cfg, rest)
	case "agent":
		return agentCmd(cfg, rest)
	case "template":
		return templateCmd(cfg, rest)
	case "domain":
		return domainCmd(cfg, rest)
	case "import":
		return importCmd(cfg, rest)
	case "mcp":
		return mcpCmd(cfg, rest)
	case "service":
		return serviceCmd(cfg, rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		fmt.Print(usage)
		return fmt.Errorf("unknown command")
	}
}

func serve(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	daemon := filepath.Join(filepath.Dir(exe), "drydockd")
	if _, err := os.Stat(daemon); err != nil {
		daemon, err = exec.LookPath("drydockd")
		if err != nil {
			return errors.New("drydockd was not found next to drydock or on PATH")
		}
	}
	argv := append([]string{daemon}, args...)
	return syscall.Exec(daemon, argv, os.Environ())
}

func doctor(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit JSON diagnostics")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	dockerClient, dockerErr := docker.New()
	if dockerErr == nil {
		defer dockerClient.Close()
	}
	caddyClient := caddy.New(cfg.CaddySocket)
	report := diag.Run(context.Background(), diag.Options{
		Config:  cfg,
		Docker:  dockerClient,
		Caddy:   caddyClient,
		Version: buildinfo.String(),
	})
	if dockerErr != nil {
		report.Checks = append(report.Checks, diag.Check{
			ID: "docker.client", Label: "Docker client", Status: diag.StatusFail,
			Critical: true, Message: dockerErr.Error(),
		})
		report.CriticalFailures++
		report.OK = false
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		fmt.Println("Drydock doctor")
		for _, check := range report.Checks {
			fmt.Printf("  %-4s %s: %s\n", strings.ToUpper(check.Status), check.Label, check.Message)
		}
		fmt.Printf("\ncritical failures: %d\n", report.CriticalFailures)
	}
	if report.CriticalFailures > 0 {
		return errors.New("one or more critical checks failed")
	}
	return nil
}

func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".drydock-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Remove(name)
}

func exportCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock export", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", cfg.TOMLPath, "TOML destination, or - for stdout")
	withSecrets := fs.Bool("with-secrets", false, "include an encrypted secret bundle")
	bundlePath := fs.String("bundle", "", "encrypted bundle destination")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *withSecrets && *bundlePath == "" {
		return errors.New("--with-secrets requires --bundle")
	}

	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()

	snapshot, err := state.BuildSnapshot(ctx, database)
	if err != nil {
		return err
	}
	if *out == "-" {
		data, err := state.Encode(snapshot)
		if err != nil {
			return err
		}
		if _, err := os.Stdout.Write(data); err != nil {
			return err
		}
	} else if err := state.WriteFile(*out, snapshot); err != nil {
		return err
	}

	if *withSecrets {
		cipher, err := loadCipher(cfg.MasterKeyPath)
		if err != nil {
			return err
		}
		manager := secrets.New(database, cipher)
		bundle, err := state.ExportBundle(ctx, database, manager)
		if err != nil {
			return err
		}
		sealed, err := state.EncryptBundle(cipher, bundle)
		if err != nil {
			return err
		}
		if err := state.WriteBundleFile(*bundlePath, sealed); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "encrypted secret bundle: %s\n", *bundlePath)
	}
	fmt.Fprintf(os.Stderr, "exported %d projects\n", len(snapshot.Projects))
	return nil
}

func backupCmd(cfg config.Config, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "list":
			return backupListCmd(cfg, args[1:])
		case "prune":
			return backupPruneCmd(cfg, args[1:])
		case "test-s3":
			return backupTestS3Cmd(cfg, args[1:])
		case "pull":
			return backupPullCmd(cfg, args[1:])
		}
	}
	fs := flag.NewFlagSet("drydock backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", filepath.Join(cfg.DataDir, "drydock-backup.db"), "SQLite snapshot destination")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: drydock backup [--out PATH] [--db PATH] (unexpected argument %q; subcommands are list, prune, test-s3 and pull)", fs.Arg(0))
	}
	size, err := db.Backup(context.Background(), cfg.DBPath, *out)
	if err != nil {
		return err
	}
	fmt.Printf("backup: %s (%d bytes)\n", *out, size)
	fmt.Fprintf(os.Stderr, "IMPORTANT: back up the master encryption key separately: %s\n", cfg.MasterKeyPath)
	fmt.Fprintln(os.Stderr, "Environment secrets are encrypted at rest and cannot be restored without that key.")
	return nil
}

func backupListCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock backup list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: drydock backup list (unexpected argument %q)", fs.Arg(0))
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	manager := backup.New(database, nil, cfg, nil)
	snapshots, err := manager.ListSnapshots(ctx)
	if err != nil {
		return err
	}
	if len(snapshots) == 0 {
		fmt.Println("no scheduled backup files")
		return nil
	}
	fmt.Printf("%-20s %-8s %-18s %10s %s\n", "TIMESTAMP", "KIND", "SERVICE", "SIZE", "NAME")
	for _, snapshot := range snapshots {
		fmt.Printf("%-20s %-8s %-18s %10d %s\n",
			snapshot.Timestamp.UTC().Format(time.RFC3339), snapshot.Kind, snapshot.Service,
			snapshot.Size, snapshot.Name)
	}
	return nil
}

func backupPruneCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock backup prune", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	keep := fs.Int("keep", 0, "number of newest backup sets to keep")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: drydock backup prune --keep N (unexpected argument %q)", fs.Arg(0))
	}
	if *keep < 1 {
		return errors.New("--keep must be at least 1")
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	manager := backup.New(database, nil, cfg, nil)
	removed, err := manager.Prune(ctx, *keep)
	if err != nil {
		return err
	}
	fmt.Printf("pruned %d old backup files (kept %d newest sets)\n", removed, *keep)
	return nil
}

func backupTestS3Cmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock backup test-s3", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: drydock backup test-s3 (unexpected argument %q)", fs.Arg(0))
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		return err
	}
	secretManager := secrets.New(database, cipher)
	manager := backup.New(database, nil, cfg, nil)
	manager.SetSecrets(secretManager)
	result, err := manager.TestS3(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("S3 connection OK: endpoint=%s bucket=%s prefix=%s region=%s addressing=%s\n",
		result.Endpoint, result.Bucket, result.Prefix, result.Region, result.Addressing)
	return nil
}

func backupPullCmd(cfg config.Config, args []string) error {
	remote := ""
	outPath := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func(name string) (string, error) {
			if strings.HasPrefix(arg, name+"=") {
				return strings.TrimPrefix(arg, name+"="), nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch {
		case arg == "--help" || arg == "-h":
			return nil
		case arg == "--out" || strings.HasPrefix(arg, "--out="):
			v, err := value("--out")
			if err != nil {
				return err
			}
			outPath = v
		case arg == "--db" || strings.HasPrefix(arg, "--db="):
			v, err := value("--db")
			if err != nil {
				return err
			}
			cfg.DBPath = v
		case arg == "--data-dir" || strings.HasPrefix(arg, "--data-dir="):
			v, err := value("--data-dir")
			if err != nil {
				return err
			}
			cfg.DataDir = v
		case arg == "--master-key" || strings.HasPrefix(arg, "--master-key="):
			v, err := value("--master-key")
			if err != nil {
				return err
			}
			cfg.MasterKeyPath = v
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %s", arg)
		default:
			if remote != "" {
				return errors.New("backup pull accepts one remote key or latest")
			}
			remote = arg
		}
	}
	if remote == "" {
		remote = "latest"
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		return err
	}
	secretManager := secrets.New(database, cipher)
	manager := backup.New(database, nil, cfg, nil)
	manager.SetSecrets(secretManager)
	result, err := manager.Pull(ctx, remote, outPath)
	if err != nil {
		return err
	}
	fmt.Printf("pulled %s to %s (%d bytes)\n", result.Key, result.OutPath, result.Bytes)
	return nil
}

func pruneCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock prune", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dryRun := fs.Bool("dry-run", false, "report reclaimable Docker bytes without deleting anything")
	includeCache := fs.Bool("include-build-cache", false, "also prune unused BuildKit build cache")
	serverName := fs.String("server", db.ServerModeLocal, "target server name or ID")
	daemonURL := fs.String("daemon-url", "", "drydockd HTTP API URL for agent nodes")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("prune does not accept positional arguments")
	}
	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	target := strings.TrimSpace(*serverName)
	var pruneRuntime prune.Runtime
	var dockerClient *docker.Client
	var remoteNodeManager *node.Manager
	pruneServerID := db.ServerModeLocal
	if target == "" || target == db.ServerModeLocal {
		dockerClient, err = docker.New()
		if err != nil {
			return err
		}
		defer dockerClient.Close()
		pruneRuntime = prune.NewDockerRuntime(dockerClient)
	} else {
		serverID, err := resolveServerIDCLI(ctx, database, target)
		if err != nil {
			return err
		}
		server, err := database.GetServer(ctx, serverID)
		if err != nil {
			return err
		}
		if server.Mode == db.ServerModeAgent {
			report, err := pruneAgentViaDaemon(ctx, database, cfg, server, *dryRun, *includeCache, *daemonURL)
			if err != nil {
				return err
			}
			printPruneReport(report, *dryRun)
			return nil
		}
		var secretManager *secrets.Manager
		if server.Mode == db.ServerModeSSH {
			cipher, err := loadCipher(cfg.MasterKeyPath)
			if err != nil {
				return err
			}
			secretManager = secrets.New(database, cipher)
		}
		remoteNodeManager = node.NewManager(node.Options{
			DB: database, Secrets: secretManager, RootCtx: ctx, Logger: logger,
		})
		defer remoteNodeManager.Close()
		nodeClient, err := remoteNodeManager.Get(ctx, serverID)
		if err != nil {
			return err
		}
		remoteDocker, err := docker.NewFromHTTPClient(nodeClient.DockerHTTPClient())
		if err != nil {
			return err
		}
		pruneRuntime = prune.NewDockerRuntime(remoteDocker)
		pruneServerID = serverID
	}
	report, err := prune.Run(ctx, database, pruneRuntime, prune.Options{
		DryRun: *dryRun, IncludeBuildCache: *includeCache, ServerID: pruneServerID, Logger: logger,
	})
	printPruneReport(report, *dryRun)
	return err
}

func restoreCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock restore", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	in := fs.String("in", cfg.TOMLPath, "TOML source, or - for stdin")
	bundlePath := fs.String("bundle", "", "encrypted secret bundle to apply")
	snapshotPath := fs.String("snapshot", "", "SQLite snapshot to replace the target database")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *snapshotPath == "" && fs.NArg() == 1 {
		*snapshotPath = fs.Arg(0)
	}
	if *snapshotPath != "" {
		if err := db.Restore(context.Background(), *snapshotPath, cfg.DBPath); err != nil {
			return fmt.Errorf("restore database snapshot: %w", err)
		}
		fmt.Printf("restored database snapshot %s into %s\n", *snapshotPath, cfg.DBPath)
		fmt.Fprintf(os.Stderr, "IMPORTANT: keep the master encryption key separate: %s\n", cfg.MasterKeyPath)
		return nil
	}

	var (
		data []byte
		err  error
	)
	if *in == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(*in)
	}
	if err != nil {
		return err
	}
	snapshot, err := state.Decode(data)
	if err != nil {
		return err
	}

	ctx := context.Background()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()

	report, err := state.NewRestorer(database).Restore(ctx, snapshot)
	if err != nil {
		return fmt.Errorf("restore topology: %w", err)
	}

	envApplied, secretApplied := 0, 0
	if *bundlePath != "" {
		cipher, err := loadCipher(cfg.MasterKeyPath)
		if err != nil {
			return err
		}
		sealed, err := state.ReadBundleFile(*bundlePath)
		if err != nil {
			return err
		}
		bundle, err := state.DecryptBundle(cipher, sealed)
		if err != nil {
			return fmt.Errorf("decrypt bundle: %w", err)
		}
		manager := secrets.New(database, cipher)
		envApplied, secretApplied, err = state.ApplyBundle(ctx, database, manager, bundle, report.IDMap)
		if err != nil {
			return fmt.Errorf("apply secrets: %w", err)
		}
	}

	mirror := state.NewMirror(database, cfg.TOMLPath)
	if err := mirror.Sync(ctx); err != nil {
		return fmt.Errorf("write state mirror: %w", err)
	}

	fmt.Printf("restored %d projects, %d build configs, %d routes\n", report.Projects, report.Builds, report.Routes)
	if envApplied > 0 || secretApplied > 0 {
		fmt.Printf("applied %d environment variables and %d instance secrets\n", envApplied, secretApplied)
	}
	if report.EnvKeys > 0 && *bundlePath == "" {
		fmt.Fprintf(os.Stderr, "note: %d environment variable keys need --bundle to restore values\n", report.EnvKeys)
	}
	return nil
}

func openDatabase(cfg config.Config) (*db.DB, error) {
	if dir := filepath.Dir(cfg.DBPath); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}
	database, err := db.Open(context.Background(), db.Options{Path: cfg.DBPath})
	if err != nil {
		return nil, err
	}
	return database, nil
}

func loadCipher(path string) (*crypto.Cipher, error) {
	key, err := crypto.LoadKey(path)
	if err != nil {
		return nil, fmt.Errorf("master key: %w", err)
	}
	defer crypto.Zero(key)
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher, nil
}
