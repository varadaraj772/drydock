//go:build linux

package doctor

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

func hostMemory() (memoryStats, error) {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return memoryStats{}, err
	}
	defer file.Close()
	values := map[string]uint64{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		values[key] = value * 1024
	}
	if err := scanner.Err(); err != nil {
		return memoryStats{}, err
	}
	stats := memoryStats{
		Total:     values["MemTotal"],
		Available: values["MemAvailable"],
		SwapTotal: values["SwapTotal"],
		SwapFree:  values["SwapFree"],
	}
	if stats.Available == 0 {
		stats.Available = values["MemFree"] + values["Buffers"] + values["Cached"]
	}
	return stats, nil
}
