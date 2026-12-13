// Package github implements the GitHub App manifest flow, App JWTs,
// installation tokens, repository browsing and webhook HMAC verification.
package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// APIVersion is sent on every GitHub API request.
const APIVersion = "2026-03-10"

// DefaultAPIBase is the public GitHub API.
const DefaultAPIBase = "https://api.github.com"

// ManifestApp is the response from the manifest conversion endpoint.
type ManifestApp struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	WebhookSecret string `json:"webhook_secret"`
	PEM           string `json:"pem"`
	HTMLURL       string `json:"html_url"`
}

// Installation is one GitHub App installation.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

// Repo is a repository accessible to an installation.
type Repo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	Owner         string `json:"-"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
	CloneURL      string `json:"clone_url"`
}

// Branch is a repository branch.
type Branch struct {
	Name string `json:"name"`
}

// Client talks to the GitHub REST API with an App private key.
type Client struct {
	HTTP      *http.Client
	APIBase   string
	AppID     int64
	Key       *rsa.PrivateKey
	UserAgent string
}

// New builds an App client from the PEM returned by GitHub.
func New(appID int64, pemBytes []byte) (*Client, error) {
	key, err := parsePrivateKey(pemBytes)
	if err != nil {
		return nil, err
	}
	return &Client{
		HTTP:      &http.Client{Timeout: 20 * time.Second},
		APIBase:   DefaultAPIBase,
		AppID:     appID,
		Key:       key,
		UserAgent: "drydock/1",
	}, nil
}

// ParsePrivateKey exposes PEM validation to the API layer.
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	return parsePrivateKey(pemBytes)
}

func parsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github: private key is not PEM")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github: parse private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: private key is not RSA")
	}
	return key, nil
}

// JWT returns a nine minute App JWT.
func (c *Client) JWT() (string, error) {
	if c.Key == nil {
		return "", errors.New("github: app private key is missing")
	}
	now := time.Now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims := map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": c.AppID,
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := header + "." + payload
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("github: sign jwt: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// ListInstallations lists installations for the App.
func (c *Client) ListInstallations(ctx context.Context) ([]Installation, error) {
	token, err := c.JWT()
	if err != nil {
		return nil, err
	}
	var out []Installation
	page := 1
	for {
		var pageItems []Installation
		path := "/app/installations?per_page=100&page=" + strconv.Itoa(page)
		if err := c.do(ctx, http.MethodGet, path, token, nil, &pageItems); err != nil {
			return nil, err
		}
		out = append(out, pageItems...)
		if len(pageItems) < 100 {
			break
		}
		page++
	}
	return out, nil
}

// InstallationToken exchanges the App JWT for an installation token.
func (c *Client) InstallationToken(ctx context.Context, installationID int64) (string, time.Time, error) {
	token, err := c.JWT()
	if err != nil {
		return "", time.Time{}, err
	}
	var resp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	if err := c.do(ctx, http.MethodPost, path, token, map[string]any{}, &resp); err != nil {
		return "", time.Time{}, err
	}
	return resp.Token, resp.ExpiresAt, nil
}

// ListRepositories lists repositories visible to an installation token.
func (c *Client) ListRepositories(ctx context.Context, token string) ([]Repo, error) {
	var out []Repo
	page := 1
	for {
		var resp struct {
			TotalCount   int    `json:"total_count"`
			Repositories []Repo `json:"repositories"`
		}
		path := "/installation/repositories?per_page=100&page=" + strconv.Itoa(page)
		if err := c.do(ctx, http.MethodGet, path, token, nil, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Repositories...)
		if len(resp.Repositories) < 100 {
			break
		}
		page++
	}
	return out, nil
}

// ListBranches lists branches for a repository.
func (c *Client) ListBranches(ctx context.Context, token, owner, repo string) ([]Branch, error) {
	var out []Branch
	page := 1
	for {
		var items []Branch
		path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
			"/branches?per_page=100&page=" + strconv.Itoa(page)
		if err := c.do(ctx, http.MethodGet, path, token, nil, &items); err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(items) < 100 {
			break
		}
		page++
	}
	return out, nil
}

// ConvertManifest completes the manifest flow.
func ConvertManifest(ctx context.Context, client *http.Client, apiBase, code string) (*ManifestApp, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	if apiBase == "" {
		apiBase = DefaultAPIBase
	}
	endpoint := strings.TrimRight(apiBase, "/") + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	req.Header.Set("User-Agent", "drydock/1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: manifest conversion: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github: manifest conversion returned %d: %s", resp.StatusCode, truncate(string(body), 500))
	}
	var app ManifestApp
	if err := json.Unmarshal(body, &app); err != nil {
		return nil, fmt.Errorf("github: decode manifest app: %w", err)
	}
	if app.ID == 0 || app.PEM == "" || app.WebhookSecret == "" {
		return nil, errors.New("github: manifest response is missing credentials")
	}
	return &app, nil
}

// Manifest is the payload posted to GitHub's new App form.
type Manifest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	HookAttributes     HookAttributes    `json:"hook_attributes"`
	RedirectURL        string            `json:"redirect_url"`
	SetupURL           string            `json:"setup_url,omitempty"`
	Description        string            `json:"description,omitempty"`
	Public             bool              `json:"public"`
	DefaultEvents      []string          `json:"default_events"`
	DefaultPermissions map[string]string `json:"default_permissions"`
}

// HookAttributes configures the App webhook.
type HookAttributes struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// BuildManifest returns a pre-filled GitHub App manifest.
func BuildManifest(baseURL, name string) Manifest {
	base := strings.TrimRight(baseURL, "/")
	if name == "" {
		name = "Drydock"
	}
	return Manifest{
		Name:           name,
		URL:            base,
		HookAttributes: HookAttributes{URL: base + "/api/webhooks/github", Active: true},
		RedirectURL:    base + "/api/github/callback",
		SetupURL:       base + "/github",
		Description:    "Drydock self-hosted deployment control plane",
		Public:         false,
		DefaultEvents:  []string{"push", "workflow_run"},
		DefaultPermissions: map[string]string{
			"contents":    "read",
			"metadata":    "read",
			"actions":     "read",
			"packages":    "read",
			"deployments": "read",
		},
	}
}

// VerifySignature checks X-Hub-Signature-256 using constant time comparison.
func VerifySignature(secret, body []byte, header string) bool {
	const prefix = "sha256="
	if len(secret) == 0 || !strings.HasPrefix(header, prefix) {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil || len(provided) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}

// SignBody produces an X-Drydock-Signature value for CI build webhooks.
func SignBody(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// PushEvent is the subset of a push webhook Drydock needs.
type PushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	HeadCommit *struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	} `json:"head_commit"`
}

// WorkflowRunEvent is the subset of a workflow_run webhook Drydock needs.
type WorkflowRunEvent struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	WorkflowRun struct {
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
		Conclusion string `json:"conclusion"`
	} `json:"workflow_run"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// BranchFromRef strips refs/heads/.
func BranchFromRef(ref string) string {
	return strings.TrimPrefix(ref, "refs/heads/")
}

func (c *Client) do(ctx context.Context, method, path, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	base := strings.TrimRight(c.APIBase, "/")
	if base == "" {
		base = DefaultAPIBase
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", APIVersion)
	req.Header.Set("User-Agent", c.UserAgent)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("github: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &apiErr)
		msg := apiErr.Message
		if msg == "" {
			msg = truncate(string(data), 300)
		}
		return fmt.Errorf("github: %s %s returned %d: %s", method, path, resp.StatusCode, msg)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("github: decode response: %w", err)
		}
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
