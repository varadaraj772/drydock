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
	"net/http"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/auth"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
)

var errNoDaemonAdmin = errors.New("daemon API authentication requires an initialized admin user")

// ephemeralAdminSession creates a short-lived session directly in SQLite so a
// CLI command can authenticate against the running daemon HTTP API. Close
// always removes the session, and must be deferred immediately after success.
type ephemeralAdminSession struct {
	database  *db.DB
	token     string
	tokenHash []byte
	baseURL   string
	client    *http.Client
}

func newEphemeralAdminSession(ctx context.Context, database *db.DB, cfg config.Config, daemonURL string) (*ephemeralAdminSession, error) {
	if database == nil {
		return nil, errors.New("daemon session requires a database")
	}
	users, err := database.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	var admin *db.User
	for i := range users {
		if users[i].Role == "admin" {
			admin = &users[i]
			break
		}
	}
	if admin == nil {
		return nil, errNoDaemonAdmin
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("generate daemon session: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	tokenHash := auth.TokenHash(token)
	if _, err := database.CreateSession(ctx, admin.ID, tokenHash, time.Now().Add(2*time.Minute)); err != nil {
		return nil, fmt.Errorf("create daemon session: %w", err)
	}
	return &ephemeralAdminSession{
		database:  database,
		token:     token,
		tokenHash: tokenHash,
		baseURL:   daemonAPIURL(cfg, daemonURL),
		client:    &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

func (s *ephemeralAdminSession) Close() {
	if s == nil || s.database == nil || len(s.tokenHash) == 0 {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.database.DeleteSession(cleanupCtx, s.tokenHash)
}

func (s *ephemeralAdminSession) Do(ctx context.Context, method, path string, payload any) ([]byte, int, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, body)
	if err != nil {
		return nil, 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: s.token})
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, resp.StatusCode, fmt.Errorf("read daemon response: %w", readErr)
	}
	return data, resp.StatusCode, nil
}

func daemonResponseError(data []byte, status int, action string) error {
	var errResp struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &errResp) == nil && strings.TrimSpace(errResp.Error) != "" {
		return errors.New(errResp.Error)
	}
	return fmt.Errorf("daemon %s API returned %s: %s", action, http.StatusText(status), strings.TrimSpace(string(data)))
}
