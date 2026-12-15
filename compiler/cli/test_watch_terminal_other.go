//go:build !unix

package cli

import "errors"

// RunTestWatchUI requires Unix terminal recovery support.
func RunTestWatchUI(func(*TestWatchTerminal) int) (int, error) {
	return 1, errors.New("test watch terminal recovery is not supported on this platform")
}
