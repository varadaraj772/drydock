// Command drydockd is the Drydock daemon: API, deployment engine and Caddy
// control plane in one static binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/api"
	"github.com/varadaraj772/drydock/internal/backup"
	"github.com/varadaraj772/drydock/internal/builder"
	"github.com/varadaraj772/drydock/internal/buildinfo"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/gc"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/metrics"
	"github.com/varadaraj772/drydock/internal/node"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/state"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "drydockd:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()

	fs := flag.NewFlagSet("drydockd", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		listen      = fs.String("listen", cfg.ListenAddr, "HTTP listen address")
		dbPath      = fs.String("db", cfg.DBPath, "SQLite database path")
		keyPath     = fs.String("master-key", cfg.MasterKeyPath, "AES master key path")
		socket      = fs.String("caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
		dataDir     = fs.String("data-dir", cfg.DataDir, "data directory")
		tomlPath    = fs.String("toml", cfg.TOMLPath, "declarative state mirror path")
		setupToken  = fs.String("setup-token", cfg.SetupToken, "one-time setup token")
		setupTokenF = fs.String("setup-token-file", cfg.SetupTokenFile, "setup token file")
		publicURL   = fs.String("public-url", cfg.PublicURL, "public panel URL")
		railpackBin = fs.String("railpack", cfg.RailpackBin, "railpack binary")
		healthWait  = fs.Duration("health-timeout", deploy.DefaultHealthTimeout, "candidate readiness timeout")
		healthPoll  = fs.Duration("health-interval", deploy.DefaultHealthInterval, "candidate readiness poll interval")
		stability   = fs.Duration("stability-window", deploy.DefaultStabilityWindow, "post-switch stability window")
		logLevel    = fs.String("log-level", "info", "log level")
		showVersion = fs.Bool("version", false, "print version and exit")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(buildinfo.String())
		return nil
	}

	level := slog.LevelInfo
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		return fmt.Errorf("invalid log level %q: %w", *logLevel, err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	cfg.ListenAddr = *listen
	cfg.DBPath = *dbPath
	cfg.MasterKeyPath = *keyPath
	cfg.CaddySocket = *socket
	cfg.DataDir = *dataDir
	cfg.TOMLPath = *tomlPath
	cfg.SetupToken = *setupToken
	cfg.SetupTokenFile = *setupTokenF
	cfg.PublicURL = *publicURL
	cfg.RailpackBin = *railpackBin
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, db.Options{Path: cfg.DBPath})
	if err != nil {
		return err
	}
	defer database.Close()
	_ = database.DeleteExpiredSessions(ctx)
	go func() {
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := database.DeleteExpiredSessions(ctx); err != nil {
					logger.Warn("session cleanup failed", "err", err)
				}
			}
		}
	}()
	logger.Info("database ready", "path", database.Path(),
		"ofd_locking", database.Tuning().OFDLocking, "fdatasync", database.Tuning().Fdatasync)

	key, err := crypto.LoadOrCreateKey(cfg.MasterKeyPath)
	if err != nil {
		return fmt.Errorf("master key: %w", err)
	}
	defer crypto.Zero(key)
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		return err
	}
	manager := secrets.New(database, cipher)
	if err := manager.Refresh(ctx); err != nil {
		return fmt.Errorf("load secrets: %w", err)
	}
	logger.Info("secrets ready", "key_fingerprint", crypto.Fingerprint(key))

	mirror := state.NewMirror(database, cfg.TOMLPath)
	mirror.Logger = logger
	if err := mirror.Sync(ctx); err != nil {
		logger.Warn("initial state mirror failed", "path", cfg.TOMLPath, "err", err)
	}
	database.OnMutate(mirror.OnMutate)

	caddyClient := caddy.New(cfg.CaddySocket)
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	if err := caddyClient.Ping(pingCtx); err != nil {
		logger.Warn("caddy admin API is not reachable", "socket", cfg.CaddySocket, "err", err)
	} else {
		logger.Info("caddy admin API ready", "socket", cfg.CaddySocket)
	}
	cancel()

	dockerClient, err := docker.New()
	if err != nil {
		return fmt.Errorf("docker client: %w", err)
	}
	defer dockerClient.Close()
	dockerCtx, dockerCancel := context.WithTimeout(ctx, 3*time.Second)
	if err := dockerClient.Ping(dockerCtx); err != nil {
		logger.Warn("docker daemon is not reachable", "err", err)
	} else {
		logger.Info("docker daemon ready")
	}
	dockerCancel()

	localNode := node.NewLocalNode(db.ServerModeLocal, db.ServerModeLocal, dockerClient, caddyClient)
	nodeManager := node.NewManager(node.Options{DB: database, Secrets: manager, RootCtx: ctx, Logger: logger})
	nodeManager.Register(db.ServerModeLocal, localNode)
	defer nodeManager.Close()
	nodeResolver := node.NewResolver(nodeManager, localNode)

	collector := gc.New(database, dockerClient, gc.Options{DataPath: cfg.DataDir, Retain: 3, Logger: logger})
	serviceManager := addons.New(database, dockerClient, manager, logger)
	backupManager := backup.New(database, serviceManager, cfg, logger)
	backupManager.SetSecrets(manager)
	if _, err := backupManager.EnsureConfig(ctx); err != nil {
		return fmt.Errorf("backup config: %w", err)
	}
	metricsManager := metrics.New(database, dockerClient, logger)
	metricsManager.Nodes = nodeResolver
	if cfg.MetricsInterval > 0 {
		metricsManager.Interval = cfg.MetricsInterval
	}
	registryManager := registry.New(database, manager)
	notifier := notify.New(database, manager, nil, logger)
	notifier.SetRootContext(ctx)
	backupManager.Notifier = notifier
	deployer := deploy.New(database, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{
		HealthTimeout:   *healthWait,
		HealthInterval:  *healthPoll,
		StabilityWindow: *stability,
		RootCtx:         ctx,
	})
	deployer.Nodes = nodeResolver
	deployer.Pruner = gc.DeployPruner{Collector: collector}

	githubAPI := os.Getenv("DRYDOCK_GITHUB_API")
	if githubAPI == "" {
		githubAPI = github.DefaultAPIBase
	}
	pipe := pipeline.New(pipeline.Options{
		DB:            database,
		Secrets:       manager,
		Builder:       builder.New(builder.Options{RailpackBin: cfg.RailpackBin, BuildkitHost: os.Getenv("BUILDKIT_HOST"), ManageBuildKit: true, BuildMemoryBytes: cfg.BuildMemoryMB << 20, Logger: logger}),
		Deployer:      deployer,
		Tokens:        githubTokens{db: database, secrets: manager, apiBase: githubAPI, http: &http.Client{Timeout: 25 * time.Second}},
		Services:      serviceManager,
		Registry:      registryManager,
		Notifier:      notifier,
		DataDir:       cfg.DataDir,
		Logger:        logger,
		RootCtx:       ctx,
		VolumeRemover: dockerClient,
		RouteDeleter:  caddyClient,
	})
	deployer.Report = pipe.ReportStatus

	apiServer, err := api.New(api.Options{
		DB:             database,
		Secrets:        manager,
		Caddy:          caddyClient,
		Docker:         dockerClient,
		Pipeline:       pipe,
		Services:       serviceManager,
		Registries:     registryManager,
		Notifier:       notifier,
		Backups:        backupManager,
		GC:             collector,
		Nodes:          nodeManager,
		Version:        buildinfo.Version,
		Logger:         logger,
		SetupToken:     cfg.SetupToken,
		SetupTokenFile: cfg.SetupTokenFile,
		SelfUpstream:   selfUpstream(cfg.ListenAddr),
		PublicURL:      cfg.PublicURL,
		TOMLPath:       cfg.TOMLPath,
		GitHubAPIBase:  githubAPI,
		GitHubWebBase:  os.Getenv("DRYDOCK_GITHUB_WEB"),
		Config:         cfg,
	})
	if err != nil {
		return err
	}
	backupManager.Start(ctx)
	metricsManager.Start(ctx)
	if token := apiServer.SetupToken(); token != "" {
		url := publicSetupURL(cfg.PublicURL, token)
		if url == "" {
			url = localSetupURL(cfg.ListenAddr, token)
		}
		logger.Warn("setup required", "url", url, "token_file", cfg.SetupTokenFile)
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("drydockd listening", "addr", cfg.ListenAddr, "version", buildinfo.Version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down")
	case err := <-errCh:
		if err != nil {
			return err
		}
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("server shutdown", "err", err)
	}
	done := make(chan struct{})
	go func() { pipe.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		logger.Warn("background jobs did not stop in time")
	}
	backupManager.Wait()
	metricsManager.Wait()
	notifier.Close()
	_ = nodeManager.Close()
	caddyClient.CloseIdleConnections()
	return nil
}
