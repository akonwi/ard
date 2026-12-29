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

// Mbed TLS, as C source, under `ard/tls` and `ard/crypto` (see
// mbedtls/VERSION for which, and scripts/vendor-mbedtls.sh for how it is
// brought in). A program that calls the runtime's functions over it
// (rt/mbedtls) is built with as much of it as those functions need, a
// part of it; any other is built without it.
//
// Its C files are compiled as the program's own are, through the object
// cache, so a machine compiles them once for each compiler and way of
// building, and after that only links them. Its headers are written once
// to a directory of the cache named for what they say.

//go:embed mbedtls
var mbedtlsFS embed.FS

// The runtime's glue over Mbed TLS, which goes in the tree under ard/.
//
//go:embed rt/mbedtls
var mbedtlsGlueFS embed.FS

// MbedTLSPart is how much of Mbed TLS a program is built with. Each part
// takes in those before it.
type MbedTLSPart int

const (
	MbedTLSNone MbedTLSPart = iota
	// Hash is `ard/crypto/sha2`: Mbed TLS's own SHA-256 and SHA-512, with
	// none of PSA.
	MbedTLSHash
	// Crypto is `ard/crypto`: PSA, Mbed TLS's crypto, and nothing of X.509
	// or TLS.
	MbedTLSCrypto
	// X509 is `x509::verify`: Mbed TLS's checking of certificates, and
	// nothing of TLS.
	MbedTLSX509
	// TLS is all of it.
	MbedTLSTLS
)

// mbedtlsPartOf is the part of Mbed TLS one of the runtime's functions is
// over, by the prefix of its name; MbedTLSNone for one that is not over it.
func mbedtlsPartOf(symbol string) MbedTLSPart {
	if strings.HasPrefix(symbol, "ard_sha2_") {
		return MbedTLSHash
	}
	for _, prefix := range []string{"ard_aead_", "ard_hmac_", "ard_hkdf_", "ard_ct_", "ard_x25519_", "ard_ecdsa_", "ard_rsa_"} {
		if strings.HasPrefix(symbol, prefix) {
			return MbedTLSCrypto
		}
	}
	if strings.HasPrefix(symbol, "ard_x509_") {
		return MbedTLSX509
	}
	if strings.HasPrefix(symbol, "ard_tls_") {
		return MbedTLSTLS
	}
	return MbedTLSNone
}

// The directories of mbedtls whose headers its C includes, as the
// release lays them out, with Ard's configuration first and the glue's
// own last.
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
	"ard",
}

// mbedtlsDefines say which configuration Mbed TLS is built with.
var mbedtlsDefines = []string{
	`-DMBEDTLS_CONFIG_FILE="ard_mbedtls_config.h"`,
	`-DTF_PSA_CRYPTO_CONFIG_FILE="ard_crypto_config.h"`,
}

// mbedtlsTree is every file of the vendored Mbed TLS, by its path under
// mbedtls/, with the runtime's glue under ard/, and the units there are to
// compile: its C files and the glue's.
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
	err = fs.WalkDir(mbedtlsGlueFS, "rt/mbedtls", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := mbedtlsGlueFS.ReadFile(name)
		if err != nil {
			return err
		}
		rel := "ard/" + strings.TrimPrefix(name, "rt/mbedtls/")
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
	sort.Strings(tree.units)
	tree.sum = headers.Sum(nil)
	return tree, nil
}

// mbedtlsHashUnits are the units of hashing alone: the glue of
// `ard/crypto/sha2`, Mbed TLS's SHA-256 and SHA-512, and the clearing of
// memory they use.
var mbedtlsHashUnits = []string{
	"ard/hash.c",
	"tf-psa-crypto/drivers/builtin/src/sha256.c",
	"tf-psa-crypto/drivers/builtin/src/sha512.c",
	"tf-psa-crypto/platform/platform_util.c",
}

// unitsFor is the units a part of Mbed TLS compiles. Hash is
// mbedtlsHashUnits; crypto is PSA and what it stands on, which is all of
// tf-psa-crypto, with the glue of `ard/crypto`; X.509 is that and Mbed
// TLS's certificates; TLS is every unit there is.
func (t *mbedtlsTree) unitsFor(part MbedTLSPart) []string {
	var units []string
	for _, unit := range t.units {
		var needs MbedTLSPart
		switch {
		case slices.Contains(mbedtlsHashUnits, unit):
			needs = MbedTLSHash
		case unit == "ard/crypto.c", strings.HasPrefix(unit, "tf-psa-crypto/"):
			needs = MbedTLSCrypto
		case unit == "ard/x509.c", strings.HasPrefix(unit, "library/x509"):
			needs = MbedTLSX509
		default:
			needs = MbedTLSTLS
		}
		if part != MbedTLSNone && needs <= part {
			units = append(units, unit)
		}
	}
	return units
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
// units go through, what they are, and which of them the program needs.
type mbedtlsBuild struct {
	cache *objectCache
	tree  *mbedtlsTree
	units []string
}

// prepareMbedTLS readies the compiling of Mbed TLS and the runtime's glue for a
// build whose own units go through program. runtimeHeaders is what the
// runtime's headers say, since the glue includes them, and part how much
// of Mbed TLS the program needs.
func prepareMbedTLS(cc string, forTarget []string, options BuildOptions, program *objectCache, runtimeHeaders []byte, part MbedTLSPart) (*mbedtlsBuild, error) {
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
	if options.system() == "darwin" {
		// What SHA-512 asks the system of its processor is declared with
		// types that strict C11 leaves out on macOS.
		args = append(args, "-D_DARWIN_C_SOURCE")
	}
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
	// The glue includes the runtime's header, which is where the
	// program's own units find it.
	cache.include = program.include
	for _, dir := range mbedtlsIncludes {
		cache.includes = append(cache.includes, filepath.Join(root, filepath.FromSlash(dir)))
	}
	cache.includes = append(cache.includes, program.include)
	return &mbedtlsBuild{cache: cache, tree: tree, units: tree.unitsFor(part)}, nil
}

// object compiles one unit of the Mbed TLS build, or finds it already
// compiled.
func (b *mbedtlsBuild) object(unit string) (string, error) {
	return b.cache.object(unit, b.tree.files[unit])
}
