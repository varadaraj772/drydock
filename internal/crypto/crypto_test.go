package crypto_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/crypto"
)

func TestKeyLoadOrCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "master.key")
	key, err := crypto.LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != crypto.KeySize {
		t.Fatalf("key length = %d, want %d", len(key), crypto.KeySize)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key mode = %04o, want 0600", perm)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("key dir mode = %04o, want 0700", perm)
	}

	again, err := crypto.LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, again) {
		t.Fatal("second load returned a different key")
	}
}

func TestLoadKeyRejectsBroadPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, bytes.Repeat([]byte{7}, crypto.KeySize), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := crypto.LoadKey(path); !errors.Is(err, crypto.ErrKeyPermissions) {
		t.Fatalf("error = %v, want ErrKeyPermissions", err)
	}
}

func TestLoadKeyRejectsWrongSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := crypto.LoadKey(path); err == nil {
		t.Fatal("accepted a short key")
	}
}

func TestCipherRoundTripAndBinding(t *testing.T) {
	key := make([]byte, crypto.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	c, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("postgres://user:pass@db:5432/app")
	blob, err := c.Seal(plain, "env|prj_123|DATABASE_URL")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, plain) {
		t.Fatal("ciphertext contains plaintext")
	}
	got, err := c.Open(blob, "env|prj_123|DATABASE_URL")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip = %q", got)
	}

	if _, err := c.Open(blob, "env|prj_456|DATABASE_URL"); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("wrong AAD error = %v, want ErrDecrypt", err)
	}

	tampered := append([]byte(nil), blob...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := c.Open(tampered, "env|prj_123|DATABASE_URL"); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("tamper error = %v, want ErrDecrypt", err)
	}

	if _, err := c.Open(blob[:5], "env|prj_123|DATABASE_URL"); !errors.Is(err, crypto.ErrDecrypt) {
		t.Fatalf("short ciphertext error = %v, want ErrDecrypt", err)
	}
}

func TestCipherUsesFreshNonces(t *testing.T) {
	key := bytes.Repeat([]byte{1}, crypto.KeySize)
	c, _ := crypto.NewCipher(key)
	a, err := c.Seal([]byte("same"), "aad")
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Seal([]byte("same"), "aad")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("nonce reuse detected")
	}
}

func TestNewCipherRejectsShortKey(t *testing.T) {
	if _, err := crypto.NewCipher([]byte("short")); err == nil {
		t.Fatal("accepted an invalid key length")
	}
}

func TestZero(t *testing.T) {
	b := []byte{1, 2, 3}
	crypto.Zero(b)
	if !bytes.Equal(b, []byte{0, 0, 0}) {
		t.Fatalf("Zero left %v", b)
	}
}
