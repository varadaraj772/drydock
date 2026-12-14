//go:build darwin

package doctor

import (
	"regexp"
	"strconv"

	"golang.org/x/sys/unix"
)

var swapPattern = regexp.MustCompile(`total = ([0-9.]+)M.*free = ([0-9.]+)M`)

func hostMemory() (memoryStats, error) {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return memoryStats{}, err
	}
	stats := memoryStats{Total: total, Available: total}
	raw, err := unix.Sysctl("vm.swapusage")
	if err == nil {
		if match := swapPattern.FindStringSubmatch(raw); len(match) == 3 {
			totalMB, _ := strconv.ParseFloat(match[1], 64)
			freeMB, _ := strconv.ParseFloat(match[2], 64)
			stats.SwapTotal = uint64(totalMB * 1024 * 1024)
			stats.SwapFree = uint64(freeMB * 1024 * 1024)
		}
	}
	return stats, nil
}
