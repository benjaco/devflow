//go:build !windows

package testutil

import (
	"os/exec"
	"syscall"
)

func prepareTerminal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
}
