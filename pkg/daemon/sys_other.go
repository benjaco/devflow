//go:build !(darwin || linux || windows)

package daemon

import (
	"os/exec"
	"syscall"
)

const connectionRefused = syscall.ECONNREFUSED

func prepareDaemonCmd(cmd *exec.Cmd) {}
