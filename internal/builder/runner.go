package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Command is one shell-free child process.
type Command struct {
	Name        string
	Args        []string
	Env         []string
	Dir         string
	Stdout      io.Writer
	Stderr      io.Writer
	MemoryBytes int64
	NanoCPUs    int64
	Label       string
}

// Runner executes a command.
type Runner interface {
	Run(ctx context.Context, cmd Command) error
}

// ExecRunner runs commands with process group cleanup and Linux resource
// limits where available.
type ExecRunner struct {
	Timeout time.Duration
}

// Run implements Runner.
func (r *ExecRunner) Run(ctx context.Context, spec Command) error {
	if spec.Name == "" {
		return errors.New("builder: command name is required")
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = append(os.Environ(), spec.Env...)
	if spec.Stdout != nil {
		cmd.Stdout = spec.Stdout
	}
	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	}
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("builder: start %s: %w", spec.Name, err)
	}
	if err := applyLimits(cmd, spec.MemoryBytes, spec.NanoCPUs); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("builder: apply limits: %w", err)
	}
	err := cmd.Wait()
	if runCtx.Err() == context.Canceled {
		killProcessGroup(cmd)
		return runCtx.Err()
	}
	if runCtx.Err() == context.DeadlineExceeded {
		killProcessGroup(cmd)
		return fmt.Errorf("builder: %s timed out after %s", spec.Label, timeout)
	}
	if err != nil {
		return fmt.Errorf("builder: %s failed: %w", spec.Label, err)
	}
	return nil
}

func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
