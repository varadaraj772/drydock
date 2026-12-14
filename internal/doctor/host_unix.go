//go:build unix

package doctor

import (
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	accessRead  = uint32(unix.R_OK)
	accessWrite = uint32(unix.W_OK)
)

func pathAccess(path string, mode uint32) bool {
	return unix.Access(path, mode) == nil
}

func diskFreeBytes(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}
