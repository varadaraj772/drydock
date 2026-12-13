package gc

import (
	"fmt"
	"syscall"
)

// FreePercent reports the fraction of free space (0 to 1) on the filesystem
// containing path.
func FreePercent(path string) (float64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	bsize := uint64(stat.Bsize)
	total := stat.Blocks * bsize
	avail := stat.Bavail * bsize
	if total == 0 {
		return 0, fmt.Errorf("statfs %s: zero blocks", path)
	}
	return float64(avail) / float64(total), nil
}
