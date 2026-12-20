package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/compose"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/importplan"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func importCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock import", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	from := fs.String("from", "", "normalized source importer: compose, dokku or coolify")
	dryRun := fs.Bool("dry-run", false, "preview only (default)")
	apply := fs.Bool("apply", false, "create projects, env vars and database services")
	jsonOut := fs.Bool("json", false, "emit the preview or apply summary as JSON")
	domainSuffix := fs.String("domain-suffix", "", "optional DNS suffix for generated project routes")
	serverName := fs.String("server", "local", "target server name or ID for --apply (default local)")
	daemonURL := fs.String("daemon-url", "", "drydockd HTTP API URL for --apply")
	skipExisting := fs.Bool("skip-existing", false, "skip existing or duplicate project slugs during --apply")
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
		return errors.New("usage: drydock import [--from <compose|dokku|coolify>] <path> [--dry-run|--apply] [--server NAME] [--daemon-url URL] [--skip-existing]")
	}
	if *dryRun && *apply {
		return errors.New("--dry-run and --apply are mutually exclusive")
	}
	if source := strings.TrimSpace(*from); source != "" {
		if !*dryRun && !*apply {
			return fmt.Errorf("--from %s requires --dry-run or --apply", source)
		}
		if *apply {
			plan, err := importplan.Load(source, positional[0])
			if err != nil {
				return err
			}
			return runNormalizedImportApply(context.Background(), cfg, plan, importApplyOptions{
				Server: *serverName, DaemonURL: *daemonURL, DomainSuffix: *domainSuffix,
				JSON: *jsonOut, SkipExisting: *skipExisting,
			})
		}
		return runNormalizedImport(source, positional[0], *jsonOut)
	}
	data, err := os.ReadFile(positional[0])
	if err != nil {
		return err
	}
	plan, err := compose.Parse(data)
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(plan.Preview); err != nil {
			return err
		}
	} else {
		printPreview(plan.Preview)
	}
	if !*apply {
		fmt.Fprintln(os.Stderr, "\ndry run: no changes were made. Re-run with --apply to import.")
		return nil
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
	if err := secretManager.Refresh(ctx); err != nil {
		return err
	}
	dockerClient, err := docker.New()
	if err != nil {
		return err
	}
	defer dockerClient.Close()
	serviceManager := addons.New(database, dockerClient, secretManager, slog.Default())
	importer := compose.Importer{
		DB: database, Secrets: secretManager, Services: serviceManager, Logger: slog.Default(),
	}
	result, applyErr := importer.Apply(ctx, plan, *domainSuffix)
	fmt.Printf("\nimported %d projects, %d services and %d environment variables\n",
		len(result.Projects), len(result.Services), result.EnvVars)
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	return applyErr
}

func printPreview(preview compose.Preview) {
	fmt.Printf("Compose preview: %d applications, %d database services\n",
		len(preview.Services), len(preview.Addons))
	for _, app := range preview.Services {
		fmt.Printf("\n  app %s\n", app.Name)
		fmt.Printf("    source: %s\n", app.SourceType)
		if app.Image != "" {
			fmt.Printf("    image: %s\n", app.Image)
		}
		if app.Build {
			fmt.Printf("    build: %s (%s)\n", app.BuildContext, app.Dockerfile)
		}
		if app.ContainerPort > 0 {
			fmt.Printf("    port: %d\n", app.ContainerPort)
		}
		if len(app.Environment) > 0 {
			fmt.Printf("    env keys: %s\n", strings.Join(app.Environment, ", "))
		}
		if len(app.Volumes) > 0 {
			fmt.Printf("    volumes: %s\n", strings.Join(app.Volumes, ", "))
		}
	}
	for _, addon := range preview.Addons {
		fmt.Printf("\n  %s %s\n", addon.Engine, addon.Name)
		fmt.Printf("    image: %s\n", addon.Image)
		if len(addon.Ports) > 0 {
			fmt.Printf("    ports: %d\n", len(addon.Ports))
		}
	}
	for _, warning := range preview.Warnings {
		fmt.Printf("\n  warning: %s\n", warning)
	}
}

func runNormalizedImport(source, path string, jsonOut bool) error {
	plan, err := importplan.Load(source, path)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(plan); err != nil {
			return err
		}
	} else {
		printImportPlan(plan)
		fmt.Fprintln(os.Stderr, "\ndry run: no changes were made.")
	}
	if len(plan.Errors) > 0 {
		return fmt.Errorf("import plan has %d blocking error(s); no changes were made", len(plan.Errors))
	}
	return nil
}

func printImportPlan(plan *importplan.Plan) {
	fmt.Printf("%s import preview (%s): %d services\n", plan.Source, plan.Path, len(plan.Services))
	for _, service := range plan.Services {
		fmt.Printf("\n  service %s\n", service.Name)
		if service.SourceType != "" {
			fmt.Printf("    source: %s\n", service.SourceType)
		}
		if service.Image != "" {
			fmt.Printf("    image: %s\n", service.Image)
		}
		if service.Build {
			fmt.Printf("    build: %s (%s)\n", service.BuildContext, service.Dockerfile)
		}
		if len(service.Domains) > 0 {
			fmt.Printf("    domains: %s\n", strings.Join(service.Domains, ", "))
		}
		if service.ContainerPort > 0 {
			fmt.Printf("    port: %d\n", service.ContainerPort)
		}
		if len(service.EnvKeys) > 0 {
			fmt.Printf("    env keys: %s\n", strings.Join(service.EnvKeys, ", "))
		}
		if len(service.Volumes) > 0 {
			fmt.Printf("    volumes: %s\n", strings.Join(service.Volumes, ", "))
		}
		if len(service.CapAdd) > 0 {
			fmt.Printf("    cap_add: %s\n", strings.Join(service.CapAdd, ", "))
		}
	}
	if len(plan.Errors) > 0 {
		fmt.Println("\n  blockers:")
		for _, item := range plan.Errors {
			fmt.Printf("    error: %s\n", item)
		}
	}
	if len(plan.Warnings) > 0 {
		fmt.Println("\n  warnings:")
		for _, item := range plan.Warnings {
			fmt.Printf("    warning: %s\n", item)
		}
	}
}
