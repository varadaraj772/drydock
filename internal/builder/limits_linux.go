//go:build linux

package builder

import (
	"errors"
	"math"
	"os/exec"

	"golang.org/x/sys/unix"
)

// applyLimits caps address space for the build process. CPU contention is
// bounded by the build timeout and the configured process count.
func applyLimits(cmd *exec.Cmd, memoryBytes, nanoCPUs int64) error {
	if cmd.Process == nil {
		return nil
	}
	if memoryBytes > 0 {
		limit := &unix.Rlimit{Cur: uint64(memoryBytes), Max: uint64(memoryBytes)}
		if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_AS, limit, nil); err != nil {
			if !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EINVAL) {
				return err
			}
		}
	}
	if nanoCPUs > 0 {
		cores := float64(nanoCPUs) / 1_000_000_000
		seconds := int64(math.Ceil(cores * 1800))
		if seconds < 60 {
			seconds = 60
		}
		if seconds > 7200 {
			seconds = 7200
		}
		cpu := &unix.Rlimit{Cur: uint64(seconds), Max: uint64(seconds)}
		if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_CPU, cpu, nil); err != nil {
			if !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EINVAL) {
				return err
			}
		}
	}
	return nil
}
