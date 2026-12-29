package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// Extra path segments after github.com/owner/repo name the package's
// directory in the repository (ADR 0095).
func TestDependencyFromAddSpecGitHubDirectory(t *testing.T) {
	dep, err := dependencyFromAddSpec("github.com/akonwi/ard/compiler@v0.53.0")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec: %v", err)
	}
	if dep.Git != "https://github.com/akonwi/ard.git" || dep.Dir != "compiler" || dep.Tag != "v0.53.0" || dep.Alias != "compiler" {
		t.Fatalf("dep = %#v", dep)
	}
	dep, err = dependencyFromAddSpec("github.com/akonwi/ard/pkgs/one/@76f7c1b")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec nested: %v", err)
	}
	if dep.Dir != "pkgs/one" || dep.Alias != "one" || dep.Commit != "76f7c1b" {
		t.Fatalf("nested dep = %#v", dep)
	}
	if _, err := dependencyFromAddSpec("github.com/akonwi/ard/../x@v1"); err == nil || !strings.Contains(err.Error(), "inside the repository") {
		t.Fatalf("escaping directory error = %v", err)
	}
}

func TestDependencyManifestEntryWritesDirectory(t *testing.T) {
	got := dependencyManifestEntry(checker.DependencyInfo{Alias: "compiler", Git: "https://github.com/akonwi/ard.git", Tag: "v1", Dir: "compiler"})
	want := `compiler = { git = "https://github.com/akonwi/ard.git", tag = "v1", dir = "compiler" }`
	if got != want {
		t.Fatalf("entry = %s, want %s", got, want)
	}
}

// Packages in other directories of the same repository are other
// dependencies, so adding one does not replace them.
func TestDependencyAliasesForGitMatchDirectory(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies]\n" +
		"one = { git = \"https://github.com/akonwi/mono.git\", commit = \"abc1234\", dir = \"pkgs/one\" }\n" +
		"old_one = { git = \"git@github.com:akonwi/mono.git\", commit = \"abc1234\", dir = \"pkgs/one\" }\n" +
		"two = { git = \"https://github.com/akonwi/mono.git\", commit = \"abc1234\", dir = \"pkgs/two\" }\n"
	if err := os.WriteFile(manifest, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	aliases, err := dependencyAliasesForGitInManifest(manifest, "https://github.com/akonwi/mono", "pkgs/one", "one")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 1 || aliases[0] != "old_one" {
		t.Fatalf("aliases = %#v, want [old_one]", aliases)
	}
	deps := map[string]checker.DependencyInfo{
		"old_one": {Alias: "old_one", Git: "https://github.com/akonwi/mono", Dir: "pkgs/one"},
		"two":     {Alias: "two", Git: "https://github.com/akonwi/mono", Dir: "pkgs/two"},
	}
	if aliases := dependencyAliasesForGit(deps, "https://github.com/akonwi/mono.git", "pkgs/one", "one"); len(aliases) != 1 || aliases[0] != "old_one" {
		t.Fatalf("aliases = %#v, want [old_one]", aliases)
	}
}

func TestLockDiffShowsPackageDirectory(t *testing.T) {
	before := checker.LockFile{Root: "root", Packages: []checker.LockedPackage{
		{ID: "root", Dependencies: map[string]string{"one": "a"}},
		{ID: "a", Name: "one", Git: "https://github.com/akonwi/mono.git", Commit: "1111111aaaa", Dir: "pkgs/one"},
	}}
	after := checker.LockFile{Root: "root", Packages: []checker.LockedPackage{
		{ID: "root", Dependencies: map[string]string{"one": "b"}},
		{ID: "b", Name: "one", Git: "https://github.com/akonwi/mono.git", Commit: "1111111aaaa", Dir: "pkgs/uno"},
	}}
	var out strings.Builder
	printLockDiff(&out, before, after, false)
	want := "~ one  https://github.com/akonwi/mono.git/pkgs/one@1111111 -> https://github.com/akonwi/mono.git/pkgs/uno@1111111\n"
	if out.String() != want {
		t.Fatalf("diff = %q, want %q", out.String(), want)
	}
}

// `ard update` rewrites the manifest entries of packages in one repository
// with the new commit and keeps each package's directory.
func TestRunUpdateCommandKeepsPackageDirectories(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	workspace := t.TempDir()
	repo := filepath.Join(workspace, "mono")
	for _, name := range []string{"greet", "shout"} {
		dir := filepath.Join(repo, "pkgs", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "ard.toml"), []byte("name = \""+name+"\"\nard = \">= 0.1.0\"\n"), 0o644)
		os.WriteFile(filepath.Join(dir, name+".ard"), []byte("fn value() Int { 1 }\n"), 0o644)
	}
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	gitRun(t, repo, "tag", "v1")
	c1 := gitRun(t, repo, "rev-parse", "HEAD")

	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\n" +
		"greet = { git = \"" + repo + "\", tag = \"v1\", dir = \"pkgs/greet\" }\n" +
		"shout = { git = \"" + repo + "\", tag = \"v1\", dir = \"pkgs/shout\" }\n"
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte(manifest), 0o644)

	os.WriteFile(filepath.Join(repo, "pkgs", "greet", "greet.ard"), []byte("fn value() Int { 2 }\n"), 0o644)
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "two")
	c2 := gitRun(t, repo, "rev-parse", "HEAD")
	if c1 == c2 {
		t.Fatal("expected a distinct second commit")
	}

	t.Chdir(root)
	if _, stderr, err := runCLIForTest(t, "update"); err != nil || stderr != "" {
		t.Fatalf("update: stderr=%q err=%v", stderr, err)
	}
	data, _ := os.ReadFile(filepath.Join(root, "ard.toml"))
	for _, name := range []string{"greet", "shout"} {
		want := name + " = { git = \"" + repo + "\", commit = \"" + c2 + "\", dir = \"pkgs/" + name + "\" }"
		if !strings.Contains(string(data), want) {
			t.Fatalf("manifest missing %s:\n%s", want, data)
		}
	}
	if _, stderr, err := runCLIForTest(t, "deps", "verify"); err != nil {
		t.Fatalf("deps verify after update: stderr=%q err=%v", stderr, err)
	}
}

