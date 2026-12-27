package gobuild

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// cacheFormat changes whenever what a key covers changes.
	cacheFormat = "ard-gobuild-v1"
	// Entries unused for trimAge are removed, at most once per trimInterval,
	// as the go command trims its own cache.
	trimAge      = 5 * 24 * time.Hour
	trimInterval = 24 * time.Hour
	// An entry's time is refreshed on use only when it is older than this,
	// so a warm build does not write to every entry.
	touchAge = time.Hour
)

// archiveCache holds the archives Ard compiled, named by a hash of
// everything that went into them.
type archiveCache struct {
	dir string
}

func (c archiveCache) path(key string) string {
	return filepath.Join(c.dir, key[:2], key+"-a")
}

// lookup returns the archive stored under key, if any.
func (c archiveCache) lookup(key string, now time.Time) (string, bool) {
	path := c.path(key)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if now.Sub(info.ModTime()) > touchAge {
		os.Chtimes(path, now, now)
	}
	return path, true
}

// tempPath returns a new path beside where key's archive goes, for the
// compiler to write before store moves it into place.
func (c archiveCache) tempPath(key string) (string, error) {
	dir := filepath.Dir(c.path(key))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, key+"-*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	f.Close()
	return name, nil
}

// store moves a finished archive into place. Another build that wrote the
// same key wrote the same archive, so either may win.
func (c archiveCache) store(key, temp string) (string, error) {
	path := c.path(key)
	if err := os.Rename(temp, path); err != nil {
		os.Remove(temp)
		return "", err
	}
	return path, nil
}

// trim removes entries unused for trimAge, and temporary files left by
// builds that stopped, at most once per trimInterval.
func (c archiveCache) trim(now time.Time) {
	marker := filepath.Join(c.dir, "trim.txt")
	if info, err := os.Stat(marker); err == nil && now.Sub(info.ModTime()) < trimInterval {
		return
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	os.WriteFile(marker, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o644)
	filepath.WalkDir(c.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == marker {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		age := now.Sub(info.ModTime())
		if age > trimAge || (strings.HasSuffix(path, ".tmp") && age > touchAge) {
			os.Remove(path)
		}
		return nil
	})
}
