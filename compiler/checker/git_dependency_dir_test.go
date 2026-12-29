package checker_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// A Git dependency's package can sit in a directory of its repository, so one
// repository can hold several packages (ADR 0095). Each is its own package,
// all share one checkout of the commit, and the lock records the directory.
func TestGitDependencyInDirectory(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cacheRoot)
	workspace := t.TempDir()
	repo, commit := createGitPackageRepo(t, workspace, "mono", map[string]string{
		"README.md":          "two packages\n",
		"pkgs/one/ard.toml":  "name = \"one\"\nard = \">= 0.1.0\"\n",
		"pkgs/one/one.ard":   "fn value() Int { 1 }\n",
		"pkgs/two/ard.toml":  "name = \"two\"\nard = \">= 0.1.0\"\n",
		"pkgs/two/two.ard":   "fn value() Int { 2 }\n",
		"pkgs/two/extra.ard": "fn more() Int { 20 }\n",
	})
	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeManifest := func(oneDir string) {
		t.Helper()
		manifest := "name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\n" +
			"one = { git = \"" + repo + "\", commit = \"" + commit + "\", dir = \"" + oneDir + "\" }\n" +
			"two = { git = \"" + repo + "\", commit = \"" + commit + "\", dir = \"pkgs/two\" }\n"
		if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest("pkgs/one")
	if err := os.WriteFile(filepath.Join(root, "main.ard"), []byte("use one\nuse two\nuse two/extra\n\nlet total = one::value() + two::value() + extra::more()\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"one", "two"} {
		dep := checker.DependencyInfo{Alias: name, Name: name, Git: repo, Commit: commit, Requested: commit, Dir: "pkgs/" + name}
		lock, err := checker.LockDependencyGraph(root, "app", name, dep, name, commit)
		if err != nil {
			t.Fatalf("lock %s: %v", name, err)
		}
		if err := checker.WriteDependencyLock(root, lock); err != nil {
			t.Fatal(err)
		}
	}

	lock, _, err := checker.ReadDependencyLock(root)
	if err != nil {
		t.Fatal(err)
	}
	packages := lockedPackagesByID(lock)
	oneID := checker.GitPackageIDInDir(repo, commit, "pkgs/one")
	twoID := checker.GitPackageIDInDir(repo, commit, "pkgs/two")
	if oneID == twoID || oneID == checker.GitPackageID(repo, commit) {
		t.Fatalf("package IDs must differ by directory: one %q, two %q", oneID, twoID)
	}
	if got := packages["root"].Dependencies; got["one"] != oneID || got["two"] != twoID {
		t.Fatalf("root dependencies = %v, want one %q and two %q (locking two must keep one)", got, oneID, twoID)
	}
	for id, dir := range map[string]string{oneID: "pkgs/one", twoID: "pkgs/two"} {
		pkg := packages[id]
		if pkg.Dir != dir {
			t.Fatalf("%s dir = %q, want %q", id, pkg.Dir, dir)
		}
		if !strings.HasPrefix(pkg.Integrity, "sha256:") {
			t.Fatalf("%s integrity = %q, want sha256", id, pkg.Integrity)
		}
	}
	if packages[oneID].Integrity == packages[twoID].Integrity {
		t.Fatal("each package's integrity must cover only its own directory")
	}

	checkMain := func() {
		t.Helper()
		program := parseSourceForResolverTest(t, filepath.Join(root, "main.ard"))
		resolver, err := checker.NewModuleResolver(root)
		if err != nil {
			t.Fatal(err)
		}
		c := checker.New(filepath.Join(root, "main.ard"), program, resolver)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics: %v", c.Diagnostics())
		}
	}
	checkMain()

	// The lock restores both packages from one checkout.
	checkout := checker.DependencyCachePath(repo, commit)
	if err := os.RemoveAll(checkout); err != nil {
		t.Fatal(err)
	}
	if _, err := checker.FetchDependencies(root); err != nil {
		t.Fatalf("fetch dependencies: %v", err)
	}
	for _, file := range []string{"pkgs/one/one.ard", "pkgs/two/two.ard"} {
		if _, err := os.Stat(filepath.Join(checkout, file)); err != nil {
			t.Fatalf("%s was not restored: %v", file, err)
		}
	}
	if err := checker.VerifyDependencies(root); err != nil {
		t.Fatalf("verify dependencies: %v", err)
	}
	checkMain()

	// Locking one package of the repository at a new commit moves its
	// sibling too: a lock pins one commit per repository.
	newCommit := addGitCommit(t, repo, map[string]string{"pkgs/two/two.ard": "fn value() Int { 22 }\n"}, "bump two")
	bumped := checker.DependencyInfo{Alias: "one", Name: "one", Git: repo, Commit: newCommit, Requested: newCommit, Dir: "pkgs/one"}
	lock, err = checker.LockDependencyGraph(root, "app", "one", bumped, "one", newCommit)
	if err != nil {
		t.Fatalf("lock one at the new commit: %v", err)
	}
	packages = lockedPackagesByID(lock)
	if got, want := packages["root"].Dependencies["two"], checker.GitPackageIDInDir(repo, newCommit, "pkgs/two"); got != want {
		t.Fatalf("two = %q, want it moved to the new commit as %q", got, want)
	}
	if len(packages) != 3 {
		t.Fatalf("lock has %d packages, want root, one and two: %v", len(packages), packages)
	}
	if err := checker.WriteDependencyLock(root, lock); err != nil {
		t.Fatal(err)
	}
	commit = newCommit
	writeManifest("pkgs/one")
	checkMain()

	// Moving a dependency to another directory without relocking is drift.
	writeManifest("pkgs")
	err = checker.VerifyLockMatchesManifest(root)
	if err == nil || !strings.Contains(err.Error(), "directory pkgs/one") {
		t.Fatalf("verify lock = %v, want drift naming the locked directory", err)
	}
}
