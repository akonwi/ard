//go:build !unix

package cli

import "errors"

// runTerminalTestWatchUI requires Unix terminal recovery support.
func runTerminalTestWatchUI(func(*TestWatchTerminal) int) (int, error) {
	return 1, errors.New("test watch terminal recovery is not supported on this platform")
}
