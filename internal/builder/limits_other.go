//go:build !linux

package builder

import "os/exec"

func applyLimits(*exec.Cmd, int64, int64) error { return nil }
