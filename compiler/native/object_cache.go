package native

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akonwi/ard/compiler/checker"
)

// A build keeps the object of every C unit it compiles, under the Ard
// cache. A unit is compiled again only when something that decides its
// object is new: its own C, a header, the compiler, or how it is asked to
// compile. The runtime is such a unit, and is compiled once for each
// version of the compiler and each way of building.
//
// Set ARD_NATIVE_CACHE=off to compile every unit every time.

// cacheLayout names the directory under the Ard cache that this layout of
// kept objects, headers and link-time code is in. Compilers before it kept
// objects in `native/objects` and headers in `native/include`, and trimmed
// them down to the newest three thousand with no grace for what another
// build had just been handed. They are still in use beside this one and
// share the cache, so what this one keeps is where they do not look: a
// build of theirs cannot remove an object a build of this one is linking.
// A layout an older compiler may trim in a way this one cannot defend
// against takes a new name.
const cacheLayout = "v2"

// objectCacheLimit is how many objects are kept. When there are more, the
// ones used longest ago are removed down to three quarters of it.
const objectCacheLimit = 4000

type objectCache struct {
	cc   string
	args []string
	// dir is where objects are kept, or empty when they are not kept.
	dir string
	// common is what every unit of this build shares in its key.
	common []byte
	// work is the directory the build's sources were written to, when
	// they were: the build is then made there.
	work string
	// include is where the build's headers are.
	include string
	// includes are more directories searched for headers, as Mbed TLS's
	// are (mbedtls.go). What the headers in them say is in common; the
	// directories themselves are in each unit's key.
	includes []string

	// remakes compiles, to a path it is given, each object this cache has
	// handed out, should it be gone by the time it is linked
	// (privateObjects).
	remakesMu sync.Mutex
	remakes   map[string]func(output string) error
}

var (
	compilerIdentities sync.Map
	trimObjects        sync.Once
)

// compilerIdentity says which compiler `cc` is: where it is, and what it
// says its version is.
func compilerIdentity(cc string) string {
	if known, ok := compilerIdentities.Load(cc); ok {
		return known.(string)
	}
	identity := cc
	if path, err := exec.LookPath(cc); err == nil {
		identity = path
	}
	if version, err := exec.Command(cc, "--version").Output(); err == nil {
		identity += "\x00" + string(version)
	} else if version, err := exec.Command(cc, "version").Output(); err == nil {
		// zig, which is a C compiler under `zig cc`.
		identity += "\x00" + string(version)
	}
	compilerIdentities.Store(cc, identity)
	return identity
}

func newObjectCache(cc string, args []string, headers []byte) *objectCache {
	cache := &objectCache{cc: cc, args: args}
	if strings.EqualFold(os.Getenv("ARD_NATIVE_CACHE"), "off") {
		return cache
	}
	dir := filepath.Join(checker.ArdCacheDir(), "native", cacheLayout, "objects")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return cache
	}
	cache.dir = dir
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\x00%s\x00", compilerIdentity(cc), strings.Join(args, "\x00"))
	sum.Write(headers)
	cache.common = sum.Sum(nil)
	return cache
}

