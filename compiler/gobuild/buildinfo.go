package gobuild

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// The linker embeds build information between these markers, as the go
// command writes it (cmd/go/internal/modload.ModInfoData).
var (
	modInfoStart, _ = hex.DecodeString("3077af0c9274080241e1c107e6d618e6")
	modInfoEnd, _   = hex.DecodeString("f932433186182072008242104116d8f2")
)

// modInfoData frames info for the linker's modinfo line.
func modInfoData(info string) string {
	return string(modInfoStart) + info + string(modInfoEnd)
}

// debugModule converts a module from go list to its build information entry,
// as the go command does.
func debugModule(m *listModule) *debug.Module {
	version := m.Version
	if version == "" {
		version = "(devel)"
	}
	dm := &debug.Module{Path: m.Path, Version: version}
	if m.Replace != nil {
		dm.Replace = debugModule(m.Replace)
	} else if m.Version != "" {
		dm.Sum = m.Sum
	}
	return dm
}

// buildInfo returns what debug.ReadBuildInfo reports for the program: its
// main package and module, the modules it links, and the build's settings.
func buildInfo(plan *plan, settings []debug.BuildSetting) *debug.BuildInfo {
	main := plan.main
	info := &debug.BuildInfo{Path: main.ImportPath, Settings: settings}
	if main.Module != nil {
		info.Main = *debugModule(main.Module)
	}
	deps := map[module.Version]*debug.Module{}
	for _, p := range plan.packages {
		if p == main || p.Module == nil || p.Module.Path == info.Main.Path {
			continue
		}
		key := module.Version{Path: p.Module.Path, Version: p.Module.Version}
		if deps[key] == nil {
			deps[key] = debugModule(p.Module)
		}
	}
	keys := make([]module.Version, 0, len(deps))
	for key := range deps {
		keys = append(keys, key)
	}
	module.Sort(keys)
	for _, key := range keys {
		info.Deps = append(info.Deps, deps[key])
	}
	return info
}

// buildInfo is what the program's debug.ReadBuildInfo reports.
func (b *builder) buildInfo() (*debug.BuildInfo, error) {
	settings, err := b.buildSettings()
	if err != nil {
		return nil, err
	}
	return buildInfo(b.plan, settings), nil
}

// buildSettings lists the settings in the order the go command records them
// (cmd/go/internal/load.setBuildInfo).
func (b *builder) buildSettings() ([]debug.BuildSetting, error) {
	var settings []debug.BuildSetting
	add := func(key, value string) {
		settings = append(settings, debug.BuildSetting{Key: key, Value: value})
	}
	flags, env := b.flags, b.env
	if flags.asmflagsRaw != "" {
		add("-asmflags", flags.asmflagsRaw)
	}
	buildmode := flags.buildmode
	if buildmode == "default" {
		buildmode = "exe"
	}
	add("-buildmode", buildmode)
	add("-compiler", "gc")
	if flags.gcflagsRaw != "" {
		add("-gcflags", flags.gcflagsRaw)
	}
	if flags.ldflagsRaw != "" && !flags.trimpath {
		add("-ldflags", flags.ldflagsRaw)
	}
	if flags.race {
		add("-race", "true")
	}
	if len(flags.tags) > 0 {
		add("-tags", strings.Join(flags.tags, ","))
	}
	if flags.trimpath {
		add("-trimpath", "true")
	}
	if godebug := b.plan.main.DefaultGODEBUG; godebug != "" {
		add("DefaultGODEBUG", godebug)
	}
	cgo := env.CgoEnabled == "1"
	add("CGO_ENABLED", map[bool]string{true: "1", false: "0"}[cgo])
	if cgo && !flags.trimpath {
		// The go command records these as set, not with its defaults.
		for _, name := range []string{"CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS"} {
			add(name, lookupEnv(b.opts.Env, name))
		}
	}
	add("GOARCH", env.GOARCH)
	if env.GOEXPERIMENT != "" {
		add("GOEXPERIMENT", env.GOEXPERIMENT)
	}
	add("GOOS", env.GOOS)
	if key, value := env.archSetting(); key != "" && value != "" {
		add(key, value)
	}
	if flags.buildvcs != "false" && b.plan.main.Module != nil {
		vcs, err := vcsSettings(b.opts.Dir, b.plan.main.Module.Path, flags.buildvcs)
		if err != nil {
			return nil, err
		}
		settings = append(settings, vcs...)
	}
	return settings, nil
}

