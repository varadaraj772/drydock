//go:build !unix

package doctor

import (
	"errors"
	"os"
)

const (
	accessRead  = uint32(4)
	accessWrite = uint32(2)
)

func pathAccess(string, uint32) bool { return false }

func fileIdentity(os.FileInfo) (uint32, uint32, bool) { return 0, 0, false }

func diskFreeBytes(string) (uint64, error) {
	return 0, errors.New("disk diagnostics are not supported on this platform")
}
