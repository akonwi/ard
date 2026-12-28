package analysis

import (
	"testing"

	"github.com/akonwi/ard/compiler/toolchain/toolchaintest"
)

// Tests point ARD_CACHE_DIR at temporary directories; resolve the pinned Go
// toolchain once from the real cache so they do not fetch it again.
func TestMain(m *testing.M) {
	toolchaintest.Main(m)
}
