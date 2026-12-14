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

	"github.com/varadaraj772/drydock/internal/buildinfo"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	diag "github.com/varadaraj772/drydock/internal/doctor"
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
  doctor     Check the host, master key and Caddy socket
  export     Write drydock.toml topology and optional encrypted secrets
  restore    Reconcile drydock.toml into SQLite
  rollback   Redeploy the last healthy image without rebuilding
  deploy-image  Deploy a prebuilt OCI image to a project
  domain     Check DNS, ports, Caddy and TLS for a domain
  import     Preview or apply a Docker Compose file
  mcp        Serve Model Context Protocol tools over stdio
  service    Manage optional database services
  upgrade    Install a newer drydock release
  version    Print build information
  help       Show this help

Export flags:
  --out PATH          TOML destination, or - for stdout
  --with-secrets      Include an encrypted secret bundle
  --bundle PATH       Encrypted bundle destination (required with --with-secrets)

Restore flags:
  --in PATH           TOML source, or - for stdin
  --bundle PATH       Encrypted secret bundle to apply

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
	case "rollback":
		return rollbackCmd(cfg, rest)
	case "deploy-image":
		return deployImageCmd(cfg, rest)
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

func restoreCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock restore", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	in := fs.String("in", cfg.TOMLPath, "TOML source, or - for stdin")
	bundlePath := fs.String("bundle", "", "encrypted secret bundle to apply")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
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
