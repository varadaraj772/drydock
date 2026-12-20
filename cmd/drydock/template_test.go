package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/templates"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = writer
	runErr := fn()
	os.Stdout = old
	_ = writer.Close()
	data, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

func TestTemplateListAndShowCLI(t *testing.T) {
	out, err := captureStdout(t, func() error { return templateListCmd([]string{"--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var listed []templates.Template
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("list --json output is not an array: %v: %s", err, out)
	}
	if len(listed) != 5 {
		t.Fatalf("templates = %d, want 5", len(listed))
	}
	ids := map[string]bool{}
	for _, template := range listed {
		ids[template.ID] = true
	}
	for _, id := range []string{"uptime-kuma", "pocketbase", "umami", "vaultwarden", "n8n"} {
		if !ids[id] {
			t.Fatalf("missing template %s in CLI output", id)
		}
	}
	out, err = captureStdout(t, func() error { return templateListCmd(nil) })
	if err != nil || !strings.Contains(out, "uptime-kuma") || !strings.Contains(out, "ADD-ONS") {
		t.Fatalf("human list = %q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error { return templateShowCmd([]string{"vaultwarden"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"ID: vaultwarden", "Image: vaultwarden/server:latest", "/data", "ADMIN_TOKEN=generated secret", "Cap add: none"} {
		if !strings.Contains(out, expected) {
			t.Fatalf("show output missing %q:\n%s", expected, out)
		}
	}
	out, err = captureStdout(t, func() error { return templateShowCmd([]string{"uptime-kuma"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Cap add: CHOWN, SETGID, SETUID"} {
		if !strings.Contains(out, expected) {
			t.Fatalf("uptime-kuma show output missing %q:\n%s", expected, out)
		}
	}
	if _, err := captureStdout(t, func() error { return templateShowCmd([]string{"missing"}) }); err == nil {
		t.Fatal("show missing template succeeded")
	}
}

func TestTemplateDeployDryRunCLI(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir()}
	out, err := captureStdout(t, func() error {
		return templateDeployCmd(cfg, []string{
			"uptime-kuma", "--name", "Demo App", "--domain", "monitor.example.com", "--dry-run",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"Dry run: no changes were made.",
		"template: uptime-kuma (Uptime Kuma)",
		"project: Demo App (slug demo-app)",
		"domain: monitor.example.com",
		"image: louislam/uptime-kuma:1",
		"memory_limit_mb: 256",
		"cpu_cores: 0.5",
		"pids_limit: 128",
		"cap_add: CHOWN, SETGID, SETUID",
		"volumes: /app/data",
		"required_addons: none",
		"env_keys: TZ, UPTIME_KUMA_PORT",
	} {
		if !strings.Contains(out, expected) {
			t.Fatalf("dry-run output missing %q:\n%s", expected, out)
		}
	}
	out, err = captureStdout(t, func() error {
		return templateDeployCmd(cfg, []string{"umami", "--name", "Stats", "--dry-run"})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"domain: stats.localhost",
		"required_addons: postgres",
		"generated_secrets: APP_SECRET",
		"cap_add: none",
		"volumes: none",
	} {
		if !strings.Contains(out, expected) {
			t.Fatalf("umami dry-run output missing %q:\n%s", expected, out)
		}
	}
	if _, err := captureStdout(t, func() error {
		return templateDeployCmd(cfg, []string{"uptime-kuma", "--dry-run"})
	}); err == nil {
		t.Fatal("dry-run without --name succeeded")
	}
	if _, err := captureStdout(t, func() error {
		return templateDeployCmd(cfg, []string{"missing", "--name", "Demo", "--dry-run"})
	}); err == nil {
		t.Fatal("dry-run with unknown template succeeded")
	}
}
