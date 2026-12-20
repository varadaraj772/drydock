package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func resolveServerIDCLI(ctx context.Context, database *db.DB, input string) (string, error) {
	value := strings.TrimSpace(input)
	if value == "" || value == db.ServerModeLocal {
		return db.ServerModeLocal, nil
	}
	server, err := database.GetServer(ctx, value)
	if errors.Is(err, db.ErrNotFound) {
		server, err = database.GetServerByName(ctx, value)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", fmt.Errorf("server %q not found", value)
		}
		return "", err
	}
	return server.ID, nil
}

func deployCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock deploy", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	serverName := fs.String("server", db.ServerModeLocal, "target server name or ID (default local)")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	fs.StringVar(&cfg.RailpackBin, "railpack", cfg.RailpackBin, "railpack binary")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock deploy PROJECT [--server NAME]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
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
	project, err := resolveProject(ctx, database, positional[0])
	if err != nil {
		return err
	}
	serverID, err := resolveServerIDCLI(ctx, database, *serverName)
	if err != nil {
		return err
	}
	if project.ServerID != serverID {
		project.ServerID = serverID
		if err := database.UpdateProject(ctx, project); err != nil {
			return err
		}
	}
	dockerClient, err := docker.New()
	if err != nil {
		return err
	}
	defer dockerClient.Close()
	caddyClient := caddy.New(cfg.CaddySocket)
	nodeManager, resolver, _ := newNodeStack(ctx, database, secretManager, dockerClient, caddyClient, slog.Default())
	defer nodeManager.Close()
	deployer := deploy.New(database, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{RootCtx: ctx})
	deployer.Nodes = resolver
	serviceManager := addons.New(database, dockerClient, secretManager, slog.Default())
	notifier := notify.New(database, secretManager, nil, slog.Default())
	notifier.SetRootContext(ctx)
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager,
		Builder: builder.New(builder.Options{
			RailpackBin: cfg.RailpackBin, BuildkitHost: os.Getenv("BUILDKIT_HOST"),
			ManageBuildKit: true, BuildMemoryBytes: cfg.BuildMemoryMB << 20, Logger: slog.Default(),
		}),
		Deployer: deployer, Services: serviceManager,
		Tokens:   newCLITokens(database, secretManager),
		Registry: registry.New(database, secretManager), Notifier: notifier,
		DataDir: cfg.DataDir, RootCtx: ctx, Logger: slog.Default(),
	})
	var dep *db.Deployment
	switch {
	case project.SourceType == db.SourceImage:
		dep, err = pipe.DeployProjectImage(ctx, project.ID)
	default:
		dep, err = pipe.BuildAndDeploy(ctx, project.ID, "")
	}
	if err != nil {
		if errors.Is(err, pipeline.ErrRemoteBuild) {
			return errors.New("remote build project: generate the CI workflow and let GitHub Actions notify Drydock")
		}
		if errors.Is(err, pipeline.ErrImageProject) {
			return errors.New("project deploys a prebuilt image; use drydock deploy-image or switch source type")
		}
		notifier.Close()
		caddyClient.CloseIdleConnections()
		return err
	}
	fmt.Printf("deployment queued for %s on server %s: %s\n", project.Slug, serverID, dep.ImageRef)
	pipe.Wait()
	notifier.Close()
	caddyClient.CloseIdleConnections()
	_ = nodeManager.Close()
	stored, err := database.GetDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	if stored.Status != db.DeployActive {
		if stored.Error != "" {
			return fmt.Errorf("deploy %s: %s", stored.Status, stored.Error)
		}
		return fmt.Errorf("deploy finished in state %s", stored.Status)
	}
	fmt.Printf("deployment active: %s\n", stored.ImageRef)
	return nil
}
