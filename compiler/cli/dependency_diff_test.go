package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

func TestPrintLockDiff(t *testing.T) {
	git := "https://github.com/example/lib.git"
	p1 := checker.LockedPackage{ID: "p1", Name: "lib", Git: git, Commit: "1111111abc", Requested: "v1"}
	p2 := checker.LockedPackage{ID: "p2", Name: "lib", Git: git, Commit: "2222222abc"}
	path := checker.LockedPackage{ID: "path", Name: "lib", Path: "../lib"}
	parent := func(deps map[string]string) checker.LockedPackage {
		return checker.LockedPackage{ID: "parent", Name: "parent", Path: "../parent", Dependencies: deps}
	}
	lock := func(direct map[string]string, packages ...checker.LockedPackage) checker.LockFile {
		return checker.LockFile{Version: 1, Root: "root", Packages: append([]checker.LockedPackage{{ID: "root", Dependencies: direct}}, packages...)}
	}
	old := lock(map[string]string{"lib": "p1"}, p1)
	withTransitive := lock(map[string]string{"parent": "parent"}, parent(map[string]string{"child": "p1"}), p1)
	for _, tc := range []struct {
		name          string
		before, after checker.LockFile
		want          string
	}{
		{"first lock", checker.LockFile{}, old, "+ lib  " + git + "@1111111 (requested v1)\n"},
		{"Git repin", old, lock(map[string]string{"lib": "p2"}, p2), "~ lib  1111111 -> 2222222\n"},
		{"Git to path", old, lock(map[string]string{"lib": "path"}, path), "~ lib  " + git + "@1111111 -> path ../lib\n"},
		{"alias rename", old, lock(map[string]string{"renamed": "p1"}, p1), "- lib  " + git + "@1111111\n+ renamed  " + git + "@1111111 (requested v1)\n"},
		{"transitive repin", withTransitive, lock(map[string]string{"parent": "parent"}, parent(map[string]string{"child": "p2"}), p2), "~ lib (transitive)  1111111 -> 2222222\n"},
		{"prune transitives", withTransitive, lock(nil), "- parent  path ../parent\n- lib (transitive)  " + git + "@1111111\n"},
		{"still reachable", lock(map[string]string{"parent": "parent", "lib": "p1"}, parent(map[string]string{"child": "p1"}), p1), withTransitive, "- lib  " + git + "@1111111\n"},
		{"unchanged", old, old, "No lock changes\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			printLockDiff(&out, tc.before, tc.after, false)
			if got := out.String(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPrintLockDiffColorsOnlyMarkers(t *testing.T) {
	before := checker.LockFile{Root: "root", Packages: []checker.LockedPackage{
		{ID: "root", Dependencies: map[string]string{"change": "old", "remove": "old"}},
		{ID: "old", Path: "../old"},
	}}
	after := checker.LockFile{Root: "root", Packages: []checker.LockedPackage{
		{ID: "root", Dependencies: map[string]string{"add": "new", "change": "new"}},
		{ID: "new", Path: "../new"},
	}}
	var out strings.Builder
	printLockDiff(&out, before, after, true)
	want := "\x1b[32m+\x1b[0m add  path ../new\n" +
		"\x1b[33m~\x1b[0m change  path ../old -> path ../new\n" +
		"\x1b[31m-\x1b[0m remove  path ../old\n"
	if got := out.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLockDiffRedactsGitCredentials(t *testing.T) {
	pkg := checker.LockedPackage{Git: "https://user:secret@git.example.org/lib.git?token=secret#secret", Commit: "abc1234def"}
	if got := lockPin(pkg, true); got != "https://git.example.org/lib.git@abc1234" {
		t.Fatalf("lock pin = %q", got)
	}
}

func TestDependencyCommandsReportAddAndRemove(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	repo := t.TempDir()
	writeTestFile(t, filepath.Join(repo, "ard.toml"), []byte("name = \"lib\"\nard = \">= 0.1.0\"\n"))
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "first")
	gitRun(t, repo, "tag", "v1")
	commit := gitRun(t, repo, "rev-parse", "HEAD")
	const source = "https://example.invalid/lib.git"
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+repo+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", source)

	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"))
	t.Chdir(root)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", source + "@v1", "as", "helper"}, "+ helper  " + source + "@" + shortCommit(commit) + " (requested v1)\n"},
		{[]string{"remove", "helper"}, "- helper  " + source + "@" + shortCommit(commit) + "\n"},
	} {
		out, stderr, err := runCLIForTest(t, tc.args...)
		if err != nil || stderr != "" || out != tc.want {
			t.Fatalf("%v: stdout=%q stderr=%q err=%v; want %q", tc.args, out, stderr, err, tc.want)
		}
	}
}