// lookupEnv returns the last value env gives name.
func lookupEnv(env []string, name string) string {
	value := ""
	for _, kv := range env {
		if key, v, ok := strings.Cut(kv, "="); ok && key == name {
			value = v
		}
	}
	return value
}

// vcsSettings stamps the Git state of the repository holding dir, as the go
// command does unless -buildvcs=false. It returns ErrUnsupported, for the go
// command to stamp or report, for anything but a plain Git checkout and for
// a module whose version the go command would derive from the repository's
// tags.
func vcsSettings(dir, mainModule, mode string) ([]debug.BuildSetting, error) {
	repoDir, kind, err := findRepository(dir)
	if err != nil || kind == "" {
		return nil, err
	}
	if kind != "git" {
		return nil, fmt.Errorf("%w: a %s repository", ErrUnsupported, kind)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		if mode == "auto" {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: -buildvcs=%s without git", ErrUnsupported, mode)
	}
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(git, args...)
		cmd.Dir = repoDir
		return cmd.Output()
	}
	status, err := run("status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("%w: git status: %v", ErrUnsupported, err)
	}
	uncommitted := len(status) > 0
	settings := []debug.BuildSetting{{Key: "vcs", Value: "git"}}
	// git log fails in a repository with no commits, which then has only
	// uncommitted files.
	out, err := run("-c", "log.showsignature=false", "log", "-1", "--format=%H:%ct")
	switch {
	case err != nil && !uncommitted:
		return nil, fmt.Errorf("%w: git log: %v", ErrUnsupported, err)
	case err == nil:
		rev, seconds, _ := strings.Cut(strings.TrimSpace(string(out)), ":")
		unix, perr := strconv.ParseInt(seconds, 10, 64)
		if rev == "" || perr != nil {
			return nil, fmt.Errorf("%w: unexpected git log output %q", ErrUnsupported, out)
		}
		settings = append(settings,
			debug.BuildSetting{Key: "vcs.revision", Value: rev},
			debug.BuildSetting{Key: "vcs.time", Value: time.Unix(unix, 0).UTC().Format(time.RFC3339Nano)},
		)
	}
	settings = append(settings, debug.BuildSetting{Key: "vcs.modified", Value: strconv.FormatBool(uncommitted)})

	// The go command versions the main module from the repository's tags
	// when the go.mod at the repository's root covers it.
	if data, err := os.ReadFile(filepath.Join(repoDir, "go.mod")); err == nil {
		if root := modfile.ModulePath(data); root != "" {
			if codeRoot, _, ok := module.SplitPathVersion(root); ok && (mainModule == codeRoot || strings.HasPrefix(mainModule, codeRoot+"/")) {
				return nil, fmt.Errorf("%w: a module versioned by its repository", ErrUnsupported)
			}
		}
	}
	return settings, nil
}

// vcsRoots are the files that mark a repository's root, in the order the go
// command looks for them (cmd/go/internal/vcs.vcsList).
var vcsRoots = []struct{ kind, marker string }{
	{"hg", ".hg"},
	{"git", ".git"},
	{"svn", ".svn"},
	{"bzr", ".bzr"},
	{"fossil", ".fossil"},
	{"fossil", "_FOSSIL_"},
}

// findRepository returns the innermost repository holding dir, and refuses,
// as the go command does, a repository inside one of another kind.
func findRepository(dir string) (string, string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	repoDir, kind := "", ""
	for {
		for _, root := range vcsRoots {
			if _, err := os.Stat(filepath.Join(dir, root.marker)); err != nil {
				continue
			}
			switch {
			case kind == "":
				repoDir, kind = dir, root.kind
			case kind == "git" && root.kind == "git":
			default:
				return "", "", fmt.Errorf("%w: %s in %q inside %s in %q", ErrUnsupported, kind, repoDir, root.kind, dir)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return repoDir, kind, nil
		}
		dir = parent
	}
}
