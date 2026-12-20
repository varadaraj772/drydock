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

func deployImageCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock deploy-image", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	image := fs.String("image", "", "image reference override")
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
		return errors.New("usage: drydock deploy-image PROJECT [--image IMAGE]")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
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
	registryManager := registry.New(database, secretManager)
	serviceManager := addons.New(database, dockerClient, secretManager, slog.Default())
	notifier := notify.New(database, secretManager, nil, slog.Default())
	notifier.SetRootContext(ctx)
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager, Deployer: deployer,
		Registry: registryManager, Notifier: notifier, Services: serviceManager,
		DataDir: cfg.DataDir, RootCtx: ctx, Logger: slog.Default(),
	})

	project, err := resolveProject(ctx, database, positional[0])
	if err != nil {
		return err
	}
	imageRef := strings.TrimSpace(*image)
	if imageRef == "" {
		imageRef = strings.TrimSpace(project.ImageRef)
	}
	if imageRef == "" {
		return fmt.Errorf("project %s has no image reference; pass --image", project.Slug)
	}
	if project.ImageRef != imageRef || project.SourceType != db.SourceImage {
		project.ImageRef = imageRef
		project.SourceType = db.SourceImage
		if err := database.UpdateProject(ctx, project); err != nil {
			return err
		}
	}
	dep, err := pipe.DeployImage(ctx, project.ID, imageRef, "")
	if err != nil {
		return err
	}
	fmt.Printf("image deployment queued for %s: %s\n", project.Slug, imageRef)
	pipe.Wait()
	notifier.Close()
	caddyClient.CloseIdleConnections()
	stored, err := database.GetDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	if stored.Status != db.DeployActive {
		if stored.Error != "" {
			return fmt.Errorf("deploy-image %s: %s", stored.Status, stored.Error)
		}
		return fmt.Errorf("deploy-image finished in state %s", stored.Status)
	}
	fmt.Printf("image active: %s\n", stored.ImageRef)
	return nil
}

func resolveProject(ctx context.Context, database *db.DB, idOrSlug string) (*db.Project, error) {
	project, err := database.GetProject(ctx, idOrSlug)
	if err == nil {
		return project, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	project, err = database.GetProjectBySlug(ctx, idOrSlug)
	if err != nil {
		return nil, fmt.Errorf("project %q not found", idOrSlug)
	}
	return project, nil
}
