package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// githubTokens issues installation tokens for source fetching.
type githubTokens struct {
	db      *db.DB
	secrets *secrets.Manager
	apiBase string
	http    *http.Client
}

func (g githubTokens) InstallationToken(ctx context.Context, installationID int64) (string, time.Time, error) {
	app, err := g.db.GetGitHubApp(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	pem, err := g.secrets.OpenInstance("github_app_pem", "pem", app.PEMEnc)
	if err != nil {
		return "", time.Time{}, err
	}
	client, err := github.New(app.AppID, pem)
	if err != nil {
		return "", time.Time{}, err
	}
	client.APIBase = g.apiBase
	client.HTTP = g.http
	return client.InstallationToken(ctx, installationID)
}

func selfUpstream(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "127.0.0.1:8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

func localSetupURL(listen, token string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "/setup?token=" + token
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	return scheme + "://" + net.JoinHostPort(host, port) + "/setup?token=" + token
}

func publicSetupURL(publicURL, token string) string {
	if publicURL == "" {
		return ""
	}
	return strings.TrimRight(publicURL, "/") + "/setup?token=" + token
}
