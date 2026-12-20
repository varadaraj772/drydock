package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/importplan"
)

func TestImportFromDryRunJSONAndNoMutation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	keyPath := filepath.Join(dir, "master.key")
	caddyPath := filepath.Join(dir, "caddy.sock")
	cfg := config.Config{DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath, CaddySocket: caddyPath}

	composePath := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(composePath, []byte(`services:
  web:
    image: ghcr.io/example/web:1.2
    environment:
      API_TOKEN: super-secret-token
    cap_add:
      - CHOWN
      - SYS_ADMIN
  worker:
    build: ./worker
    privileged: true
`), 0o600); err != nil {
		t.Fatal(err)
	}
	dokkuDir := filepath.Join(dir, "dokku")
	appDir := filepath.Join(dokkuDir, "myapp")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "VHOST"), []byte("myapp.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "ENV"), []byte("SECRET_KEY=dokku-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "VOLUMES"), []byte("/host/data:/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	coolifyPath := filepath.Join(dir, "coolify.yaml")
	if err := os.WriteFile(coolifyPath, []byte(`applications:
  - name: cool-app
    domains: cool.example.com
    image: ghcr.io/example/cool:1
    env:
      COOL_SECRET: coolify-secret
databases:
  - name: unsupported-db
    engine: mysql
`), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		args         []string
		wantServices int
		wantWarning  string
		forbidden    []string
	}{
		{
			name:         "compose",
			args:         []string{"--from", "compose", composePath, "--dry-run", "--json"},
			wantServices: 2,
			wantWarning:  "SYS_ADMIN",
			forbidden:    []string{"super-secret-token"},
		},
		{
			name:         "dokku",
			args:         []string{"--from", "dokku", dokkuDir, "--dry-run", "--json"},
			wantServices: 1,
			forbidden:    []string{"dokku-secret", "SECRET_KEY=dokku-secret"},
		},
		{
			name:         "coolify",
			args:         []string{"--from", "coolify", coolifyPath, "--dry-run", "--json"},
			wantServices: 1,
			wantWarning:  "unsupported add-on",
			forbidden:    []string{"coolify-secret"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := captureStdout(t, func() error { return importCmd(cfg, tc.args) })
			if err != nil {
				t.Fatalf("import dry-run: %v\n%s", err, out)
			}
			var plan importplan.Plan
			if err := json.Unmarshal([]byte(out), &plan); err != nil {
				t.Fatalf("output is not valid plan JSON: %v\n%s", err, out)
			}
			if plan.Source == "" || len(plan.Services) != tc.wantServices || plan.Errors == nil || plan.Warnings == nil {
				t.Fatalf("unexpected plan: %+v", plan)
			}
			if tc.wantWarning != "" && !hasSubstring(plan.Warnings, tc.wantWarning) {
				t.Fatalf("warnings = %v, want %q", plan.Warnings, tc.wantWarning)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(out, secret) {
					t.Fatalf("JSON output leaked %q: %s", secret, out)
				}
			}
			for _, path := range []string{dbPath, keyPath, caddyPath} {
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("dry-run created %s (err=%v)", path, statErr)
				}
			}
		})
	}
}

func TestImportFromRequiresDryRunAndReportsMalformedInput(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir, DBPath: filepath.Join(dir, "drydock.db"), MasterKeyPath: filepath.Join(dir, "master.key")}
	composePath := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(composePath, []byte("services:\n  web:\n    image: nginx:1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--from", "compose", composePath},
		{"--from", "compose", composePath, "--apply"},
	} {
		err := importCmd(cfg, args)
		if err == nil || !strings.Contains(err.Error(), "--dry-run") ||
			!strings.Contains(err.Error(), "--apply") {
			t.Fatalf("args %v error = %v, want clear --dry-run/--apply guidance", args, err)
		}
	}
	if err := importCmd(cfg, []string{"--from", "unknown", composePath, "--dry-run"}); err == nil ||
		!strings.Contains(err.Error(), "unsupported source") {
		t.Fatalf("unknown source error = %v", err)
	}
	badPath := filepath.Join(dir, "bad.yml")
	if err := os.WriteFile(badPath, []byte("services:\n  - [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := importCmd(cfg, []string{"--from", "compose", badPath, "--dry-run", "--json"}); err == nil {
		t.Fatal("malformed compose input succeeded")
	}
	if _, err := os.Stat(cfg.DBPath); !os.IsNotExist(err) {
		t.Fatalf("malformed dry-run created database: %v", err)
	}
}

func TestImportFromHumanPreviewWarnings(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir, DBPath: filepath.Join(dir, "drydock.db"), MasterKeyPath: filepath.Join(dir, "master.key")}
	path := filepath.Join(dir, "coolify.json")
	if err := os.WriteFile(path, []byte(`{"applications":[{"name":"web","image":"nginx:1.27","environment":{"TOKEN":"secret-value"},"cap_add":["SYS_ADMIN"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return importCmd(cfg, []string{"--from", "coolify", path, "--dry-run"})
	})
	if err != nil {
		t.Fatalf("human dry run: %v\n%s", err, out)
	}
	for _, expected := range []string{"coolify import preview", "service web", "warning:", "SYS_ADMIN", "env keys: TOKEN"} {
		if !strings.Contains(out, expected) {
			t.Fatalf("human output missing %q:\n%s", expected, out)
		}
	}
	if strings.Contains(out, "secret-value") {
		t.Fatalf("human output leaked env value: %s", out)
	}
}

func hasSubstring(values []string, want string) bool {
	for _, value := range values {
		if strings.Contains(value, want) {
			return true
		}
	}
	return false
}

func TestImportFromBlockingPlanReportsErrorsAndNoMutation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drydock.db")
	keyPath := filepath.Join(dir, "master.key")
	cfg := config.Config{DataDir: dir, DBPath: dbPath, MasterKeyPath: keyPath}
	path := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(path, []byte(`services:
  broken:
    environment:
      BLOCKED_SECRET: should-not-leak
  risky:
    image: nginx:1.27
    privileged: true
    cap_add:
      - SYS_ADMIN
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error {
		return importCmd(cfg, []string{"--from", "compose", path, "--dry-run", "--json"})
	})
	if err == nil || !strings.Contains(err.Error(), "blocking error") {
		t.Fatalf("blocking dry-run error = %v, want blocking error guidance", err)
	}
	var plan importplan.Plan
	if jsonErr := json.Unmarshal([]byte(out), &plan); jsonErr != nil {
		t.Fatalf("error output is not valid plan JSON: %v\n%s", jsonErr, out)
	}
	if len(plan.Errors) == 0 || !hasSubstring(plan.Errors, "broken") {
		t.Fatalf("errors = %v, want broken service blocker", plan.Errors)
	}
	if !hasSubstring(plan.Warnings, "privileged") {
		t.Fatalf("warnings = %v, want privileged note", plan.Warnings)
	}
	if strings.Contains(out, "should-not-leak") {
		t.Fatalf("JSON output leaked env value: %s", out)
	}
	for _, path := range []string{dbPath, keyPath} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("blocking dry-run created %s (err=%v)", path, statErr)
		}
	}
}
