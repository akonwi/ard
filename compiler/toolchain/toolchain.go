// Package toolchain provides the Go toolchain that Ard compiles through.
//
// Each Ard release pins one Go version (ADR 0090). The toolchain is fetched
// from the Go module proxy the first time a command needs it, checked against
// the module hash pinned here, and unpacked into the Ard cache. A user's own Go
// installation is never used; ARD_GOROOT names one explicitly instead.
package toolchain

import (
	"archive/zip"
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/akonwi/ard/compiler/ardcache"
	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
	modzip "golang.org/x/mod/zip"
)

// GoVersion is the Go release this Ard release compiles with.
const GoVersion = "go1.27.5"

const modulePath = "golang.org/toolchain"

const defaultProxy = "https://proxy.golang.org,direct"

// moduleHashes holds the go.sum hash of each golang.org/toolchain module for
// GoVersion, by host platform, as published in the Go checksum database
// (sum.golang.org/lookup/golang.org/toolchain@v0.0.1-<version>.<os>-<arch>).
// Bump them together with GoVersion.
var moduleHashes = map[string]string{
	"darwin/amd64":  "h1:QBZ6w21NZxef3TkMfbB+vF799e3Rq0iI3twXV9Ui4Eo=",
	"darwin/arm64":  "h1:lzJSUcInRHz3UJUZFGddVfUJn/VesQucC8a2Kn2gl8E=",
	"linux/amd64":   "h1:sPYjVmg/vHAi/rEghTfQ5CSKqd8QbAv6L5gH4KGPkms=",
	"linux/arm64":   "h1:xqtd9UKflCdYzddKKf91/hK230lMTqlPHPimV/aLMlw=",
	"windows/amd64": "h1:UOZ7OfkzGAp29BjGNH5zCQmg1C+hTy965UO5/HkxRao=",
	"windows/arm64": "h1:UItrz8EwKAoEA+gZyggSIBxn9oMNqzbaQYnv4Wyjyv0=",
}

// Toolchain is a Go installation that Ard runs.
type Toolchain struct {
	GOROOT string
}

// Go returns the path of the toolchain's go command.
func (t Toolchain) Go() string {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(t.GOROOT, "bin", name)
}

// Env returns base (the process environment when nil) with the settings that
// make the go command use this toolchain and only this toolchain: its GOROOT,
// no switching to another Go version, no user workspace (ADR 0068), and its
// bin directory first on PATH. Module, proxy and build settings are kept.
func (t Toolchain) Env(base []string) []string {
	if base == nil {
		base = os.Environ()
	}
	path := ""
	env := make([]string, 0, len(base)+4)
	for _, kv := range base {
		key, value, _ := strings.Cut(kv, "=")
		switch {
		case envKeyIs(key, "PATH"):
			path = value
		case envKeyIs(key, "GOROOT"), envKeyIs(key, "GOTOOLCHAIN"), envKeyIs(key, "GOWORK"):
		default:
			env = append(env, kv)
		}
	}
	bin := filepath.Join(t.GOROOT, "bin")
	if path != "" {
		bin += string(os.PathListSeparator) + path
	}
	return append(env, "GOROOT="+t.GOROOT, "GOTOOLCHAIN=local", "GOWORK=off", "PATH="+bin)
}

func envKeyIs(key, name string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(key, name)
	}
	return key == name
}

// EnvIn is Env for a command run in dir. os/exec sets PWD to the command's
// directory only when it builds the environment itself, and the go command
// reports paths relative to PWD when PWD names its directory, so an explicit
// environment has to carry the right PWD.
func (t Toolchain) EnvIn(dir string, base []string) []string {
	env := t.Env(base)
	if dir == "" || runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		return env
	}
	pwd, err := filepath.Abs(dir)
	if err != nil {
		return env
	}
	kept := env[:0]
	for _, kv := range env {
		if key, _, _ := strings.Cut(kv, "="); key != "PWD" {
			kept = append(kept, kv)
		}
	}
	return append(kept, "PWD="+pwd)
}

// Command returns a go command for args, run by this toolchain in dir (the
// current directory when empty) with env (the process environment when nil)
// adjusted by EnvIn.
func (t Toolchain) Command(dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(t.Go(), args...)
	cmd.Dir = dir
	cmd.Env = t.EnvIn(dir, env)
	return cmd
}

// Fetcher finds or fetches the pinned toolchain.
type Fetcher struct {
	// Version is the pinned Go version, such as "go1.27.5".
	Version string
	// Hashes maps "goos/goarch" to the pinned module hash for that host.
	Hashes map[string]string
	// GOOS and GOARCH name the host the toolchain runs on.
	GOOS, GOARCH string
	// CacheDir is the Ard cache; toolchains go in its toolchains directory.
	CacheDir string
	// Proxy is a GOPROXY value.
	Proxy string
	// Override is ARD_GOROOT: an existing installation of Version to use.
	Override string
	// Progress, when set, is told when a download begins and ends.
	Progress Progress
	// Client fetches from the proxy; http.DefaultClient when nil.
	Client *http.Client
}

