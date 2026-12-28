package gobuild

import (
	"context"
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
	record, _, ranGo, listErr, err := loadGraph(ctx, tc, opts, cache, files)
	if err != nil {
		return CgoUse{}, ranGo, err
	}
	if listErr != nil {
		return CgoUse{}, ranGo, listErr
	}
	var use CgoUse
	for _, pkg := range record.Packages {
		if !pkg.Standard && len(pkg.CgoFiles) > 0 {
			use.Packages = append(use.Packages, pkg.ImportPath)
			if len(pkg.CXXFiles) > 0 {
				use.CXX = append(use.CXX, pkg.ImportPath)
			}
		}
	}
	sort.Strings(use.Packages)
	sort.Strings(use.CXX)
	return use, ranGo, nil
}
