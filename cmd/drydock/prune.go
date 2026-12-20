package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/prune"
)

func printPruneReport(report prune.Report, dryRun bool) {
	if dryRun {
		fmt.Printf("prune dry run: dangling_images=%d reclaimable_bytes=%d protected_images=%d (no changes made)\n",
			report.DanglingImages, report.ReclaimableBytes, report.ProtectedImages)
		return
	}
	fmt.Printf("prune complete: images_removed=%d reclaimed_bytes=%d protected_images=%d\n",
		report.ImagesRemoved, report.ReclaimedBytes, report.ProtectedImages)
}

func daemonAPIURL(cfg config.Config, override string) string {
	raw := strings.TrimSpace(override)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("DRYDOCK_DAEMON_URL"))
	}
	if raw != "" {
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		return strings.TrimRight(raw, "/")
	}
	listen := strings.TrimSpace(cfg.ListenAddr)
	if listen == "" {
		listen = ":8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://127.0.0.1:8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func pruneAgentViaDaemon(ctx context.Context, database *db.DB, cfg config.Config, server *db.Server,
	dryRun, includeCache bool, daemonURL string,
) (prune.Report, error) {
	var report prune.Report
	session, err := newEphemeralAdminSession(ctx, database, cfg, daemonURL)
	if err != nil {
		if errors.Is(err, errNoDaemonAdmin) {
			return report, fmt.Errorf("agent node %s requires an initialized admin user for daemon API authentication", server.Name)
		}
		return report, err
	}
	defer session.Close()

	payload := struct {
		DryRun            bool   `json:"dry_run"`
		IncludeBuildCache bool   `json:"include_build_cache"`
		Server            string `json:"server"`
	}{DryRun: dryRun, IncludeBuildCache: includeCache, Server: server.ID}
	body, status, err := session.Do(ctx, http.MethodPost, "/api/system/prune", payload)
	if err != nil {
		return report, fmt.Errorf("agent node %s is unavailable: cannot reach drydockd at %s: %w (is drydockd running?)",
			server.Name, session.baseURL, err)
	}
	if status != http.StatusOK {
		return report, daemonResponseError(body, status, "prune")
	}
	if err := json.Unmarshal(body, &report); err != nil {
		return report, fmt.Errorf("decode daemon prune report: %w", err)
	}
	return report, nil
}
