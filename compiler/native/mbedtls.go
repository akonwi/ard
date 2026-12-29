package native

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Mbed TLS, as C source, under `ard/tls` and `ard/crypto/aead` (see
// mbedtls/VERSION for which, and scripts/vendor-mbedtls.sh for how it is
// brought in). A program that calls the runtime's functions over it
// (rt/ard_mbedtls.c) is built with it; any other is not.
//
// Its C files are compiled as the program's own are, through the object
// cache, so a machine compiles them once for each compiler and way of
// building, and after that only links them. Its headers are written once
// to a directory of the cache named for what they say.

//go:embed mbedtls
var mbedtlsFS embed.FS

//go:embed rt/ard_mbedtls.c
var mbedtlsGlue []byte

// The directories of mbedtls whose headers its C includes, as the
// release lays them out, with Ard's configuration first.
var mbedtlsIncludes = []string{
	"config",
	"include",
	"library",
	"tf-psa-crypto/include",
	"tf-psa-crypto/core",
	"tf-psa-crypto/dispatch",
	"tf-psa-crypto/drivers/builtin/include",
	"tf-psa-crypto/drivers/builtin/src",
	"tf-psa-crypto/platform",
	"tf-psa-crypto/utilities",
	"tf-psa-crypto/extras",
}

// mbedtlsDefines say which configuration Mbed TLS is built with.
var mbedtlsDefines = []string{
	`-DMBEDTLS_CONFIG_FILE="ard_mbedtls_config.h"`,
	`-DTF_PSA_CRYPTO_CONFIG_FILE="ard_crypto_config.h"`,
}

// mbedtlsTree is every file of the vendored Mbed TLS, by its path under
// mbedtls/, and the units to compile: its C files and the runtime's glue.
type mbedtlsTree struct {
	files map[string][]byte
	units []string
	// sum is what the headers say, for the cache.
	sum []byte
}

func loadMbedTLS() (*mbedtlsTree, error) {
	tree := &mbedtlsTree{files: map[string][]byte{}}
	headers := sha256.New()
	err := fs.WalkDir(mbedtlsFS, "mbedtls", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := mbedtlsFS.ReadFile(name)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(name, "mbedtls/")
		tree.files[rel] = data
		switch path.Ext(rel) {
		case ".c":
			tree.units = append(tree.units, rel)
		case ".h":
			fmt.Fprintf(headers, "%s\x00%d\x00", rel, len(data))
			headers.Write(data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	tree.files["ard_mbedtls.c"] = mbedtlsGlue
	tree.units = append(tree.units, "ard_mbedtls.c")
	sort.Strings(tree.units)
	tree.sum = headers.Sum(nil)
	return tree, nil
}

// writeHeaders writes the tree's headers under root, which is made once:
// written to another name and renamed, so that a build running at the
// same time finds all of them or none.
func (t *mbedtlsTree) writeHeaders(root string, all bool) error {
	if _, err := os.Stat(root); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		return err
	}
	partial, err := os.MkdirTemp(filepath.Dir(root), "partial-")
	if err != nil {
		return err
	}
	for name, data := range t.files {
		if !all && path.Ext(name) != ".h" {
			continue
		}
		at := filepath.Join(partial, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			os.RemoveAll(partial)
			return err
		}
		if err := os.WriteFile(at, data, 0o644); err != nil {
			os.RemoveAll(partial)
			return err
		}
	}
	if err := os.Rename(partial, root); err != nil {
		os.RemoveAll(partial)
		if _, statErr := os.Stat(root); statErr != nil {
			return err
		}
	}
	return nil
}

// mbedtlsBuild is how a program's Mbed TLS is compiled: the cache its
// units go through and what they are.
type mbedtlsBuild struct {
	cache *objectCache
	tree  *mbedtlsTree
}

// prepareMbedTLS readies the compiling of Mbed TLS and the runtime's glue for a
// build whose own units go through program. runtimeHeaders is what the
// runtime's headers say, since ard_mbedtls.c includes them.
func prepareMbedTLS(cc string, forTarget []string, options BuildOptions, program *objectCache, runtimeHeaders []byte) (*mbedtlsBuild, error) {
	tree, err := loadMbedTLS()
	if err != nil {
		return nil, err
	}
	args := append(slices.Clone(forTarget), "-std=c11", "-w")
	if options.Debug {
		args = append(args, "-O0", "-g")
	} else {
		args = append(args, "-O2")
	}
	args = append(args, mbedtlsDefines...)
	headers := sha256.New()
	headers.Write(tree.sum)
	headers.Write(runtimeHeaders)
	cache := newObjectCache(cc, args, headers.Sum(nil))
	var root string
	if cache.dir == "" {
		// Nothing is kept: the sources are written beside the program's,
		// and compiled from there.
		root = filepath.Join(program.work, "mbedtls")
		if err := tree.writeHeaders(root, true); err != nil {
			return nil, err
		}
		cache.work = root
	} else {
		root = filepath.Join(filepath.Dir(cache.dir), "mbedtls", hex.EncodeToString(tree.sum))
		if err := tree.writeHeaders(root, false); err != nil {
			return nil, err
		}
	}
	// ard_mbedtls.c includes the runtime's header, which is where the
	// program's own units find it.
	cache.include = program.include
	for _, dir := range mbedtlsIncludes {
		cache.includes = append(cache.includes, filepath.Join(root, filepath.FromSlash(dir)))
	}
	cache.includes = append(cache.includes, program.include)
	return &mbedtlsBuild{cache: cache, tree: tree}, nil
}

// object compiles one unit of the Mbed TLS build, or finds it already
// compiled.
func (b *mbedtlsBuild) object(unit string) (string, error) {
	return b.cache.object(unit, b.tree.files[unit])
}
