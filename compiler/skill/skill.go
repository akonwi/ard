// Package skill serves the Ard agent skill embedded in the CLI.
package skill

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

//go:generate cp ../../skills/ard/SKILL.md SKILL.md

// PublicURL is the canonical location when no source checkout is available.
const PublicURL = "https://github.com/akonwi/ard/blob/main/skills/ard/SKILL.md"

// Usage documents the skill command.
const Usage = `Usage: ard skill show [--path]

Print the Ard agent skill embedded in this binary.
With --path, print the skill file path in the current source checkout,
or the public URL when no checkout is found.

Examples:
  ard skill show
  ard skill show --path
`

//go:embed SKILL.md
var embedded string

// Run prints the embedded skill using process stdio.
func Run(args []string) int { return run(args, os.Stdout, os.Stderr) }

func run(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "--help" || args[0] == "-h")) {
		io.WriteString(out, Usage)
		return 0
	}
	if len(args) == 2 && args[0] == "show" && (args[1] == "--help" || args[1] == "-h") {
		io.WriteString(out, Usage)
		return 0
	}
	if args[0] != "show" {
		fmt.Fprintf(errOut, "unknown skill command: %s\n", args[0])
		return 1
	}
	showPath := false
	for _, arg := range args[1:] {
		if arg != "--path" || showPath {
			fmt.Fprintln(errOut, "skill show accepts only --path")
			return 1
		}
		showPath = true
	}
	if !showPath {
		io.WriteString(out, embedded)
		return 0
	}
	fmt.Fprintln(out, location())
	return 0
}

func location() string {
	dir, err := os.Getwd()
	if err != nil {
		return PublicURL
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	for {
		candidate := filepath.Join(dir, "skills", "ard", "SKILL.md")
		if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return PublicURL
		}
		dir = parent
	}
}
