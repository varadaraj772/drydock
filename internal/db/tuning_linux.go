//go:build linux

package db

import (
	"errors"
	"fmt"

	"modernc.org/sqlite"
)

// tunePlatform enables Open File Description locks and fdatasync commits.
// Both switches are process-wide and must be set before the first database
// file is opened. A second Open in the same process is allowed: the locking
// mode is already fixed, so we verify it is still OFD instead of failing.
func tunePlatform() (Tuning, error) {
	var t Tuning

	prev, err := sqlite.OFDLocking(true)
	switch {
	case err == nil:
		t.OFDLocking = true
		_ = prev
	case errors.Is(err, sqlite.ErrOFDLockingTooLate):
		t.OFDLocking = sqlite.OFDLockingEnabled()
		if !t.OFDLocking {
			return t, errors.New("OFD locking was fixed to POSIX mode by an earlier open")
		}
	case errors.Is(err, sqlite.ErrOFDLockingUnavailable):
		// Old kernels without OFD support still work with POSIX locks; the
		// single-writer pool makes the close() hazard unlikely but not gone.
		t.OFDLocking = false
	default:
		return t, fmt.Errorf("enable OFD locking: %w", err)
	}

	prevSync, err := sqlite.Fdatasync(true)
	switch {
	case err == nil:
		t.Fdatasync = true
		_ = prevSync
	case errors.Is(err, sqlite.ErrFdatasyncUnavailable):
		t.Fdatasync = false
	default:
		return t, fmt.Errorf("enable fdatasync: %w", err)
	}
	return t, nil
}
