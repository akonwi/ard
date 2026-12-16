//go:build unix

package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

// runTerminalTestWatchUI runs the watch UI asynchronously with terminal recovery on
// timeout. Callers must own the CLI process: on timeout, the UI may remain
// blocked, so finish outer cleanup and return to the process entry point.
func runTerminalTestWatchUI(run func(*TestWatchTerminal) int) (int, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err == nil {
		defer f.Close()
	} else {
		// Vaxis falls back to stdin for its input terminal state.
		f = os.Stdin
	}
	fd := int(f.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return 1, fmt.Errorf("snapshot test watch terminal: %w", err)
	}

	// Cooper handles these signals and closes its terminal. Subscribe before
	// starting it so the watchdog also covers that shutdown path.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTERM)
	defer signal.Stop(signals)
	return runTestWatchUI(run, signals, func() error {
		return term.Restore(fd, state)
	})
}
