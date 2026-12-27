// Package ardcache locates the directory where Ard keeps what it downloads and
// builds: Git dependencies, run binaries and Go toolchains.
package ardcache

import (
	"os"
	"path/filepath"
	"strings"
)

// Dir is ARD_CACHE_DIR when set, otherwise ~/.ard/cache.
func Dir() string {
	if dir := strings.TrimSpace(os.Getenv("ARD_CACHE_DIR")); dir != "" {
		return filepath.Clean(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Clean(filepath.Join(".", ".ard", "cache"))
	}
	return filepath.Join(home, ".ard", "cache")
}
