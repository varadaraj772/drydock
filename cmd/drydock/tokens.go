package main

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/github"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// cliTokens issues GitHub installation tokens for CLI-driven source deploys.
type cliTokens struct {
	db      *db.DB
	secrets *secrets.Manager
	apiBase string
	http    *http.Client
}

func newCLITokens(database *db.DB, secretManager *secrets.Manager) cliTokens {
	apiBase := os.Getenv("DRYDOCK_GITHUB_API")
	if apiBase == "" {
		apiBase = github.DefaultAPIBase
	}
	return cliTokens{
		db: database, secrets: secretManager, apiBase: apiBase,
		http: &http.Client{Timeout: 25 * time.Second},
	}
}

func (t cliTokens) InstallationToken(ctx context.Context, installationID int64) (string, time.Time, error) {
	app, err := t.db.GetGitHubApp(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	pem, err := t.secrets.OpenInstance("github_app_pem", "pem", app.PEMEnc)
	if err != nil {
		return "", time.Time{}, err
	}
	client, err := github.New(app.AppID, pem)
	if err != nil {
		return "", time.Time{}, err
	}
	client.APIBase = t.apiBase
	client.HTTP = t.http
	return client.InstallationToken(ctx, installationID)
}
