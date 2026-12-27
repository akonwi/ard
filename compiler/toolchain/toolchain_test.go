package toolchain

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/mod/sumdb/dirhash"
)

const testVersion = "go1.99.0"

// fakeToolchainZip builds a module zip laid out like a golang.org/toolchain
// release for goos/goarch, holding a VERSION file and a bin/go script.
func fakeToolchainZip(t *testing.T, version, goos, goarch string) []byte {
	t.Helper()
	prefix := modulePath + "@" + moduleVersion(version, goos, goarch) + "/"
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	add := func(name string, mode os.FileMode, body string) {
		header := &zip.FileHeader{Name: prefix + name, Method: zip.Deflate}
		header.SetMode(mode)
		f, err := w.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("VERSION", 0o644, version+"\ntime 2026-01-01T00:00:00Z\n")
	add("bin/go", 0o755, "#!/bin/sh\necho fake go \"$@\"\n")
	add("src/_go.mod", 0o644, "module std\n")
	add("src/cmd/_go.mod", 0o644, "module cmd\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipHash(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "toolchain.zip")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	hash, err := dirhash.HashZip(path, dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// fakeProxy serves data at the module proxy path of the toolchain zip and
// counts the requests it receives.
func fakeProxy(t *testing.T, version, goos, goarch string, data []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	want := "/" + modulePath + "/@v/" + moduleVersion(version, goos, goarch) + ".zip"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != want {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func testFetcher(t *testing.T, proxy string, hash string) *Fetcher {
	t.Helper()
	return &Fetcher{
		Version:  testVersion,
		Hashes:   map[string]string{"linux/amd64": hash},
		GOOS:     "linux",
		GOARCH:   "amd64",
		CacheDir: t.TempDir(),
		Proxy:    proxy,
	}
}

func TestResolveFetchesVerifiesAndUnpacks(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, hits := fakeProxy(t, testVersion, "linux", "amd64", data)
	f := testFetcher(t, server.URL, zipHash(t, data))
	var progress bytes.Buffer
	f.Progress = WriterProgress(&progress)

	tc, err := f.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := filepath.Join(f.CacheDir, "toolchains", testVersion+"-linux-amd64")
	if tc.GOROOT != want {
		t.Fatalf("GOROOT = %q, want %q", tc.GOROOT, want)
	}
	version, err := os.ReadFile(filepath.Join(tc.GOROOT, "VERSION"))
	if err != nil || !strings.HasPrefix(string(version), testVersion) {
		t.Fatalf("VERSION = %q, %v", version, err)
	}
	for _, mod := range []string{"src/go.mod", "src/cmd/go.mod"} {
		data, err := os.ReadFile(filepath.Join(tc.GOROOT, filepath.FromSlash(mod)))
		if err != nil || !strings.HasPrefix(string(data), "module ") {
			t.Fatalf("%s not restored from _go.mod: %q, %v", mod, data, err)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(tc.GOROOT, "bin", "go"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&0o111 == 0 {
			t.Fatalf("bin/go mode = %v, want executable", info.Mode())
		}
	}
	if !strings.Contains(progress.String(), "Downloading Go 1.99.0") {
		t.Fatalf("progress = %q", progress.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("proxy hits = %d, want 1", hits.Load())
	}
	leftovers, _ := filepath.Glob(filepath.Join(f.CacheDir, "toolchains", ".tmp-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestResolveUsesCachedToolchainWithoutNetwork(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, hits := fakeProxy(t, testVersion, "linux", "amd64", data)
	f := testFetcher(t, server.URL, zipHash(t, data))
	if _, err := f.Resolve(); err != nil {
		t.Fatal(err)
	}
	var progress bytes.Buffer
	f.Progress = WriterProgress(&progress)
	if _, err := f.Resolve(); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("proxy hits = %d, want 1", hits.Load())
	}
	if progress.Len() != 0 {
		t.Fatalf("a cached toolchain reported progress: %q", progress.String())
	}
}

func TestResolveRejectsHashMismatch(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, _ := fakeProxy(t, testVersion, "linux", "amd64", data)
	other := fakeToolchainZip(t, "go1.98.0", "linux", "amd64")
	f := testFetcher(t, server.URL, zipHash(t, other))

	_, err := f.Resolve()
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want checksum mismatch", err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.CacheDir, "toolchains"))
	if len(entries) != 0 {
		t.Fatalf("toolchains dir not empty after a failed fetch: %v", entries)
	}
}

// recordingProgress records the progress events of a fetch.
type recordingProgress struct {
	events []string
}

func (p *recordingProgress) Begin(title string) { p.events = append(p.events, "begin: "+title) }
func (p *recordingProgress) End(err error) {
	if err != nil {
		p.events = append(p.events, "end: failed")
		return
	}
	p.events = append(p.events, "end: ok")
}

func TestResolveReportsBeginAndEndOfADownload(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, _ := fakeProxy(t, testVersion, "linux", "amd64", data)
	f := testFetcher(t, server.URL, zipHash(t, data))
	progress := &recordingProgress{}
	f.Progress = progress
	if _, err := f.Resolve(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Resolve(); err != nil {
		t.Fatal(err)
	}
	want := []string{"begin: Downloading Go 1.99.0 for linux/amd64", "end: ok"}
	if strings.Join(progress.events, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %q, want %q", progress.events, want)
	}
}

func TestResolveReportsAFailedDownload(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, _ := fakeProxy(t, testVersion, "linux", "amd64", data)
	f := testFetcher(t, server.URL, zipHash(t, fakeToolchainZip(t, "go1.98.0", "linux", "amd64")))
	progress := &recordingProgress{}
	f.Progress = progress
	if _, err := f.Resolve(); err == nil {
		t.Fatal("Resolve succeeded with a wrong hash")
	}
	if len(progress.events) != 2 || progress.events[1] != "end: failed" {
		t.Fatalf("events = %q, want a begin and a failed end", progress.events)
	}
}

func TestResolveTriesEachProxyInOrder(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	empty := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(empty.Close)
	server, _ := fakeProxy(t, testVersion, "linux", "amd64", data)
	f := testFetcher(t, empty.URL+","+"direct"+"|"+server.URL, zipHash(t, data))
	if _, err := f.Resolve(); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

func TestResolveRespectsProxyOff(t *testing.T) {
	f := testFetcher(t, "off", "h1:unused")
	_, err := f.Resolve()
	if err == nil || !strings.Contains(err.Error(), "GOPROXY=off") {
		t.Fatalf("err = %v, want a GOPROXY=off error", err)
	}
}

func TestResolveRejectsUnsupportedHost(t *testing.T) {
	f := testFetcher(t, "https://unused.invalid", "h1:unused")
	f.GOOS = "plan9"
	_, err := f.Resolve()
	if err == nil || !strings.Contains(err.Error(), "plan9/amd64") || !strings.Contains(err.Error(), "ARD_GOROOT") {
		t.Fatalf("err = %v, want an unsupported host error naming ARD_GOROOT", err)
	}
}

func TestResolveConcurrentFetchesAgree(t *testing.T) {
	data := fakeToolchainZip(t, testVersion, "linux", "amd64")
	server, _ := fakeProxy(t, testVersion, "linux", "amd64", data)
	hash := zipHash(t, data)
	cache := t.TempDir()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f := testFetcher(t, server.URL, hash)
			f.CacheDir = cache
			_, errs[i] = f.Resolve()
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
	}
}

func writeGOROOT(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "VERSION"), []byte(version+"\ntime 2026-01-01T00:00:00Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestResolveUsesMatchingOverride(t *testing.T) {
	root := writeGOROOT(t, testVersion)
	f := testFetcher(t, "off", "h1:unused")
	f.Override = root
	tc, err := f.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if tc.GOROOT != root {
		t.Fatalf("GOROOT = %q, want %q", tc.GOROOT, root)
	}
}

func TestResolveRejectsOverrideOfAnotherVersion(t *testing.T) {
	root := writeGOROOT(t, "go1.98.0")
	f := testFetcher(t, "off", "h1:unused")
	f.Override = root
	_, err := f.Resolve()
	if err == nil || !strings.Contains(err.Error(), "go1.98.0") || !strings.Contains(err.Error(), testVersion) {
		t.Fatalf("err = %v, want a version mismatch naming both versions", err)
	}
}

func TestEnvFixesToolchainSettings(t *testing.T) {
	tc := Toolchain{GOROOT: filepath.Join("opt", "go")}
	base := []string{
		"GOROOT=/somewhere/else",
		"GOTOOLCHAIN=go1.20.0",
		"GOWORK=/work/go.work",
		"GOPROXY=https://mirror.example",
		"GOFLAGS=-tags=x",
		"PATH=/usr/bin",
	}
	env := tc.Env(base)
	got := map[string][]string{}
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		got[key] = append(got[key], value)
	}
	expect := map[string]string{
		"GOROOT":      tc.GOROOT,
		"GOTOOLCHAIN": "local",
		"GOWORK":      "off",
		"GOPROXY":     "https://mirror.example",
		"GOFLAGS":     "-tags=x",
		"PATH":        filepath.Join(tc.GOROOT, "bin") + string(os.PathListSeparator) + "/usr/bin",
	}
	for key, want := range expect {
		if len(got[key]) != 1 || got[key][0] != want {
			t.Errorf("%s = %q, want exactly [%q]", key, got[key], want)
		}
	}
}

func TestCommandRunsInDirWithMatchingPWD(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os/exec sets no PWD on Windows")
	}
	tc := Toolchain{GOROOT: filepath.Join("opt", "go")}
	dir := t.TempDir()
	cmd := tc.Command(dir, []string{"PWD=/somewhere/else", "PATH=/usr/bin"}, "env")
	if cmd.Dir != dir {
		t.Fatalf("Dir = %q, want %q", cmd.Dir, dir)
	}
	var pwds []string
	for _, kv := range cmd.Env {
		if value, ok := strings.CutPrefix(kv, "PWD="); ok {
			pwds = append(pwds, value)
		}
	}
	if len(pwds) != 1 || pwds[0] != dir {
		t.Fatalf("PWD = %q, want exactly [%q]", pwds, dir)
	}
}

func TestResolutionRemembersAFailureForAWhile(t *testing.T) {
	now := time.Unix(0, 0)
	calls := 0
	fail := true
	r := &resolution{
		now: func() time.Time { return now },
		resolve: func(Progress) (Toolchain, error) {
			calls++
			if fail {
				return Toolchain{}, errors.New("offline")
			}
			return Toolchain{GOROOT: "/go"}, nil
		},
	}
	if _, err := r.get(); err == nil {
		t.Fatal("first resolution succeeded")
	}
	now = now.Add(failureRetryDelay / 2)
	if _, err := r.get(); err == nil || calls != 1 {
		t.Fatalf("within the delay: err = %v, calls = %d, want the remembered failure", err, calls)
	}
	fail = false
	now = now.Add(failureRetryDelay)
	tc, err := r.get()
	if err != nil || tc.GOROOT != "/go" || calls != 2 {
		t.Fatalf("after the delay: %v, %v, calls = %d, want a retry that succeeds", tc, err, calls)
	}
	fail = true
	if _, err := r.get(); err != nil || calls != 2 {
		t.Fatalf("after a success: err = %v, calls = %d, want the remembered toolchain", err, calls)
	}
}

func TestPinnedHashesCoverReleaseHosts(t *testing.T) {
	for _, host := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"} {
		if !strings.HasPrefix(moduleHashes[host], "h1:") {
			t.Errorf("no pinned hash for %s", host)
		}
	}
}
