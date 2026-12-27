package gobuild

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// exportDataHash hashes the export data of a compiled package: the archive's
// first member, __.PKGDEF. The compiler reads only that from an import, so a
// package whose imports' export data is unchanged compiles to the same
// archive, and a change to a function body need not recompile the packages
// above it.
func exportDataHash(archive string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != "!<arch>\n" {
		return "", fmt.Errorf("%s: not a Go archive", archive)
	}
	header := make([]byte, 60)
	if _, err := io.ReadFull(r, header); err != nil {
		return "", fmt.Errorf("%s: %v", archive, err)
	}
	if name := strings.TrimSpace(string(header[0:16])); name != "__.PKGDEF" {
		return "", fmt.Errorf("%s: first member is %q, not __.PKGDEF", archive, name)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(header[48:58])), 10, 64)
	if err != nil {
		return "", fmt.Errorf("%s: bad member size: %v", archive, err)
	}
	h := sha256.New()
	if _, err := io.CopyN(h, r, size); err != nil {
		return "", fmt.Errorf("%s: %v", archive, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// exportID returns the export data hash of the archive stored under key,
// keeping it beside the archive so a warm build does not read every archive.
func (c archiveCache) exportID(key, archive string) (string, error) {
	path := c.path(key) + "-e"
	if data, err := os.ReadFile(path); err == nil && len(data) == sha256.Size*2 {
		return string(data), nil
	}
	id, err := exportDataHash(archive)
	if err != nil {
		return "", err
	}
	os.WriteFile(path, []byte(id), 0o644)
	return id, nil
}
