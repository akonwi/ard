package gobuild

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileHashesSkipUnchangedFiles(t *testing.T) {
	if _, ok := statFile(os.Args[0]); !ok {
		t.Skip("no change time or inode on this platform")
	}
	dir := t.TempDir()
	cache := archiveCache{dir: t.TempDir()}
	path := filepath.Join(dir, "a.go")
	writeOld := func(src string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour).Truncate(time.Second)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	writeOld("package a\n\nfunc A() {}\n")

	files := loadFileHashes(cache, dir)
	first, err := files.content(path)
	if err != nil {
		t.Fatal(err)
	}
	files.save()

	files = loadFileHashes(cache, dir)
	if again, err := files.content(path); err != nil || again != first {
		t.Fatalf("digest = %s, %v; want %s", again, err, first)
	}
	if files.reads != 0 {
		t.Fatalf("an unchanged file was read %d times", files.reads)
	}

	// The same size and modification time, as a fast rewrite in the same
	// tick or a tool restoring the time leaves it: the change time differs.
	writeOld("package a\n\nfunc B() {}\n")
	if changed, err := files.content(path); err != nil || changed == first {
		t.Fatalf("a rewritten file kept its digest (%v)", err)
	}
}

func TestFileHashesReadRecentlyModifiedFiles(t *testing.T) {
	if _, ok := statFile(os.Args[0]); !ok {
		t.Skip("no change time or inode on this platform")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	if err := os.WriteFile(path, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := loadFileHashes(archiveCache{dir: t.TempDir()}, dir)
	for range 3 {
		if _, err := files.header(path); err != nil {
			t.Fatal(err)
		}
	}
	if files.reads != 3 {
		t.Fatalf("a file modified within %v was read %d of 3 times", racyWindow, files.reads)
	}
}

func TestFileHashesDropFilesNoLongerAskedFor(t *testing.T) {
	dir := t.TempDir()
	cache := archiveCache{dir: t.TempDir()}
	keep, drop := filepath.Join(dir, "keep.go"), filepath.Join(dir, "drop.go")
	for _, path := range []string{keep, drop} {
		if err := os.WriteFile(path, []byte("package a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := loadFileHashes(cache, dir)
	files.content(keep)
	files.content(drop)
	files.save()
	files = loadFileHashes(cache, dir)
	files.content(keep)
	files.save()
	if _, ok := loadFileHashes(cache, dir).entries[drop]; ok {
		t.Fatal("a file no longer asked for was kept")
	}
}

func TestHeaderDigestIgnoresBodies(t *testing.T) {
	a := headerDigest([]byte("package a\n\nimport \"fmt\"\n\nfunc A() { fmt.Println(1) }\n"))
	b := headerDigest([]byte("package a\n\nimport \"fmt\"\n\nfunc A() { fmt.Println(2) }\n"))
	if a != b {
		t.Fatal("a body edit changed the header digest")
	}
	for _, src := range []string{
		"package b\n\nimport \"fmt\"\n\nfunc A() { fmt.Println(1) }\n",
		"package a\n\nimport \"os\"\n\nfunc A() { fmt.Println(1) }\n",
		"//go:build linux\n\npackage a\n\nimport \"fmt\"\n\nfunc A() { fmt.Println(1) }\n",
		"package a\n\nimport \"fmt\"\n\n//go:embed x.txt\nvar x string\n\nfunc A() { fmt.Println(1) }\n",
	} {
		if headerDigest([]byte(src)) == a {
			t.Errorf("header digest unchanged for:\n%s", src)
		}
	}
}
