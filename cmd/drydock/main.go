// Command drydock is the operator CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/varadaraj772/drydock/internal/buildinfo"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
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
  restore    Reconcile drydock.toml or restore a SQLite snapshot
  backup     Write an online-consistent SQLite snapshot
  upgrade    Install a newer drydock release
  version    Print build information
  help       Show this help

Export flags:
  --out PATH          TOML destination, or - for stdout
  --with-secrets      Include an encrypted secret bundle
  --bundle PATH       Encrypted bundle destination (required with --with-secrets)

Backup flags:
  --out PATH          SQLite snapshot destination
  --db PATH           SQLite database path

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
	// Flags are parsed manually to keep the CLI dependency free and strict.
	for i := 0; i < len(args); i++ {
		flag := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s needs a value", flag)
			}
			i++
			return args[i], nil
		}
		var err error
		switch flag {
		case "--db":
			cfg.DBPath, err = next()
		case "--master-key":
			cfg.MasterKeyPath, err = next()
		case "--caddy-socket":
			cfg.CaddySocket, err = next()
		case "--help", "-h":
			fmt.Print(usage)
			return nil
		default:
			err = fmt.Errorf("unknown flag %q", flag)
		}
		if err != nil {
			return err
		}
	}

	ok := true
	check := func(label string, err error, critical bool) {
		if err != nil {
			mark := "warn"
			if critical {
				mark = "FAIL"
				ok = false
			}
			fmt.Printf("  %-5s %s: %v\n", mark, label, err)
			return
		}
		fmt.Printf("  %-5s %s\n", "ok", label)
	}

	fmt.Println("Drydock doctor")
	fmt.Printf("  %-5s %s\n", "info", buildinfo.String())
	fmt.Printf("  %-5s database %s\n", "info", cfg.DBPath)
	fmt.Printf("  %-5s master key %s\n", "info", cfg.MasterKeyPath)

	// Key checks are non-mutating: doctor never creates production secrets.
	if info, err := os.Stat(cfg.MasterKeyPath); err != nil {
		check("master key", fmt.Errorf("missing (drydockd creates it on first start): %w", err), false)
	} else {
		if info.Mode().Perm()&0o077 != 0 {
			check("master key permissions", crypto.ErrKeyPermissions, true)
		} else if info.Mode().Perm() != 0o600 {
			check("master key permissions", fmt.Errorf("mode %04o, want 0600", info.Mode().Perm()), false)
		} else {
			check("master key permissions", nil, false)
		}
		if _, err := crypto.LoadKey(cfg.MasterKeyPath); err != nil {
			check("master key contents", err, true)
		} else {
			check("master key contents", nil, false)
		}
	}

	if info, err := os.Stat(cfg.DBPath); err != nil {
		check("database file", errors.New("missing (created on first start)"), false)
	} else if !info.Mode().IsRegular() {
		check("database file", fmt.Errorf("%s is not a regular file", cfg.DBPath), true)
	} else {
		check("database file", nil, false)
	}

	if info, err := os.Stat(cfg.CaddySocket); err != nil {
		check("caddy admin socket", fmt.Errorf("missing: %w", err), false)
	} else if info.Mode()&os.ModeSocket == 0 {
		check("caddy admin socket", fmt.Errorf("%s is not a socket", cfg.CaddySocket), true)
	} else {
		if perm := info.Mode().Perm(); perm&0o007 != 0 {
			check("caddy socket permissions", fmt.Errorf("mode %04o permits world access, want 0660", perm), false)
		} else {
			check("caddy socket permissions", nil, false)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := caddy.New(cfg.CaddySocket).Ping(ctx)
		cancel()
		check("caddy admin API", err, false)
	}

	if info, err := os.Stat("/var/run/docker.sock"); err != nil {
		check("docker socket", err, false)
	} else if info.Mode()&os.ModeSocket == 0 {
		check("docker socket", fmt.Errorf("/var/run/docker.sock is not a socket"), true)
	} else {
		check("docker socket", nil, false)
	}

	if dir := filepath.Dir(cfg.DBPath); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			check("data directory writable", err, true)
		} else if err := probeWritable(dir); err != nil {
			check("data directory writable", err, true)
		} else {
			check("data directory writable", nil, false)
		}
	}

	if !ok {
		return fmt.Errorf("one or more critical checks failed")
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
	size, err := db.Backup(context.Background(), cfg.DBPath, *out)
	if err != nil {
		return err
	}
	fmt.Printf("backup: %s (%d bytes)\n", *out, size)
	fmt.Fprintf(os.Stderr, "IMPORTANT: back up the master encryption key separately: %s\n", cfg.MasterKeyPath)
	fmt.Fprintln(os.Stderr, "Environment secrets are encrypted at rest and cannot be restored without that key.")
	return nil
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
