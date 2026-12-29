package cli

import (
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/akonwi/ard/compiler/checker"
)

type lockedGraph struct {
	direct   map[string]string
	packages map[string]checker.LockedPackage
}

func reachableLock(lock checker.LockFile) lockedGraph {
	byID := make(map[string]checker.LockedPackage, len(lock.Packages))
	for _, pkg := range lock.Packages {
		byID[pkg.ID] = pkg
	}
	graph := lockedGraph{byID[lock.Root].Dependencies, map[string]checker.LockedPackage{}}
	var visit func(string)
	visit = func(id string) {
		pkg, ok := byID[id]
		if _, seen := graph.packages[id]; seen || !ok || id == lock.Root {
			return
		}
		graph.packages[id] = pkg
		for _, child := range pkg.Dependencies {
			visit(child)
		}
	}
	for _, id := range graph.direct {
		visit(id)
	}
	return graph
}

func lockSource(pkg checker.LockedPackage) string {
	if pkg.Git != "" {
		return "git " + checker.CanonicalGitSource(pkg.Git) + inDir(pkg.Dir)
	}
	return "path " + pkg.Path
}

func lockPin(pkg checker.LockedPackage, withSource bool) string {
	if pkg.Git == "" {
		return lockSource(pkg)
	}
	if withSource {
		source := checker.CanonicalGitSource(pkg.Git)
		if parsed, err := url.Parse(source); err == nil && parsed.Host != "" {
			parsed.User = nil
			parsed.RawQuery, parsed.Fragment, parsed.RawFragment = "", "", ""
			parsed.ForceQuery = false
			source = parsed.String()
		}
		return source + inDir(pkg.Dir) + "@" + shortCommit(pkg.Commit)
	}
	return shortCommit(pkg.Commit)
}

// inDir appends a Git package's directory to its repository's source.
func inDir(dir string) string {
	if dir == "" {
		return ""
	}
	return "/" + dir
}

func lockPinChange(a, b checker.LockedPackage) string {
	withSource := lockSource(a) != lockSource(b)
	old, newPin := lockPin(a, withSource), lockPin(b, withSource)
	if old == newPin && a.Commit != b.Commit {
		old, newPin = a.Commit, b.Commit
	}
	if old == newPin {
		return newPin + " (source changed)"
	}
	return old + " -> " + newPin
}

func printLockDiff(w io.Writer, before, after checker.LockFile, color bool) {
	old, newGraph := reachableLock(before), reachableLock(after)
	aliases := maps.Clone(newGraph.direct)
	if aliases == nil {
		aliases = map[string]string{}
	}
	maps.Copy(aliases, old.direct)
	changed := false
	line := func(mark, label, detail string) {
		changed = true
		if color {
			switch mark {
			case "+":
				mark = "\x1b[32m+\x1b[0m"
			case "~":
				mark = "\x1b[33m~\x1b[0m"
			case "-":
				mark = "\x1b[31m-\x1b[0m"
			}
		}
		fmt.Fprintf(w, "%s %s  %s\n", mark, printableLockText(label), printableLockText(detail))
	}
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		a, had := old.packages[old.direct[alias]]
		b, has := newGraph.packages[newGraph.direct[alias]]
		switch {
		case !had && has:
			detail := lockPin(b, true)
			if b.Requested != "" && b.Requested != b.Commit {
				detail += " (requested " + b.Requested + ")"
			}
			line("+", alias, detail)
		case had && !has:
			line("-", alias, lockPin(a, true))
		case had && has && (lockSource(a) != lockSource(b) || a.Commit != b.Commit):
			line("~", alias, lockPinChange(a, b))
		}
	}

	// Direct changes already have a line. Only compare transitive pins that
	// actually entered or left the graph, not ones that remain shared.
	removed := transitivePinChanges(old, newGraph)
	added := transitivePinChanges(newGraph, old)
	sources := maps.Clone(added)
	maps.Copy(sources, removed)
	for _, source := range slices.Sorted(maps.Keys(sources)) {
		a, b := removed[source], added[source]
		if len(a) == 1 && len(b) == 1 {
			line("~", b[0].Name+" (transitive)", lockPinChange(a[0], b[0]))
			continue
		}
		for _, pkg := range a {
			line("-", pkg.Name+" (transitive)", lockPin(pkg, true))
		}
		for _, pkg := range b {
			line("+", pkg.Name+" (transitive)", lockPin(pkg, true))
		}
	}
	if !changed {
		if before.Root != after.Root || before.Version != after.Version || !maps.Equal(old.direct, newGraph.direct) || !maps.EqualFunc(old.packages, newGraph.packages, sameLockedPackage) {
			fmt.Fprintln(w, "Updated ard.lock")
		} else {
			fmt.Fprintln(w, "No lock changes")
		}
	}
}

func sameLockedPackage(a, b checker.LockedPackage) bool {
	return a.Name == b.Name && a.Path == b.Path && a.Git == b.Git && a.Commit == b.Commit &&
		a.Dir == b.Dir && a.Requested == b.Requested && a.Integrity == b.Integrity && maps.Equal(a.Dependencies, b.Dependencies)
}

func transitivePinChanges(from, to lockedGraph) map[string][]checker.LockedPackage {
	direct := map[string]bool{}
	for _, id := range from.direct {
		direct[id] = true
	}
	changes := map[string][]checker.LockedPackage{}
	for _, id := range slices.Sorted(maps.Keys(from.packages)) {
		if _, exists := to.packages[id]; exists || direct[id] {
			continue
		}
		pkg := from.packages[id]
		source := lockSource(pkg)
		changes[source] = append(changes[source], pkg)
	}
	return changes
}

func printableLockText(text string) string {
	if strings.IndexFunc(text, func(r rune) bool { return !strconv.IsPrint(r) }) >= 0 {
		return strconv.Quote(text)
	}
	return text
}

func reportLockChanges(root string, before checker.LockFile) error {
	after, _, err := checker.ReadDependencyLock(root)
	if err != nil {
		return err
	}
	_, noColor := os.LookupEnv("NO_COLOR")
	color := !noColor && os.Getenv("CI") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stdout.Fd()))
	printLockDiff(os.Stdout, before, after, color)
	return nil
}
