//go:build linux

package db

import (
	"context"
	"path/filepath"
	"testing"
)

// TestPlatformTuning verifies the Linux-only switches and that a second Open
// in the same process (where the mode is already fixed) still succeeds.
func TestPlatformTuning(t *testing.T) {
	ctx := context.Background()
	first, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "one.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if !first.Tuning().OFDLocking {
		t.Fatal("OFD locking is not enabled")
	}
	if !first.Tuning().Fdatasync {
		t.Fatal("fdatasync is not enabled")
	}

	second, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "two.db")})
	if err != nil {
		t.Fatalf("second open failed: %v", err)
	}
	defer second.Close()
	if !second.Tuning().OFDLocking {
		t.Fatal("second open lost OFD locking")
	}
}
