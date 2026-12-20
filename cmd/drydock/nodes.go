package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func newNodeStack(ctx context.Context, database *db.DB, secretManager *secrets.Manager,
	dockerClient *docker.Client, caddyClient *caddy.Client, logger *slog.Logger,
) (*node.Manager, *node.Resolver, *node.LocalNode) {
	if logger == nil {
		logger = slog.Default()
	}
	local := node.NewLocalNode(db.ServerModeLocal, db.ServerModeLocal, dockerClient, caddyClient)
	manager := node.NewManager(node.Options{
		DB: database, Secrets: secretManager, RootCtx: ctx, Logger: logger,
	})
	manager.Register(db.ServerModeLocal, local)
	return manager, node.NewResolver(manager, local), local
}

func defaultControlPlaneURL(cfg config.Config) string {
	if value := strings.TrimSpace(cfg.PublicURL); value != "" {
		return strings.TrimRight(value, "/")
	}
	listen := strings.TrimSpace(cfg.ListenAddr)
	if listen == "" {
		listen = ":8080"
	}
	if strings.HasPrefix(listen, ":") {
		listen = "127.0.0.1" + listen
	}
	return "http://" + strings.TrimRight(listen, "/")
}
