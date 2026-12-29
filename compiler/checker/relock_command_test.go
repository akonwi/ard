package checker

import "testing"

// The fix suggested for a drifted package in a directory of a GitHub
// repository adds that package again, not the repository root.
func TestRelockGitCommandNamesPackageDirectory(t *testing.T) {
	cases := []struct {
		dep  DependencyInfo
		want string
	}{
		{DependencyInfo{Alias: "compiler", Name: "compiler", Git: "https://github.com/akonwi/ard.git", Tag: "v1", Dir: "compiler"}, "ard add github.com/akonwi/ard/compiler@v1"},
		{DependencyInfo{Alias: "c", Name: "compiler", Git: "git@github.com:akonwi/ard.git", Commit: "abc1234", Dir: "compiler"}, "ard add github.com/akonwi/ard/compiler@abc1234 as c"},
		{DependencyInfo{Alias: "cooper", Name: "cooper", Git: "https://github.com/akonwi/cooper.git", Tag: "v1"}, "ard add https://github.com/akonwi/cooper.git@v1"},
	}
	for _, tc := range cases {
		if got := relockGitCommand(tc.dep); got != tc.want {
			t.Errorf("relockGitCommand(%+v) = %q, want %q", tc.dep, got, tc.want)
		}
	}
}

// Other hosts name the directory with --dir.
func TestRelockGitCommandNamesDirectoryWithFlag(t *testing.T) {
	dep := DependencyInfo{Alias: "greet", Name: "greet", Git: "https://git.example.com/mono.git", Tag: "v1", Dir: "pkgs/greet"}
	if got, want := relockGitCommand(dep), "ard add https://git.example.com/mono.git@v1 --dir pkgs/greet"; got != want {
		t.Fatalf("relockGitCommand = %q, want %q", got, want)
	}
}