// Adding one package of a repository at another ref moves the other packages
// of that repository with it, in ard.toml as well as ard.lock, because a lock
// pins one commit per repository.
func TestAddGitDependencyMovesPackagesInSameRepository(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	workspace := t.TempDir()
	repo := filepath.Join(workspace, "mono")
	for _, name := range []string{"greet", "shout"} {
		dir := filepath.Join(repo, "pkgs", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "ard.toml"), []byte("name = \""+name+"\"\nard = \">= 0.1.0\"\n"), 0o644)
		os.WriteFile(filepath.Join(dir, name+".ard"), []byte("fn value() Int { 1 }\n"), 0o644)
	}
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	gitRun(t, repo, "tag", "v1")
	os.WriteFile(filepath.Join(repo, "pkgs", "greet", "greet.ard"), []byte("fn value() Int { 2 }\n"), 0o644)
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "two")
	gitRun(t, repo, "tag", "v2")

	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nother = { path = \"../other\" }\n"), 0o644)
	if err := os.MkdirAll(filepath.Join(workspace, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(workspace, "other", "ard.toml"), []byte("name = \"other\"\nard = \">= 0.1.0\"\n"), 0o644)
	t.Chdir(root)

	for _, dep := range []checker.DependencyInfo{
		{Alias: "greet", Git: repo, Tag: "v1", Dir: "pkgs/greet"},
		{Alias: "shout", Git: repo, Tag: "v1", Dir: "pkgs/shout"},
		{Alias: "greet", Git: repo, Tag: "v2", Dir: "pkgs/greet"},
	} {
		if err := addGitDependency(dep, ""); err != nil {
			t.Fatalf("add %s@%s: %v", dep.Dir, dep.Tag, err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(root, "ard.toml"))
	for _, name := range []string{"greet", "shout"} {
		want := name + " = { git = \"" + repo + "\", tag = \"v2\", dir = \"pkgs/" + name + "\" }"
		if !strings.Contains(string(data), want) {
			t.Fatalf("manifest missing %s:\n%s", want, data)
		}
	}
	if !strings.Contains(string(data), "other = { path = \"../other\" }") {
		t.Fatalf("manifest lost the path dependency:\n%s", data)
	}
	if err := checker.VerifyDependencies(root); err != nil {
		t.Fatalf("verify after add: %v", err)
	}
}

// --dir names the package directory for any Git source.
func TestDependencyFromAddArgsDirFlag(t *testing.T) {
	cases := []struct {
		args            []string
		git, dir, alias string
		aliasOverride   string
	}{
		{[]string{"https://git.example.com/mono.git@v1", "--dir", "pkgs/greet"}, "https://git.example.com/mono.git", "pkgs/greet", "greet", ""},
		{[]string{"--dir=pkgs/greet/", "git@git.example.com:mono.git@v1", "as", "hi"}, "git@git.example.com:mono.git", "pkgs/greet", "greet", "hi"},
		{[]string{"https://git.example.com/mono.git@v1", "as", "hi", "--dir", "./pkgs/greet"}, "https://git.example.com/mono.git", "pkgs/greet", "greet", "hi"},
		{[]string{"github.com/akonwi/ard@v1", "--dir", "compiler"}, "https://github.com/akonwi/ard.git", "compiler", "compiler", ""},
		{[]string{"github.com/akonwi/ard/compiler@v1"}, "https://github.com/akonwi/ard.git", "compiler", "compiler", ""},
	}
	for _, tc := range cases {
		dep, aliasOverride, err := dependencyFromAddArgs(tc.args)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		if dep.Git != tc.git || dep.Dir != tc.dir || dep.Alias != tc.alias || dep.Tag != "v1" || aliasOverride != tc.aliasOverride {
			t.Errorf("%v: dep = %+v, alias override %q", tc.args, dep, aliasOverride)
		}
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"https://git.example.com/mono.git@v1", "--dir"}, "usage: ard add"},
		{[]string{"https://git.example.com/mono.git@v1", "--dir", "a", "--dir", "b"}, "usage: ard add"},
		{[]string{"https://git.example.com/mono.git@v1", "--dir", "../x"}, "inside the repository"},
		{[]string{"github.com/akonwi/ard/compiler@v1", "--dir", "compiler"}, "both in the source and with --dir"},
		{[]string{"https://git.example.com/mono.git@v1", "--verbose"}, "usage: ard add"},
	} {
		if _, _, err := dependencyFromAddArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: error = %v, want it to mention %q", tc.args, err, tc.want)
		}
	}
}
