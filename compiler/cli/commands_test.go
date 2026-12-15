package cli

import (
	"strings"
	"testing"
)

func TestCommandHelp(t *testing.T) {
	for _, args := range [][]string{{"check", "--help"}, {"help", "check"}} {
		out, stderr, err := runCLIForTest(t, args...)
		if err != nil || stderr != "" || !strings.Contains(out, "Usage: ard check") || !strings.Contains(out, "ard check --all-platforms main.ard") || strings.Contains(out, "Dependencies") {
			t.Fatalf("%v: %v\nstdout: %s\nstderr: %s", args, err, out, stderr)
		}
	}
}

func TestCommandSuggestionAndCheckHint(t *testing.T) {
	for _, test := range []struct {
		cmd  []string
		want string
	}{
		{[]string{"chek"}, "Did you mean"},
		{[]string{"--bad=x", "version"}, "before options"},
		{[]string{"--bad=x", "deps", "verify"}, "before options"},
		{[]string{"deps", "--bad=x", "verify"}, "before options"},
		{[]string{"check"}, "hint: run `ard check --help` for usage and examples"},
	} {
		out, stderr, err := runCLIForTest(t, test.cmd...)
		if cliExitCode(t, err) != 1 || out != "" || !strings.Contains(stderr, test.want) {
			t.Fatalf("%v: %v\nstdout: %s\nstderr: %s", test.cmd, err, out, stderr)
		}
	}
}
