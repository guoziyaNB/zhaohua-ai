//go:build unix

package sandbox

import (
	"os/exec"
	"syscall"
	"time"
)

// ConfigureProcessGroup places cmd into its own process group so hard kills can terminate all descendants.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillProcessGroup sends SIGTERM to the process group, waits grace, then sends SIGKILL.
func KillProcessGroup(pid int, grace time.Duration) error {
	if pid <= 0 {
		return nil
	}
	if grace <= 0 {
		grace = 2 * time.Second
	}
	// Negative PID targets the entire process group.
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err != nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}
