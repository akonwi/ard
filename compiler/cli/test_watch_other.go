//go:build !unix

package cli

import (
	"os"
	"os/exec"
)

func configureTestWatchChild(*exec.Cmd) {}

func killTestWatchChild(process *os.Process) { _ = process.Kill() }
