//go:build !windows

package herdr

import (
	"errors"
	"os/exec"
	"syscall"
)

// worktreeProcAttr: windowsHide means nothing here.
func worktreeProcAttr(*exec.Cmd) {}

func worktreePidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
