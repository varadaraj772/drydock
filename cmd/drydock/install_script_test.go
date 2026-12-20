package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInstallScriptChecksumAndCaddyConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("installer shell test requires POSIX sh")
	}
	script := filepath.Join("..", "..", "scripts", "install_test.sh")
	out, err := exec.Command("sh", script).CombinedOutput()
	if err != nil {
		t.Fatalf("install_test.sh failed: %v\n%s", err, out)
	}
}