// NewFetcher returns a Fetcher for this host, configured from the
// environment, keeping toolchains in cacheDir.
func NewFetcher(cacheDir string) *Fetcher {
	proxy := strings.TrimSpace(os.Getenv("GOPROXY"))
	if proxy == "" {
		proxy = defaultProxy
	}
	return &Fetcher{
		Version:  GoVersion,
		Hashes:   moduleHashes,
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
		CacheDir: cacheDir,
		Proxy:    proxy,
		Override: strings.TrimSpace(os.Getenv("ARD_GOROOT")),
	}
}

// Dir is where the fetched toolchain lives.
func (f *Fetcher) Dir() string {
	return filepath.Join(f.CacheDir, "toolchains", f.Version+"-"+f.GOOS+"-"+f.GOARCH)
}

// Resolve returns the override when one is set, otherwise the cached
// toolchain, fetching it first if it is not cached yet.
func (f *Fetcher) Resolve() (Toolchain, error) {
	if f.Override != "" {
		return f.resolveOverride()
	}
	dir := f.Dir()
	tc := Toolchain{GOROOT: dir}
	if isInstalled(tc) {
		return tc, nil
	}
	if f.Progress != nil {
		f.Progress.Begin(fmt.Sprintf("Downloading Go %s for %s/%s", strings.TrimPrefix(f.Version, "go"), f.GOOS, f.GOARCH))
	}
	err := f.fetch(dir)
	if f.Progress != nil {
		f.Progress.End(err)
	}
	if err != nil {
		return Toolchain{}, err
	}
	return tc, nil
}

func (f *Fetcher) resolveOverride() (Toolchain, error) {
	root, err := filepath.Abs(f.Override)
	if err != nil {
		return Toolchain{}, err
	}
	version, err := readVersion(root)
	if err != nil {
		return Toolchain{}, fmt.Errorf("ARD_GOROOT=%s is not a Go installation: %w", f.Override, err)
	}
	if version != f.Version {
		return Toolchain{}, fmt.Errorf("ARD_GOROOT=%s is %s, but this Ard compiles with %s", f.Override, version, f.Version)
	}
	return Toolchain{GOROOT: root}, nil
}

// readVersion reads the Go version from the first line of GOROOT/VERSION.
func readVersion(root string) (string, error) {
	file, err := os.Open(filepath.Join(root, "VERSION"))
	if err != nil {
		return "", err
	}
	defer file.Close()
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func isInstalled(tc Toolchain) bool {
	info, err := os.Stat(tc.Go())
	return err == nil && info.Mode().IsRegular()
}

func moduleVersion(version, goos, goarch string) string {
	return "v0.0.1-" + version + "." + goos + "-" + goarch
}

func (f *Fetcher) fetch(dir string) error {
	host := f.GOOS + "/" + f.GOARCH
	hash := f.Hashes[host]
	if hash == "" {
		return fmt.Errorf("Ard has no Go toolchain to fetch for %s; set ARD_GOROOT to a %s installation", host, f.Version)
	}
	proxies, err := proxyURLs(f.Proxy)
	if err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	version := moduleVersion(f.Version, f.GOOS, f.GOARCH)
	archive, err := os.CreateTemp(parent, ".tmp-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	err = f.download(archive, proxies, version)
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	got, err := dirhash.HashZip(archive.Name(), dirhash.Hash1)
	if err != nil {
		return fmt.Errorf("reading Go %s download: %w", f.Version, err)
	}
	if got != hash {
		return fmt.Errorf("Go %s download for %s failed its checksum: checksum mismatch (got %s, want %s)", f.Version, host, got, hash)
	}
	staging, err := os.MkdirTemp(parent, ".tmp-"+filepath.Base(dir)+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := modzip.Unzip(staging, module.Version{Path: modulePath, Version: version}, archive.Name()); err != nil {
		return fmt.Errorf("unpacking Go %s: %w", f.Version, err)
	}
	if err := restoreExecutableBits(staging, archive.Name(), modulePath+"@"+version+"/"); err != nil {
		return fmt.Errorf("unpacking Go %s: %w", f.Version, err)
	}
	if err := restoreGoModFiles(staging); err != nil {
		return fmt.Errorf("unpacking Go %s: %w", f.Version, err)
	}
	if err := os.Rename(staging, dir); err != nil {
		// Another process may have finished the same fetch first.
		if isInstalled(Toolchain{GOROOT: dir}) {
			return nil
		}
		return err
	}
	return nil
}

// proxyURLs returns the proxies of a GOPROXY value to fetch from, in order.
// "direct" is skipped: toolchains come only from proxies.
func proxyURLs(value string) ([]string, error) {
	var urls []string
	for _, entry := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' }) {
		entry = strings.TrimSpace(entry)
		switch entry {
		case "", "direct":
		case "off":
			if len(urls) == 0 {
				return nil, fmt.Errorf("cannot fetch the Go toolchain with GOPROXY=off; set ARD_GOROOT to a %s installation", GoVersion)
			}
			return urls, nil
		default:
			urls = append(urls, strings.TrimRight(entry, "/"))
		}
	}
	if len(urls) == 0 {
		urls = []string{"https://proxy.golang.org"}
	}
	return urls, nil
}

func (f *Fetcher) download(w io.WriteSeeker, proxies []string, version string) error {
	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	escaped, err := module.EscapePath(modulePath)
	if err != nil {
		return err
	}
	var failures []string
	for _, proxy := range proxies {
		source := proxy + "/" + escaped + "/@v/" + url.PathEscape(version) + ".zip"
		err := fetchInto(client, source, w)
		if err == nil {
			return nil
		}
		failures = append(failures, err.Error())
	}
	return fmt.Errorf("downloading Go %s: %s", f.Version, strings.Join(failures, "; "))
}

func fetchInto(client *http.Client, source string, w io.WriteSeeker) error {
	if _, err := w.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if t, ok := w.(interface{ Truncate(int64) error }); ok {
		if err := t.Truncate(0); err != nil {
			return err
		}
	}
	resp, err := client.Get(source)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", source, resp.Status)
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("%s: %w", source, err)
	}
	return nil
}

// restoreExecutableBits makes the files the archive marks executable
// executable again: modzip.Unzip writes every file read-only.
func restoreExecutableBits(dir, archive, prefix string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	for _, file := range reader.File {
		if file.Mode()&0o111 == 0 || !strings.HasPrefix(file.Name, prefix) {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(file.Name, prefix)))
		if err := os.Chmod(path, 0o555); err != nil {
			return err
		}
	}
	return nil
}

