package gotarget

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/toolchain"
	"github.com/akonwi/ard/compiler/version"
	"golang.org/x/mod/modfile"
)

const (
	runCacheFormatVersion         = "ard-run-cache-v2"
	defaultRunCacheMaxBytes int64 = 512 * 1024 * 1024
	defaultRunCacheMaxAge         = 30 * 24 * time.Hour
	runCacheTempStaleAge          = time.Hour
)

// runCacheBuildFunc is the build hook used on cache misses; tests may override
// it to count builds without changing production behavior.
var runCacheBuildFunc = buildGeneratedProgram

// RunCacheDir returns the directory storing content-addressed `ard run`
// binaries under Ard's user cache directory.
func RunCacheDir() string {
	return filepath.Join(checker.ArdCacheDir(), "run")
}

// CleanRunCache removes all cached `ard run` binaries.
func CleanRunCache() error {
	return os.RemoveAll(RunCacheDir())
}

type goBuildEnv struct {
	GoVersion    string `json:"GOVERSION"`
	GOOS         string `json:"GOOS"`
	GOARCH       string `json:"GOARCH"`
	CgoEnabled   string `json:"CGO_ENABLED"`
	GoFlags      string `json:"GOFLAGS"`
	GoExperiment string `json:"GOEXPERIMENT"`
	GoWork       string `json:"GOWORK"`
	GoARM        string `json:"GOARM"`
	GoAMD64      string `json:"GOAMD64"`
	Go386        string `json:"GO386"`
	GoARM64      string `json:"GOARM64"`
	GoMIPS       string `json:"GOMIPS"`
	GoMIPS64     string `json:"GOMIPS64"`
	GoPPC64      string `json:"GOPPC64"`
	GoRISCV64    string `json:"GORISCV64"`
	GoWASM       string `json:"GOWASM"`
	CC           string `json:"CC"`
	CXX          string `json:"CXX"`
	CgoCFLAGS    string `json:"CGO_CFLAGS"`
	CgoCPPFLAGS  string `json:"CGO_CPPFLAGS"`
	CgoCXXFLAGS  string `json:"CGO_CXXFLAGS"`
	CgoFFLAGS    string `json:"CGO_FFLAGS"`
	CgoLDFLAGS   string `json:"CGO_LDFLAGS"`
}

func readGoBuildEnv(dir string, env []string) (goBuildEnv, error) {
	cmd, err := toolchain.GoCommand(dir, env, "env", "-json",
		"GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOEXPERIMENT", "GOWORK",
		"GOARM", "GOAMD64", "GO386", "GOARM64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM",
		"CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_FFLAGS", "CGO_LDFLAGS",
	)
	if err != nil {
		return goBuildEnv{}, err
	}
	out, err := cmd.Output()
	if err != nil {
		return goBuildEnv{}, fmt.Errorf("read go env: %w", err)
	}
	var parsed goBuildEnv
	if err := json.Unmarshal(out, &parsed); err != nil {
		return goBuildEnv{}, fmt.Errorf("parse go env: %w", err)
	}
	parsed.GoFlags = strings.TrimSpace(parsed.GoFlags)
	return parsed, nil
}

var (
	compilerIdentityOnce  sync.Once
	compilerIdentityValue string
)

func compilerCacheIdentity() string {
	compilerIdentityOnce.Do(func() {
		var b strings.Builder
		b.WriteString("version=")
		b.WriteString(version.Get())
		if bi, ok := debug.ReadBuildInfo(); ok {
			b.WriteString(";go=")
			b.WriteString(bi.GoVersion)
			for _, setting := range bi.Settings {
				switch setting.Key {
				case "vcs.revision", "vcs.time", "vcs.modified":
					b.WriteByte(';')
					b.WriteString(setting.Key)
					b.WriteByte('=')
					b.WriteString(setting.Value)
				}
			}
		}
		compilerIdentityValue = b.String()
	})
	return compilerIdentityValue
}

func runCacheEntryName(key string) string {
	if runtime.GOOS == "windows" {
		return key + ".exe"
	}
	return key
}

func buildOrRestoreRunBinary(workspaceDir string, binaryPath string, opts goBuildOptions) error {
	resolved, err := resolveToolEnv(workspaceDir, opts)
	if err != nil {
		return err
	}
	opts = resolved
	env, err := readGoBuildEnv(workspaceDir, goToolEnv(opts))
	if err != nil {
		return runCacheBuildFunc(workspaceDir, binaryPath, opts)
	}
	opts.goflags = env.GoFlags
	opts.goflagsKnown = true

	key, err := computeRunCacheKey(workspaceDir, opts, env, compilerCacheIdentity())
	if err != nil {
		return runCacheBuildFunc(workspaceDir, binaryPath, opts)
	}

	cacheDir := RunCacheDir()
	entryName := runCacheEntryName(key)
	cachedPath := filepath.Join(cacheDir, entryName)

	if info, statErr := os.Stat(cachedPath); statErr == nil && info.Mode().IsRegular() {
		now := time.Now()
		_ = os.Chtimes(cachedPath, now, now)
		if err := materializeCachedBinary(cachedPath, binaryPath); err == nil {
			return nil
		}
	}

	if err := runCacheBuildFunc(workspaceDir, binaryPath, opts); err != nil {
		return err
	}

	// Best-effort cache write: if the cache directory is unwritable, the build
	// already succeeded at binaryPath and `ard run` should still execute it.
	_ = storeCachedBinary(cacheDir, entryName, binaryPath)
	return nil
}

