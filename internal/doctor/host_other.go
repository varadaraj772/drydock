//go:build !unix

package doctor

import "errors"

const (
	accessRead  = uint32(4)
	accessWrite = uint32(2)
)

func pathAccess(string, uint32) bool { return false }

func diskFreeBytes(string) (uint64, error) {
	return 0, errors.New("disk diagnostics are not supported on this platform")
}