// restoreGoModFiles copies each _go.mod in dir to go.mod beside it. Module
// zips cannot hold a go.mod below their root, so Go's toolchain modules carry
// the standard library's go.mod files under that name, and the go command
// restores them the same way when it switches toolchains.
func restoreGoModFiles(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "_go.mod" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(filepath.Dir(path), "go.mod"), data, 0o444)
	})
}

// Progress is told when a download of the toolchain begins and ends. Begin
// and End are called on the goroutine that resolves the toolchain, which may
// hold locks of its caller, so they must not wait on anything else.
type Progress interface {
	// Begin reports that a download, described by title, has started.
	Begin(title string)
	// End reports that it finished, with the error that ended it, if any.
	End(err error)
}

// WriterProgress reports a download as one line written to w.
func WriterProgress(w io.Writer) Progress {
	return writerProgress{w: w}
}

type writerProgress struct {
	w io.Writer
}

func (p writerProgress) Begin(title string) {
	fmt.Fprintf(p.w, "%s (once per Ard release)...\n", title)
}

// End writes nothing: a failure reaches the user as the command's error.
func (p writerProgress) End(error) {}

// failureRetryDelay is how long Current answers with a failed resolution
// before trying again, so a language server without a network does not
// start a download for every analysis.
const failureRetryDelay = time.Minute

// resolution remembers the outcome of resolving the toolchain: a success for
// the rest of the process, a failure for failureRetryDelay.
type resolution struct {
	mu       sync.Mutex
	resolved *Toolchain
	err      error
	failedAt time.Time
	now      func() time.Time
	progress Progress
	resolve  func(Progress) (Toolchain, error)
}

func (r *resolution) get() (Toolchain, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolved != nil {
		return *r.resolved, nil
	}
	if r.err != nil && r.now().Sub(r.failedAt) < failureRetryDelay {
		return Toolchain{}, r.err
	}
	tc, err := r.resolve(r.progress)
	if err != nil {
		r.err, r.failedAt = err, r.now()
		return Toolchain{}, err
	}
	r.resolved, r.err = &tc, nil
	return tc, nil
}

func (r *resolution) setProgress(p Progress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress = p
}

var current = &resolution{
	now: time.Now,
	resolve: func(p Progress) (Toolchain, error) {
		f := NewFetcher(ardcache.Dir())
		f.Progress = p
		return f.Resolve()
	},
}

// SetProgress makes Current report a download to p. The CLI reports to
// stderr and the language server to the editor.
func SetProgress(p Progress) {
	current.setProgress(p)
}

// Current resolves the toolchain for this host from the environment, keeping
// it in the Ard cache. A success is remembered for the rest of the process
// and a failure for a minute. Callers that arrive during a download wait for
// it rather than starting another.
func Current() (Toolchain, error) {
	return current.get()
}

// GoCommand returns a go command for args run by the current toolchain in dir,
// with env (the process environment when nil) adjusted by Toolchain.EnvIn.
func GoCommand(dir string, env []string, args ...string) (*exec.Cmd, error) {
	tc, err := Current()
	if err != nil {
		return nil, err
	}
	return tc.Command(dir, env, args...), nil
}

// Tool returns the path of one of the toolchain's tools, such as compile or
// link, built for the machine Ard runs on.
func (t Toolchain) Tool(name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(t.GOROOT, "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, name)
}
