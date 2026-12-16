//go:build unix

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

func configureTestWatchChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTestWatchChild(process *os.Process) {
	// The test runner can be waiting for the Go toolchain or a generated
	// binary. Kill the group so they cannot keep its pipes open.
	_ = syscall.Kill(-process.Pid, syscall.SIGKILL)
}
