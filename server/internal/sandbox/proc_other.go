//go:build !unix

package sandbox

import (
	"os"
	"os/exec"
	"time"
)

func ConfigureProcessGroup(cmd *exec.Cmd) {}

func KillProcessGroup(pid int, _ time.Duration) error {
	if pid <= 0 {
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	return p.Kill()
}
