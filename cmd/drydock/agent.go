package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/node"
)

func agentCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock agent", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	join := fs.String("join", "", "one-time or rotated join token")
	control := fs.String("control-plane", "", "control plane URL such as https://drydock.example.com")
	dockerSocket := fs.String("docker-socket", "/var/run/docker.sock", "local Docker Unix socket")
	caddySocket := fs.String("caddy-socket", cfg.CaddySocket, "local Caddy admin Unix socket")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: drydock agent --join <token> --control-plane <url>")
	}
	if *caddySocket == "" {
		*caddySocket = caddy.DefaultSocketPath
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	err := node.RunAgent(ctx, node.AgentOptions{
		JoinToken: *join, ControlPlaneURL: *control,
		DockerSocket: *dockerSocket, CaddySocket: *caddySocket,
		Logger: logger,
	})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	return nil
}
