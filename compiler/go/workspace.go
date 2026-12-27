package gotarget

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// workspaceWriter writes a generated Go workspace in place (ADR 0090). A
// file whose content has not changed is left alone, so the workspace stays on
// disk between builds and only what changed is touched. A writer that tracks
// what it writes can then remove what an earlier build wrote and this one did
// not.
type workspaceWriter struct {
	root string

	mu      sync.Mutex
	written map[string]bool // nil when not tracking
}

// newWorkspaceWriter returns a writer for root that writes without tracking,
// for a directory nothing else has written to.
func newWorkspaceWriter(root string) *workspaceWriter {
	return &workspaceWriter{root: root}
}

// newTrackingWorkspaceWriter returns a writer for root that records what it
// writes, for prune.
func newTrackingWorkspaceWriter(root string) *workspaceWriter {
	return &workspaceWriter{root: root, written: map[string]bool{}}
}

// path returns the absolute path of rel, a slash-separated path in the
// workspace.
func (w *workspaceWriter) path(rel string) string {
	return filepath.Join(w.root, filepath.FromSlash(rel))
}

// writeFile writes data to rel unless the file already holds it.
func (w *workspaceWriter) writeFile(rel string, data []byte) error {
	path := w.path(rel)
	w.mu.Lock()
	if w.written != nil {
		w.written[filepath.Clean(path)] = true
	}
	w.mu.Unlock()
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	if err := w.makeDir(filepath.Dir(path)); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return os.WriteFile(path, data, 0o644)
}

// makeDir creates dir, removing a file an earlier build left where one of
// its directories now goes.
func (w *workspaceWriter) makeDir(dir string) error {
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		return nil
	}
	for parent := dir; within(w.root, parent) && parent != w.root; parent = filepath.Dir(parent) {
		if info, statErr := os.Lstat(parent); statErr == nil && !info.IsDir() {
			if removeErr := os.Remove(parent); removeErr != nil {
				return removeErr
			}
			return os.MkdirAll(dir, 0o755)
		}
	}
	return err
}

// prune removes the files under the workspace this writer did not write,
// except those under keep (slash-separated paths in the workspace), then the
// directories left empty. A writer that does not track removes nothing.
func (w *workspaceWriter) prune(keep ...string) error {
	if w.written == nil {
		return nil
	}
	kept := make([]string, len(keep))
	for i, rel := range keep {
		kept[i] = w.path(rel)
	}
	var dirs []string
	err := filepath.WalkDir(w.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		for _, k := range kept {
			if path == k {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if entry.IsDir() {
			if path != w.root {
				dirs = append(dirs, path)
			}
			return nil
		}
		if w.written[filepath.Clean(path)] {
			return nil
		}
		return os.Remove(path)
	})
	if err != nil {
		return err
	}
	// Deepest first, so a directory is empty once its children are gone.
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, dir := range dirs {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
			os.Remove(dir)
		}
	}
	return nil
}

// within reports whether path is root or inside it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
