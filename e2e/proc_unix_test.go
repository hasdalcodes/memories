//go:build linux || freebsd

package e2e

import (
	"os/exec"
	"syscall"
)

// killWithParent makes the child die with the test binary, so an
// interrupted run (timeout, Ctrl+C) leaves no server or Chromium behind.
func killWithParent(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
