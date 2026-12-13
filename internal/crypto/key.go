// Package crypto provides the master key and authenticated encryption used
// for every secret Drydock stores at rest.
package crypto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// KeySize is the AES-256 key length.
const KeySize = 32

// ErrKeyPermissions indicates the master key file is readable by other users.
var ErrKeyPermissions = errors.New("crypto: master key permissions are too broad (want 0600)")

// LoadOrCreateKey reads a 32-byte master key, creating it with mode 0600 when
// missing. Creation is exclusive and fsynced so two daemons cannot race into
// different keys.
func LoadOrCreateKey(path string) ([]byte, error) {
	key, err := LoadKey(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("crypto: create key directory: %w", err)
	}

	buf := make([]byte, KeySize)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, fmt.Errorf("crypto: generate master key: %w", err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// Lost the creation race; read the winner's key.
		return LoadKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("crypto: create master key: %w", err)
	}
	if _, err := f.Write(buf); err != nil {
		f.Close()
		os.Remove(path)
		return nil, fmt.Errorf("crypto: write master key: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return nil, fmt.Errorf("crypto: sync master key: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("crypto: close master key: %w", err)
	}
	// fsync the directory so the file survives a crash.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return buf, nil
}

// LoadKey reads and validates an existing master key.
func LoadKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("crypto: master key %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, ErrKeyPermissions
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("crypto: read master key: %w", err)
	}
	if len(key) != KeySize {
		return nil, fmt.Errorf("crypto: master key is %d bytes, want %d", len(key), KeySize)
	}
	return key, nil
}

// Fingerprint returns a short, non-reversible identifier for diagnostics.
func Fingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:8])
}

// Zero best-effort clears sensitive bytes in place.
func Zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
