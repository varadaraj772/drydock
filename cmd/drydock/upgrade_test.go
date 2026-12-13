package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestReadChecksums(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checksums.txt")
	content := "abc123  drydock-linux-amd64\n" +
		"def456  *drydockd-linux-arm64\n" +
		"ignored line\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sums, err := readChecksums(path)
	if err != nil {
		t.Fatal(err)
	}
	if sums["drydock-linux-amd64"] != "abc123" {
		t.Fatalf("checksums = %v", sums)
	}
	if sums["drydockd-linux-arm64"] != "def456" {
		t.Fatalf("binary mode checksum = %v", sums)
	}
}

func TestVerifySHA256(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary")
	data := []byte("drydock test binary")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := verifySHA256(path, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if err := verifySHA256(path, "00"); err == nil {
		t.Fatal("bad checksum accepted")
	}
}

func TestInstallBinary(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dest := filepath.Join(dir, "drydock")
	if err := os.WriteFile(src, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(src, dest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %04o", info.Mode().Perm())
	}
	data, _ := os.ReadFile(dest)
	if string(data) != "binary" {
		t.Fatalf("content = %q", data)
	}
}
