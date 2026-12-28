package gobuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/toolchain"
)

// The go command's answers, the package graph and the archives it builds,
// change only when what it reads changes. Ard keeps them, so a build whose
// Go-side inputs are unchanged does not run the go command at all.

// graphRecord is what `go env` and `go list -deps` reported, and the state
// of the inputs outside the workspace that the report depends on.
type graphRecord struct {
	Env      goEnv
	Packages []*listPackage
	Watched  map[string]string
}

// exportRecord is what `go list -export` reported: archives by import path.
type exportRecord struct {
	Exports map[string]string
}

// graphKey hashes what `go env` and `go list -deps` read in the workspace:
// the toolchain, the environment, the module files, and the parts of each Go
// file that decide whether and how it belongs to a package. What the report
// depends on outside the workspace, such as a module replaced by a local
// directory, is in the record's Watched inputs.
func graphKey(tc toolchain.Toolchain, opts Options, files *fileHashes) (string, error) {
	h := sha256.New()
	field := func(name, value string) { fmt.Fprintf(h, "%s %d %s\n", name, len(value), value) }
	field("format", cacheFormat)
	field("goroot", tc.GOROOT)
	field("go", fileIdentity(tc.Go()))
	field("dir", opts.Dir)
	for _, arg := range opts.Args {
		field("arg", arg)
	}
	for _, dir := range opts.GoBuilt {
		field("gobuilt", dir)
	}

	env := goReadEnv(opts.Env)
	for _, kv := range env {
		field("env", kv)
	}
	field("goenv", fileContent(goEnvFile(opts.Env)))
	for _, name := range []string{"CC", "CXX"} {
		compiler := ctoolchain.GoSetting(opts.Env, name)
		if compiler == "" {
			// The go command's default for the host.
			compiler = map[string]string{"CC": "gcc", "CXX": "g++"}[name]
			switch runtime.GOOS {
			case "darwin", "freebsd", "openbsd":
				compiler = map[string]string{"CC": "clang", "CXX": "clang++"}[name]
			}
		}
		field(name, compiler+"\n"+ctoolchain.CommandIdentity(compiler))
	}

	modfile := filepath.Join(opts.Dir, "go.mod")
	if alternate := ModfileFlag(ctoolchain.GoSetting(opts.Env, "GOFLAGS"), opts.Args); alternate != "" {
		modfile = alternate
		if !filepath.IsAbs(modfile) {
			modfile = filepath.Join(opts.Dir, modfile)
		}
	}
	for _, path := range []string{modfile, strings.TrimSuffix(modfile, ".mod") + ".sum"} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		field(path, string(data))
	}

	if err := HashOverlay(h, opts.Dir, ctoolchain.GoSetting(opts.Env, "GOFLAGS"), opts.Args); err != nil {
		return "", err
	}
	if err := hashGoFileHeaders(h, opts.Dir, files); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ModfileFlag is the file the go command reads as go.mod when given goflags
// (GOFLAGS, split with its quoting) and then args, one field per flag: the
// last -modfile flag's value, or "" for none.
func ModfileFlag(goflags string, args []string) string {
	return lastFlag(goflags, args, "modfile")
}

func lastFlag(goflags string, args []string, name string) string {
	fields, _ := splitQuoted(goflags)
	value := ""
	for _, field := range append(fields, args...) {
		if v, ok := strings.CutPrefix("-"+strings.TrimLeft(field, "-"), "-"+name+"="); ok {
			value = v
		}
	}
	return value
}

