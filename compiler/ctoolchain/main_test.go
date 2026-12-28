package ctoolchain

import (
	"os"
	"testing"
)

// TestMain keeps the developer's go env file out of every test.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ctoolchain-config")
	if err != nil {
		panic(err)
	}
	userConfigDir = func() (string, error) { return dir, nil }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
