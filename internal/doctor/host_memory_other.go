//go:build !linux && !darwin

package doctor

import "errors"

func hostMemory() (memoryStats, error) {
	return memoryStats{}, errors.New("memory diagnostics are not supported on this platform")
}