// HashOverlay writes to w what an -overlay flag in goflags or args makes
// the go command read in dir: the overlay file and each file it puts in
// place of a source file. These are outside the files the caches watch.
func HashOverlay(w io.Writer, dir string, goflags string, args []string) error {
	file := lastFlag(goflags, args, "overlay")
	if file == "" {
		return nil
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		// The go command reports it.
		fmt.Fprintf(w, "overlay %s unreadable\n", file)
		return nil
	}
	fmt.Fprintf(w, "overlay %s %d\n", file, len(data))
	w.Write(data)
	var overlay struct{ Replace map[string]string }
	if json.Unmarshal(data, &overlay) != nil {
		return nil
	}
	sources := make([]string, 0, len(overlay.Replace))
	for source := range overlay.Replace {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	for _, source := range sources {
		replacement := overlay.Replace[source]
		content := []byte(nil)
		if replacement != "" {
			path := replacement
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			content, _ = os.ReadFile(path)
		}
		fmt.Fprintf(w, "overlay file %s %s %d\n", source, replacement, len(content))
		w.Write(content)
	}
	return nil
}

// hashGoFileHeaders hashes, for every directory holding Go files, the names
// of its files and, for each Go file, what decides its package and imports:
// everything up to the end of its imports (build constraints, the package
// clause, a cgo preamble) and its //go:embed lines.
func hashGoFileHeaders(h hash.Hash, root string, files *fileHashes) error {
	type dirFiles struct {
		names []string
		hasGo bool
	}
	dirs := map[string]*dirFiles{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		dir := filepath.Dir(path)
		if dirs[dir] == nil {
			dirs[dir] = &dirFiles{}
		}
		dirs[dir].names = append(dirs[dir].names, d.Name())
		if strings.HasSuffix(d.Name(), ".go") {
			dirs[dir].hasGo = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	var paths []string
	for dir, files := range dirs {
		if files.hasGo {
			paths = append(paths, dir)
		}
	}
	sort.Strings(paths)
	for _, dir := range paths {
		fmt.Fprintf(h, "dir %s\n", dir)
		if err := hashHeaders(h, dir, dirs[dir].names, files); err != nil {
			return err
		}
	}
	return nil
}

// hashHeaders hashes the names in dir and the headers of its Go files.
func hashHeaders(h hash.Hash, dir string, names []string, files *fileHashes) error {
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(h, "file %s\n", name)
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		digest, err := files.header(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "header %s\n", digest)
	}
	return nil
}

// localPackage reports whether pkg's files are outside Go's module cache,
// where they can change: it is in the main module or a module replaced by a
// local directory.
func localPackage(pkg *listPackage) bool {
	m := pkg.Module
	return m != nil && (m.Main || (m.Replace != nil && m.Replace.Version == ""))
}

// within reports whether path is root or inside it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// watchedInputs is the state of what a package graph depends on outside the
// workspace, which graphKey does not cover: the directories of packages in
// locally replaced modules, the go.mod files of those modules, and the
// directories holding embedded files.
func watchedInputs(workspace string, packages []*listPackage, files *fileHashes) (map[string]string, error) {
	dirs := map[string]bool{}
	modFiles := map[string]bool{}
	for _, pkg := range packages {
		if !localPackage(pkg) {
			continue
		}
		if !pkg.Module.Main && !within(workspace, pkg.Dir) {
			dirs[pkg.Dir] = true
			if pkg.Module.GoMod != "" {
				modFiles[pkg.Module.GoMod] = true
			}
		}
		for _, name := range pkg.EmbedFiles {
			for dir := filepath.Dir(filepath.Join(pkg.Dir, name)); dir != pkg.Dir && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
				dirs[dir] = true
			}
		}
	}
	watched := map[string]string{}
	for dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			watched["dir "+dir] = "missing"
			continue
		}
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
			if entry.IsDir() {
				names[i] += "/"
			}
		}
		h := sha256.New()
		if err := hashHeaders(h, dir, names, files); err != nil {
			return nil, err
		}
		watched["dir "+dir] = hex.EncodeToString(h.Sum(nil))
	}
	for file := range modFiles {
		digest, err := files.content(file)
		if err != nil {
			watched["file "+file] = "missing"
			continue
		}
		watched["file "+file] = digest
	}
	return watched, nil
}

// exportKey adds to the graph key the content of the files of every package
// the go command builds whose files can change: its own files and the files
// it embeds.
func exportKey(graph string, p *plan, files *fileHashes) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "graph %s\n", graph)
	for _, pkg := range p.goBuilt() {
		if !localPackage(pkg) {
			continue
		}
		entries, err := os.ReadDir(pkg.Dir)
		if err != nil {
			return "", err
		}
		var paths []string
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				paths = append(paths, filepath.Join(pkg.Dir, entry.Name()))
			}
		}
		for _, name := range pkg.EmbedFiles {
			paths = append(paths, filepath.Join(pkg.Dir, name))
		}
		for _, path := range paths {
			digest, err := files.content(path)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(h, "file %s %s\n", path, digest)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// goReadEnv returns the variables that can change what the go command
// reports or builds, sorted: its own settings, cgo's, and what the C
// toolchain reads.
func goReadEnv(env []string) []string {
	last := map[string]string{}
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(key, "GO"), strings.HasPrefix(key, "CGO_"):
		case key == "CC", key == "CXX", key == "FC", key == "AR", key == "PKG_CONFIG",
			key == "PATH", key == "HOME", key == "XDG_CONFIG_HOME", key == "XDG_CACHE_HOME",
			key == "SDKROOT", key == "DEVELOPER_DIR", key == "MACOSX_DEPLOYMENT_TARGET",
			key == "CPATH", key == "C_INCLUDE_PATH", key == "LIBRARY_PATH":
		default:
			continue
		}
		last[key] = kv
	}
	kept := make([]string, 0, len(last))
	for _, kv := range last {
		kept = append(kept, kv)
	}
	sort.Strings(kept)
	return kept
}

// goEnvFile is the file `go env -w` writes, which the go command reads.
func goEnvFile(env []string) string {
	if file := lookupEnv(env, "GOENV"); file != "" {
		if file == "off" {
			return ""
		}
		return file
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "go", "env")
}

func fileContent(path string) string {
	if path == "" {
		return ""
	}
	data, _ := os.ReadFile(path)
	return string(data)
}

func fileIdentity(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
}

// readRecord loads a record the cache keeps under name, if any. A cache
// without a directory keeps nothing.
func (c archiveCache) readRecord(kind, key string, v any) bool {
	if key == "" || c.dir == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(c.dir, kind, key+".json"))
	if err != nil {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

// writeRecord stores a record, replacing any earlier one atomically.
func (c archiveCache) writeRecord(kind, key string, v any) {
	if key == "" || c.dir == "" {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	dir := filepath.Join(c.dir, kind)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, key+"-*.tmp")
	if err != nil {
		return
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Rename(f.Name(), filepath.Join(dir, key+".json")) != nil {
		os.Remove(f.Name())
	}
}