func computeRunCacheKey(workspaceDir string, opts goBuildOptions, env goBuildEnv, compilerIdentity string) (string, error) {
	h := sha256.New()
	writeKV := func(k, v string) {
		fmt.Fprintf(h, "%d:%s=%d:%s\n", len(k), k, len(v), v)
	}

	writeKV("format", runCacheFormatVersion)
	writeKV("compiler", compilerIdentity)
	writeKV("workspace_dir", filepath.Clean(workspaceDir))

	// Effective build options and go build command line.
	writeKV("opt.release", fmt.Sprintf("%t", opts.release))
	writeKV("opt.race", fmt.Sprintf("%t", opts.race))
	writeKV("opt.tags", strings.Join(opts.tags, ","))
	writeKV("opt.trimpath", opts.trimpath)
	writeKV("opt.goflags", opts.goflags)
	writeKV("opt.platform.os", opts.platform.OS)
	writeKV("opt.platform.arch", opts.platform.Arch)
	writeKV("opt.platform.simulator", fmt.Sprintf("%t", opts.platform.Simulator))
	writeKV("build.args", strings.Join(goBuildArgs("<output>", opts), "\x00"))

	// Effective Go toolchain environment.
	writeKV("env.GOVERSION", env.GoVersion)
	writeKV("env.GOOS", env.GOOS)
	writeKV("env.GOARCH", env.GOARCH)
	writeKV("env.CGO_ENABLED", env.CgoEnabled)
	writeKV("env.GOFLAGS", env.GoFlags)
	writeKV("env.GOEXPERIMENT", env.GoExperiment)
	writeKV("env.GOWORK", env.GoWork)
	writeKV("env.GOARM", env.GoARM)
	writeKV("env.GOAMD64", env.GoAMD64)
	writeKV("env.GO386", env.Go386)
	writeKV("env.GOARM64", env.GoARM64)
	writeKV("env.GOMIPS", env.GoMIPS)
	writeKV("env.GOMIPS64", env.GoMIPS64)
	writeKV("env.GOPPC64", env.GoPPC64)
	writeKV("env.GORISCV64", env.GoRISCV64)
	writeKV("env.GOWASM", env.GoWASM)
	writeKV("env.CC", env.CC)
	writeKV("env.CXX", env.CXX)
	// The programs those commands run, which change without the commands
	// changing when PATH, a link or the selected Xcode does.
	writeKV("tool.CC", ctoolchain.CommandIdentity(env.CC))
	writeKV("tool.CXX", ctoolchain.CommandIdentity(env.CXX))
	writeKV("env.CGO_CFLAGS", env.CgoCFLAGS)
	writeKV("env.CGO_CPPFLAGS", env.CgoCPPFLAGS)
	writeKV("env.CGO_CXXFLAGS", env.CgoCXXFLAGS)
	writeKV("env.CGO_FFLAGS", env.CgoFFLAGS)
	writeKV("env.CGO_LDFLAGS", env.CgoLDFLAGS)

	// Hash all generated workspace files (excluding .bin).
	if err := hashDirectoryTree(h, "workspace", workspaceDir, true); err != nil {
		return "", err
	}

	// Hash any local directories referenced by go.mod replace directives (and
	// go.work if active) so edits to local Go dependencies invalidate the cache.
	localDirs, err := collectLocalGoInputDirs(workspaceDir, env.GoWork, env.GoFlags, h)
	if err != nil {
		return "", err
	}
	for _, dir := range localDirs {
		if err := hashDirectoryTree(h, "local:"+dir, dir, false); err != nil {
			return "", err
		}
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// collectLocalGoInputDirs returns the local directories the build reads
// through replace directives in its go.mod (or the -modfile GOFLAGS names)
// and in go.work, hashing the go.work and an alternate modfile into h.
func collectLocalGoInputDirs(workspaceDir string, goWork string, goFlags string, h hash.Hash) ([]string, error) {
	seen := map[string]bool{}
	var dirs []string
	addDir := func(baseDir, rawPath string) {
		if rawPath == "" {
			return
		}
		target := rawPath
		if !filepath.IsAbs(target) {
			target = filepath.Join(baseDir, target)
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			return
		}
		seen[abs] = true
		dirs = append(dirs, abs)
	}

	goModPath := filepath.Join(workspaceDir, "go.mod")
	if alternate := goflagsModfile(goFlags); alternate != "" {
		goModPath = alternate
		if !filepath.IsAbs(goModPath) {
			goModPath = filepath.Join(workspaceDir, goModPath)
		}
		// Outside the workspace, so not hashed with it.
		for _, path := range []string{goModPath, strings.TrimSuffix(goModPath, ".mod") + ".sum"} {
			data, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			fmt.Fprintf(h, "modfile %d %s %d\n", len(path), path, len(data))
			_, _ = h.Write(data)
		}
	}
	if data, err := os.ReadFile(goModPath); err == nil {
		parsed, parseErr := modfile.Parse(goModPath, data, nil)
		if parseErr != nil {
			return nil, parseErr
		}
		for _, rep := range parsed.Replace {
			if rep.New.Version == "" {
				addDir(workspaceDir, rep.New.Path)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if goWork != "" && goWork != "off" {
		workData, err := os.ReadFile(goWork)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(h, "gowork %d %s %d\n", len(goWork), goWork, len(workData))
		_, _ = h.Write(workData)
		_, _ = h.Write([]byte("\n"))
		workFile, err := modfile.ParseWork(goWork, workData, nil)
		if err != nil {
			return nil, err
		}
		workDir := filepath.Dir(goWork)
		for _, use := range workFile.Use {
			addDir(workDir, use.Path)
		}
		for _, rep := range workFile.Replace {
			if rep.New.Version == "" {
				addDir(workDir, rep.New.Path)
			}
		}
	}

	sort.Strings(dirs)
	return dirs, nil
}

// goflagsModfile is the file a -modfile flag in GOFLAGS names, or "".
func goflagsModfile(goFlags string) string {
	fields := strings.Fields(goFlags)
	for i, field := range fields {
		field = "-" + strings.TrimLeft(field, "-")
		if value, ok := strings.CutPrefix(field, "-modfile="); ok {
			return value
		}
		if field == "-modfile" && i+1 < len(fields) {
			return fields[i+1]
		}
	}
	return ""
}

func hashDirectoryTree(h hash.Hash, label string, root string, skipBin bool) error {
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if path != root {
				if name == ".git" || name == "ard-out" || name == ".ard" || name == "node_modules" {
					return filepath.SkipDir
				}
				if skipBin && name == ".bin" {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				files = append(files, path)
			}
			return nil
		}
		if d.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)
	fmt.Fprintf(h, "tree %d:%s %d\n", len(label), label, len(files))
	for _, path := range files {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "file %d:%s %d\n", len(rel), rel, len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte("\n"))
	}
	return nil
}

func materializeCachedBinary(cachedPath string, binaryPath string) error {
	if err := os.MkdirAll(filepath.Dir(binaryPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(binaryPath)
	if err := os.Link(cachedPath, binaryPath); err == nil {
		return nil
	}
	return copyExecutableFile(cachedPath, binaryPath)
}

func storeCachedBinary(cacheDir string, entryName string, binaryPath string) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cacheDir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	src, err := os.Open(binaryPath)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	_, copyErr := io.Copy(tmp, src)
	closeSrcErr := src.Close()
	closeTmpErr := tmp.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeSrcErr != nil {
		return closeSrcErr
	}
	if closeTmpErr != nil {
		return closeTmpErr
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return err
	}
	destPath := filepath.Join(cacheDir, entryName)
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false

	_ = pruneRunCache(cacheDir, entryName, defaultRunCacheMaxBytes, defaultRunCacheMaxAge, time.Now())
	return nil
}

func copyExecutableFile(srcPath string, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return os.Chmod(dstPath, 0o755)
}

type runCacheEntry struct {
	name    string
	path    string
	size    int64
	modTime time.Time
}

func pruneRunCache(cacheDir string, keepName string, maxBytes int64, maxAge time.Duration, now time.Time) error {
	dirEntries, err := os.ReadDir(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	var entries []runCacheEntry
	var totalBytes int64

	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		info, err := de.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(cacheDir, name)
		if strings.HasPrefix(name, ".tmp-") {
			if now.Sub(info.ModTime()) > runCacheTempStaleAge {
				_ = os.Remove(fullPath)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if name != keepName && maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(fullPath)
			continue
		}
		entries = append(entries, runCacheEntry{
			name:    name,
			path:    fullPath,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		totalBytes += info.Size()
	}

	if maxBytes <= 0 || totalBytes <= maxBytes {
		return nil
	}

	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].modTime.Before(entries[j].modTime)
		}
		return entries[i].name < entries[j].name
	})

	for _, e := range entries {
		if totalBytes <= maxBytes {
			break
		}
		if e.name == keepName {
			continue
		}
		if err := os.Remove(e.path); err == nil || os.IsNotExist(err) {
			totalBytes -= e.size
		}
	}
	return nil
}
