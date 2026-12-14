package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/buildinfo"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/mcp"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func mcpCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	fs.StringVar(&cfg.RailpackBin, "railpack", cfg.RailpackBin, "railpack binary")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	slog.SetDefault(logger)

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
	caddyClient := caddy.New(cfg.CaddySocket)
	serviceManager := addons.New(database, dockerClient, secretManager, logger)
	registryManager := registry.New(database, secretManager)
	notifier := notify.New(database, secretManager, nil, logger)
	notifier.SetRootContext(ctx)
	deployer := deploy.New(database, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{RootCtx: ctx})
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager,
		Builder: builder.New(builder.Options{
			RailpackBin: cfg.RailpackBin, BuildkitHost: os.Getenv("BUILDKIT_HOST"),
			ManageBuildKit: true, BuildMemoryBytes: cfg.BuildMemoryMB << 20, Logger: logger,
		}),
		Deployer: deployer, Services: serviceManager, Registry: registryManager,
		Tokens: newCLITokens(database, secretManager), Notifier: notifier,
		DataDir: cfg.DataDir, Logger: logger, RootCtx: ctx,
	})
	server := mcp.New(mcp.Deps{
		DB: database, Docker: dockerClient, Caddy: caddyClient,
		Services: serviceManager, Pipeline: pipe, Secrets: secretManager,
		Config: cfg, Version: buildinfo.Version, Logger: logger,
	})
	if err := server.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		notifier.Close()
		caddyClient.CloseIdleConnections()
		return fmt.Errorf("mcp: %w", err)
	}
	notifier.Close()
	caddyClient.CloseIdleConnections()
	return nil
}
