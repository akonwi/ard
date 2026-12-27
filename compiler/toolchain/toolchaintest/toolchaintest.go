// Package toolchaintest prepares test binaries that run the Go toolchain.
package toolchaintest

import (
	"fmt"
	"os"
	"testing"

	"github.com/akonwi/ard/compiler/toolchain"
)

// Main resolves the pinned toolchain once, from the real Ard cache, and
// exports it as ARD_GOROOT before running the tests. Tests that point
// ARD_CACHE_DIR at a temporary directory, and programs they start, then use
// that toolchain instead of fetching it again.
func Main(m *testing.M) {
	if os.Getenv("ARD_GOROOT") == "" {
		toolchain.SetProgress(toolchain.WriterProgress(os.Stderr))
		tc, err := toolchain.Current()
		if err != nil {
			fmt.Fprintf(os.Stderr, "toolchaintest: %v\n", err)
			os.Exit(1)
		}
		os.Setenv("ARD_GOROOT", tc.GOROOT)
	}
	os.Exit(m.Run())
}
