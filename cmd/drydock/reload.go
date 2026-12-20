package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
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

func reloadCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock reload", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock reload PROJECT")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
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
	dockerClient, err := docker.New()
	if err != nil {
		return err
	}
	defer dockerClient.Close()
	caddyClient := caddy.New(cfg.CaddySocket)
	nodeManager, nodeResolver, _ := newNodeStack(ctx, database, secretManager, dockerClient, caddyClient, slog.Default())
	defer nodeManager.Close()
	deployer := deploy.New(database, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{RootCtx: ctx})
	deployer.Nodes = nodeResolver
	notifier := notify.New(database, secretManager, nil, slog.Default())
	notifier.SetRootContext(ctx)
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager, Deployer: deployer,
		Services: addons.New(database, dockerClient, secretManager, slog.Default()),
		Registry: registry.New(database, secretManager),
		Notifier: notifier,
		DataDir:  cfg.DataDir, RootCtx: ctx, Logger: slog.Default(),
	})

	project, err := resolveProject(ctx, database, positional[0])
	if err != nil {
		return err
	}
	dep, err := pipe.ReloadProject(ctx, project.ID)
	if err != nil {
		if errors.Is(err, pipeline.ErrNoLocalImage) {
			return fmt.Errorf("project %s has no active or checkpointed local image; deploy it once before reloading", project.Slug)
		}
		return err
	}
	fmt.Printf("config reload queued for %s: %s\n", project.Slug, dep.ImageRef)
	pipe.Wait()
	notifier.Close()
	caddyClient.CloseIdleConnections()
	stored, err := database.GetDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	if stored.Status != db.DeployActive {
		if stored.Error != "" {
			return fmt.Errorf("reload %s: %s", stored.Status, stored.Error)
		}
		return fmt.Errorf("reload finished in state %s", stored.Status)
	}
	fmt.Printf("config reload active: %s\n", stored.ImageRef)
	return nil
}
