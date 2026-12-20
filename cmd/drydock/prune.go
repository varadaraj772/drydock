package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/auth"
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
	users, err := database.ListUsers(ctx)
	if err != nil {
		return report, err
	}
	var admin *db.User
	for i := range users {
		if users[i].Role == "admin" {
			admin = &users[i]
			break
		}
	}
	if admin == nil {
		return report, fmt.Errorf("agent node %s requires an initialized admin user for daemon API authentication", server.Name)
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return report, fmt.Errorf("generate daemon session: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	tokenHash := auth.TokenHash(token)
	if _, err := database.CreateSession(ctx, admin.ID, tokenHash, time.Now().Add(2*time.Minute)); err != nil {
		return report, fmt.Errorf("create daemon session: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = database.DeleteSession(cleanupCtx, tokenHash)
	}()

	base := daemonAPIURL(cfg, daemonURL)
	payload, err := json.Marshal(struct {
		DryRun            bool   `json:"dry_run"`
		IncludeBuildCache bool   `json:"include_build_cache"`
		Server            string `json:"server"`
	}{DryRun: dryRun, IncludeBuildCache: includeCache, Server: server.ID})
	if err != nil {
		return report, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/system/prune", bytes.NewReader(payload))
	if err != nil {
		return report, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return report, fmt.Errorf("agent node %s is unavailable: cannot reach drydockd at %s: %w (is drydockd running?)",
			server.Name, base, err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return report, fmt.Errorf("read daemon prune response: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &errResp) == nil && strings.TrimSpace(errResp.Error) != "" {
			return report, errors.New(errResp.Error)
		}
		return report, fmt.Errorf("daemon prune API returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, &report); err != nil {
		return report, fmt.Errorf("decode daemon prune report: %w", err)
	}
	return report, nil
}
