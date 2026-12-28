package gobuild

import (
	"bufio"
	"context"
	"go/build/constraint"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/toolchain"
)

// loadGraph returns what `go env` and `go list -deps` report for opts, from
// the cache when the inputs are unchanged. ranGo counts the go command runs.
// A failed `go list` is returned as listErr, with the environment it read,
// so the caller can still report flags it does not support; err is any other
// failure.
func loadGraph(ctx context.Context, tc toolchain.Toolchain, opts Options, cache archiveCache, files *fileHashes) (record graphRecord, key string, ranGo int, listErr error, err error) {
	key, err = graphKey(tc, opts, files)
	if err != nil {
		return graphRecord{}, "", 0, nil, err
	}
	if cache.readRecord("graphs", key, &record) && watchedUnchanged(opts.Dir, record, files) {
		return record, key, 0, nil, nil
	}
	record = graphRecord{}
	var envErr error
	envDone := make(chan struct{})
	go func() {
		defer close(envDone)
		record.Env, envErr = readGoEnv(ctx, tc, opts.Dir, opts.Env)
	}()
	listArgs := append(append([]string{"-deps", "-json=" + listFields}, opts.Args...), ".")
	record.Packages, listErr = goList(ctx, tc, opts.Dir, opts.Env, opts.Stderr, listArgs...)
	<-envDone
	if envErr != nil {
		return graphRecord{}, key, 1, nil, envErr
	}
	if listErr == nil {
		if record.Watched, err = watchedInputs(opts.Dir, record.Packages, files); err != nil {
			return graphRecord{}, key, 1, nil, err
		}
		cache.writeRecord("graphs", key, record)
	}
	return record, key, 1, listErr, nil
}

// CgoUse is which packages need cgo in a program.
type CgoUse struct {
	// Packages are the packages outside Go's standard library with cgo
	// files, sorted.
	Packages []string
	// CXX are those of Packages with C++ files, which the C++ compiler
	// builds and the go command links with.
	CXX []string
	// Constrained are the other packages outside the standard library
	// whose Go files depend on the cgo build tag, so cgo changes what they
	// contain though they do not call C.
	Constrained []string
}

// Needed reports whether turning cgo off would change the program, outside
// the standard library, whose packages have pure Go versions.
func (u CgoUse) Needed() bool {
	return len(u.Packages) > 0 || len(u.Constrained) > 0
}

// NeedsCgo reports which packages outside Go's standard library have cgo
// files in the program opts describes, as the go command sees it with cgo
// on, whatever opts.Env says about cgo (ADR 0091). Standard library packages
// with cgo files, such as net, have pure Go versions and do not count. The
// answer comes from the same cache as Build's package graph, so the go
// command runs only when the inputs change; with no opts.CacheDir it runs
// every time and nothing is written.
func NeedsCgo(ctx context.Context, opts Options) (CgoUse, error) {
	use, _, err := needsCgo(ctx, opts)
	return use, err
}

func needsCgo(ctx context.Context, opts Options) (CgoUse, int, error) {
	tc, err := toolchain.Current()
	if err != nil {
		return CgoUse{}, 0, err
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	if opts.Dir, err = filepath.Abs(opts.Dir); err != nil {
		return CgoUse{}, 0, err
	}
	env := make([]string, 0, len(opts.Env)+1)
	for _, kv := range opts.Env {
		if !strings.HasPrefix(kv, "CGO_ENABLED=") {
			env = append(env, kv)
		}
	}
	opts.Env = append(env, "CGO_ENABLED=1")

	cache := archiveCache{dir: opts.CacheDir}
	files := loadFileHashes(cache, opts.Dir)
	defer files.save()
	record, key, ranGo, listErr, err := loadGraph(ctx, tc, opts, cache, files)
	if err != nil {
		return CgoUse{}, ranGo, err
	}
	if listErr != nil {
		return CgoUse{}, ranGo, listErr
	}
	var use CgoUse
	if ranGo == 0 && cache.readRecord("cgo", key, &use) {
		return use, 0, nil
	}
	for _, pkg := range record.Packages {
		switch {
		case pkg.Standard:
		case len(pkg.CgoFiles) > 0:
			use.Packages = append(use.Packages, pkg.ImportPath)
			if len(pkg.CXXFiles) > 0 {
				use.CXX = append(use.CXX, pkg.ImportPath)
			}
		case cgoConstrained(pkg):
			use.Constrained = append(use.Constrained, pkg.ImportPath)
		}
	}
	sort.Strings(use.Packages)
	sort.Strings(use.CXX)
	sort.Strings(use.Constrained)
	cache.writeRecord("cgo", key, use)
	return use, ranGo, nil
}

// cgoConstrained reports whether a build constraint in any of pkg's Go
// files, included or not, names the cgo tag.
func cgoConstrained(pkg *listPackage) bool {
	return ConstrainedOnCgo(pkg.Dir, append(append([]string(nil), pkg.GoFiles...), pkg.IgnoredGoFiles...))
}

// ConstrainedOnCgo reports whether the build constraints of any of the Go
// files named, in dir, name the cgo tag, so that whether cgo is on changes
// which of them a package has.
func ConstrainedOnCgo(dir string, files []string) bool {
	for _, name := range files {
		if strings.HasSuffix(name, ".go") && constraintNamesCgo(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// constraintNamesCgo reports whether the build constraints of the Go file
// at path, which come before its package clause, name the cgo tag.
func constraintNamesCgo(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "package ") {
			return false
		}
		if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err == nil && namesTag(expr, "cgo") {
			return true
		}
	}
	return false
}

func namesTag(expr constraint.Expr, tag string) bool {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		return e.Tag == tag
	case *constraint.NotExpr:
		return namesTag(e.X, tag)
	case *constraint.AndExpr:
		return namesTag(e.X, tag) || namesTag(e.Y, tag)
	case *constraint.OrExpr:
		return namesTag(e.X, tag) || namesTag(e.Y, tag)
	}
	return false
}