// keepHeaders makes sure the build's headers are in a directory a unit can
// include them from. With the cache that is a directory named for what the
// headers say, written the first time a build has them; without it, it is
// where the build's sources already are.
func (c *objectCache) keepHeaders(files map[string][]byte, names []string) error {
	if c.dir == "" {
		c.include = c.work
		return nil
	}
	root := filepath.Join(filepath.Dir(c.dir), "include")
	kept := filepath.Join(root, hex.EncodeToString(c.common))
	c.include = kept
	if _, err := os.Stat(kept); err == nil {
		now := time.Now()
		_ = os.Chtimes(kept, now, now)
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	// Written under another name and renamed, so that a build running at
	// the same time finds all of the headers or none.
	partial, err := os.MkdirTemp(root, "partial-")
	if err != nil {
		return err
	}
	for _, name := range names {
		if filepath.Ext(name) != ".h" {
			continue
		}
		if err := os.WriteFile(filepath.Join(partial, name), files[name], 0o644); err != nil {
			os.RemoveAll(partial)
			return err
		}
	}
	if err := os.Rename(partial, kept); err != nil {
		os.RemoveAll(partial)
		if _, statErr := os.Stat(kept); statErr != nil {
			return err
		}
	}
	return nil
}

// object returns the path of the object for a unit, compiling it if no
// build has before.
func (c *objectCache) object(unit string, source []byte) (string, error) {
	if c.dir == "" {
		output := filepath.Join(c.work, strings.TrimSuffix(unit, ".c")+".o")
		args := append([]string{}, c.args...)
		for _, dir := range c.includes {
			args = append(args, "-I", dir)
		}
		return output, runCC(c.cc, c.work, append(args, "-c", unit, "-o", output), nil)
	}
	sum := sha256.New()
	sum.Write(c.common)
	for _, dir := range c.includes {
		fmt.Fprintf(sum, "%s\x00", dir)
	}
	sum.Write(source)
	if c.include == "" {
		return "", fmt.Errorf("native: no directory of the build's own to compile %s in", unit)
	}
	return c.kept(sum.Sum(nil), unit, func(output string) error {
		// The unit's C is given to the compiler as it stands, not as a file.
		args := append(append([]string{}, c.args...), "-I", c.include)
		for _, dir := range c.includes {
			args = append(args, "-I", dir)
		}
		args = append(args, "-x", "c", "-c", "-", "-o", output)
		// A header a unit read from its input includes in quotes is looked
		// for first where the compiler runs: the build's own headers, and
		// not a directory others may write to, such as the temporary one.
		return runCC(c.cc, c.include, args, source)
	})
}

// fileObject returns the path of the object for the C file at path,
// compiled where it is, so that what it includes beside itself is found.
// What it includes from elsewhere is in the cache's common key: the C of
// an import's directory is all of it (cbuild.go).
func (c *objectCache) fileObject(path string) (string, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	compileTo := func(output string) error {
		args := append(append([]string{}, c.args...), "-I", c.include, "-c", path, "-o", output)
		return runCC(c.cc, filepath.Dir(path), args, nil)
	}
	if c.dir == "" {
		sum := sha256.Sum256([]byte(path))
		output := filepath.Join(c.work, hex.EncodeToString(sum[:8])+"-"+strings.TrimSuffix(filepath.Base(path), ".c")+".o")
		return output, compileTo(output)
	}
	sum := sha256.New()
	sum.Write(c.common)
	fmt.Fprintf(sum, "%s\x00", path)
	sum.Write(source)
	return c.kept(sum.Sum(nil), path, compileTo)
}

// kept returns the kept object named by sum, compiling it with compileTo
// when no build has before.
func (c *objectCache) kept(sum []byte, unit string, compileTo func(output string) error) (string, error) {
	kept := filepath.Join(c.dir, hex.EncodeToString(sum)+".o")
	c.remakesMu.Lock()
	if c.remakes == nil {
		c.remakes = map[string]func(output string) error{}
	}
	if _, known := c.remakes[kept]; !known {
		c.remakes[kept] = func(output string) error {
			if err := compileTo(output); err != nil {
				return fmt.Errorf("%s: %w", unit, err)
			}
			return nil
		}
	}
	c.remakesMu.Unlock()
	return c.keep(kept, unit, compileTo)
}

// keep returns kept, compiling it with compileTo when it is not there.
func (c *objectCache) keep(kept, unit string, compileTo func(output string) error) (string, error) {
	if _, err := os.Stat(kept); err == nil {
		// Mark it used, so that it outlasts objects no build asks for.
		now := time.Now()
		_ = os.Chtimes(kept, now, now)
		return kept, nil
	}
	// Written under another name and then renamed, so that a build running
	// at the same time never reads half an object. It is written beside
	// the objects, not among them, where no trimming of the objects, this
	// compiler's or an older one's, takes it while it is being compiled.
	partials := filepath.Join(filepath.Dir(c.dir), "partial")
	if err := os.MkdirAll(partials, 0o755); err != nil {
		return "", err
	}
	partial, err := os.CreateTemp(partials, "partial-*.o")
	if err != nil {
		return "", err
	}
	partial.Close()
	if err := compileTo(partial.Name()); err != nil {
		os.Remove(partial.Name())
		return "", fmt.Errorf("%s: %w", unit, err)
	}
	if err := os.Rename(partial.Name(), kept); err != nil {
		os.Remove(partial.Name())
		return "", err
	}
	trimObjects.Do(func() {
		trimObjectCache(c.dir)
		trimObjectCache(filepath.Join(filepath.Dir(c.dir), "include"))
		// What a build that was stopped left half written.
		trimCache(partials, 0, time.Now().Add(-trimGrace))
	})
	return kept, nil
}

// privateObjects is a build's second attempt at its link, made when the
// first failed with a kept object gone: a cache may lose what it holds, as
// another build's trimming may take an object after it was handed to this
// one (cacheLayout, trimCache), and a build does not fail for that. Each
// kept object is linked into dir, a directory of the build's own beside the
// cache that nothing trims, or compiled there when it is gone; objects
// returns the objects to link from instead, which the cache can no longer
// take away. It reports nothing when no kept object is gone, as then the
// link failed for another reason.
func privateObjects(objects []string, caches []*objectCache, dir string) (private []string, err error) {
	remakeOf := func(object string) func(string) error {
		for _, c := range caches {
			if c == nil {
				continue
			}
			c.remakesMu.Lock()
			remake := c.remakes[object]
			c.remakesMu.Unlock()
			if remake != nil {
				return remake
			}
		}
		return nil
	}
	gone := false
	for _, object := range objects {
		if _, err := os.Stat(object); os.IsNotExist(err) && remakeOf(object) != nil {
			gone = true
			break
		}
	}
	if !gone {
		return nil, nil
	}
	private = make([]string, len(objects))
	for i, object := range objects {
		remake := remakeOf(object)
		if remake == nil {
			// Not the cache's: made where the build is.
			private[i] = object
			continue
		}
		own := filepath.Join(dir, fmt.Sprintf("%d-%s", i, filepath.Base(object)))
		// Another name for the same file, which removing the cache's name
		// leaves; or, failing that, the object compiled again.
		if err := os.Link(object, own); err != nil {
			if err := remake(own); err != nil {
				return nil, err
			}
		}
		private[i] = own
	}
	return private, nil
}

// beforeLink, when set, is called with the objects of a build just before
// they are linked: tests take one away there.
var beforeLink func(objects []string)

// trimGrace is how long after its last use an object or a directory of
// headers is safe from trimming. Every build marks what it uses as used when
// it starts using it (kept, keepHeaders), and finishes well within this, so
// another build trimming the cache at the same time never removes what a
// build is still compiling or linking with: it decides from times it read
// before the other build marked them, and checks each again as it removes
// it.
const trimGrace = time.Hour

// trimObjectCache removes the objects used longest ago once there are more
// than the cache is meant to hold, leaving any used within trimGrace.
func trimObjectCache(dir string) {
	trimCache(dir, objectCacheLimit, time.Now().Add(-trimGrace))
}

func trimCache(dir string, limit int, usedBefore time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= limit {
		return
	}
	type object struct {
		path string
		used time.Time
	}
	objects := make([]object, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		objects = append(objects, object{path: filepath.Join(dir, entry.Name()), used: info.ModTime()})
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].used.Before(objects[j].used) })
	for i := 0; i < len(objects)-limit*3/4; i++ {
		if !objects[i].used.Before(usedBefore) {
			// Every one after it was used more recently still.
			return
		}
		// Used since it was listed: another build has it.
		if info, err := os.Stat(objects[i].path); err != nil || !info.ModTime().Before(usedBefore) {
			continue
		}
		os.RemoveAll(objects[i].path)
	}
}
