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
	}
	compilerIdentities.Store(cc, identity)
	return identity
}

func newObjectCache(cc string, args []string, headers []byte) *objectCache {
	cache := &objectCache{cc: cc, args: args}
	if strings.EqualFold(os.Getenv("ARD_NATIVE_CACHE"), "off") {
		return cache
	}
	dir := filepath.Join(checker.ArdCacheDir(), "native", "objects")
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

// object returns the path of the object for a unit whose C is in the build
// directory, compiling it if no build has before.
func (c *objectCache) object(dir, unit string, source []byte) (string, error) {
	compile := func(output string) error {
		args := append(append([]string{}, c.args...), "-c", unit, "-o", output)
		return runCC(c.cc, dir, args)
	}
	if c.dir == "" {
		output := filepath.Join(dir, strings.TrimSuffix(unit, ".c")+".o")
		return output, compile(output)
	}
	sum := sha256.New()
	sum.Write(c.common)
	sum.Write(source)
	kept := filepath.Join(c.dir, hex.EncodeToString(sum.Sum(nil))+".o")
	if _, err := os.Stat(kept); err == nil {
		// Mark it used, so that it outlasts objects no build asks for.
		now := time.Now()
		_ = os.Chtimes(kept, now, now)
		return kept, nil
	}
	// Written under another name and then renamed, so that a build running
	// at the same time never reads half an object.
	partial, err := os.CreateTemp(c.dir, "partial-*.o")
	if err != nil {
		output := filepath.Join(dir, strings.TrimSuffix(unit, ".c")+".o")
		return output, compile(output)
	}
	partial.Close()
	if err := compile(partial.Name()); err != nil {
		os.Remove(partial.Name())
		return "", err
	}
	if err := os.Rename(partial.Name(), kept); err != nil {
		os.Remove(partial.Name())
		return "", err
	}
	trimObjects.Do(func() { trimObjectCache(c.dir) })
	return kept, nil
}

// trimObjectCache removes the objects used longest ago once there are more
// than the cache is meant to hold.
func trimObjectCache(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= objectCacheLimit {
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
	for i := 0; i < len(objects)-objectCacheLimit*3/4; i++ {
		os.Remove(objects[i].path)
	}
}
