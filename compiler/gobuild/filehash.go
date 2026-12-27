package gobuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/parser"
	"go/token"
	"os"
	"sync"
	"time"
)

// racyWindow is how long after a file's last modification its digest is not
// trusted on its stat alone. A file written again within the same timestamp
// tick, with the same size, keeps the stat it had; git calls such an entry
// racily clean. Two seconds covers the coarsest common filesystem clock.
const racyWindow = 2 * time.Second

// fileHashes remembers the digests of the files a build's keys are made
// from, each with the stat it had when it was read, so a file whose stat is
// unchanged is not read again. One set is kept per workspace.
type fileHashes struct {
	cache archiveCache
	key   string

	mu      sync.Mutex
	entries map[string]fileHashEntry
	used    map[string]bool
	changed bool
	reads   int // files read, for tests
}

// fileHashEntry is what was known of one file.
type fileHashEntry struct {
	Stat fileStat
	// Read is when the file was read, in Unix nanoseconds.
	Read    int64
	Header  string `json:",omitempty"`
	Content string `json:",omitempty"`
}

// loadFileHashes returns the digests kept for the workspace dir.
func loadFileHashes(cache archiveCache, dir string) *fileHashes {
	sum := sha256.Sum256([]byte(cacheFormat + "\n" + dir))
	h := &fileHashes{cache: cache, key: hex.EncodeToString(sum[:16]), entries: map[string]fileHashEntry{}, used: map[string]bool{}}
	var stored struct{ Files map[string]fileHashEntry }
	if cache.readRecord("files", h.key, &stored) && stored.Files != nil {
		h.entries = stored.Files
	}
	return h
}

// save stores the digests if any changed. Files this build did not ask for
// are dropped, so the set follows the workspace.
func (h *fileHashes) save() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for path := range h.entries {
		if !h.used[path] {
			delete(h.entries, path)
			h.changed = true
		}
	}
	if !h.changed {
		return
	}
	h.cache.writeRecord("files", h.key, struct{ Files map[string]fileHashEntry }{h.entries})
	h.changed = false
}

// header returns the digest of what in the Go file at path decides whether
// and how it belongs to a package: everything up to the end of its imports
// (build constraints, the package clause, a cgo preamble) and its //go:embed
// lines.
func (h *fileHashes) header(path string) (string, error) {
	return h.digest(path, func(e *fileHashEntry) *string { return &e.Header }, headerDigest)
}

// content returns the digest of the whole file at path.
func (h *fileHashes) content(path string) (string, error) {
	return h.digest(path, func(e *fileHashEntry) *string { return &e.Content }, func(src []byte) string {
		sum := sha256.Sum256(src)
		return hex.EncodeToString(sum[:])
	})
}

func (h *fileHashes) digest(path string, field func(*fileHashEntry) *string, compute func([]byte) string) (string, error) {
	stat, statOK := statFile(path)
	h.mu.Lock()
	entry, ok := h.entries[path]
	h.used[path] = true
	h.mu.Unlock()
	if statOK && ok && entry.Stat == stat && entry.Read-stat.Mod >= int64(racyWindow) {
		if d := *field(&entry); d != "" {
			return d, nil
		}
	}
	read := time.Now().UnixNano()
	src, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	h.reads++
	h.mu.Unlock()
	d := compute(src)
	if !statOK {
		return d, nil
	}
	// The stat is taken again after the read: a file that changed while it
	// was read is not recorded.
	if after, ok := statFile(path); !ok || after != stat {
		return d, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if current, ok := h.entries[path]; !ok || current.Stat != stat {
		entry = fileHashEntry{Stat: stat, Read: read}
	} else {
		entry = current
		entry.Read = read
	}
	*field(&entry) = d
	h.entries[path] = entry
	h.changed = true
	return d, nil
}

// headerDigest is the digest header returns, of a file's source.
func headerDigest(src []byte) string {
	end := len(src)
	fset := token.NewFileSet()
	if f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly|parser.ParseComments); err == nil {
		end = fset.Position(f.Name.End()).Offset
		for _, decl := range f.Decls {
			end = max(end, fset.Position(decl.End()).Offset)
		}
	}
	h := sha256.New()
	h.Write(src[:end])
	for _, line := range bytes.Split(src[end:], []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("//go:embed")) {
			h.Write([]byte("\n"))
			h.Write(line)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
