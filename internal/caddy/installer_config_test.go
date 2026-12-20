package caddy_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func extractShellHeredoc(t *testing.T, script, header, terminator string) string {
	t.Helper()
	start := strings.Index(script, header)
	if start < 0 {
		t.Fatalf("missing heredoc header %q", header)
	}
	rest := script[start+len(header):]
	end := strings.Index(rest, "\n"+terminator+"\n")
	if end < 0 {
		t.Fatalf("missing heredoc terminator %q", terminator)
	}
	return rest[:end]
}

func TestInstallerCaddyConfigUsesExplicitSocketPermissions(t *testing.T) {
	data, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, "autosave=/var/lib/caddy/.config/caddy/autosave.json") {
		t.Fatal("installer must migrate the Caddy autosave in /var/lib/caddy/.config/caddy")
	}
	if strings.Contains(script, "autosave=/var/lib/caddy/.local/share/caddy/autosave.json") {
		t.Fatal("installer must not use the legacy .local/share autosave path")
	}
	configJSON := extractShellHeredoc(t, script, "cat > /etc/caddy/caddy.json <<'JSON'\n", "JSON")
	var config struct {
		Admin struct {
			Listen string `json:"listen"`
		} `json:"admin"`
	}
	if err := json.Unmarshal([]byte(configJSON), &config); err != nil {
		t.Fatalf("generated caddy.json is invalid: %v\n%s", err, configJSON)
	}
	const want = "unix//run/caddy/admin.sock|0660"
	if config.Admin.Listen != want {
		t.Fatalf("admin.listen = %q, want explicit permissions %q", config.Admin.Listen, want)
	}

	unit := extractShellHeredoc(t, script, "cat > /etc/systemd/system/caddy.service <<'UNIT'\n", "UNIT")
	for _, wantLine := range []string{
		"Group=drydock",
		"ExecStartPost=",
		"chgrp drydock /run/caddy/admin.sock",
		"chmod 0660 /run/caddy/admin.sock",
	} {
		if !strings.Contains(unit, wantLine) {
			t.Fatalf("generated caddy.service missing %q:\n%s", wantLine, unit)
		}
	}
}
