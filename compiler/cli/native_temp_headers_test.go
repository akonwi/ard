package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A build searches for its headers only in directories it owns. A file in
// the shared temporary directory named like one of the runtime's headers,
// Mbed TLS's, or an import's, changes nothing: the compiler is never run
// where such a file is found first, with the cache and without it.
func TestNativeBuildsIgnoreHeadersInTheTemporaryDirectory(t *testing.T) {
	requireNativeC(t)
	for _, cache := range []string{"on", "off"} {
		t.Run("cache "+cache, func(t *testing.T) {
			decoys := t.TempDir()
			for _, name := range []string{"ard_rt.h", "ard_case.h", "ard_win.h", "ard_program.h", "ard_export.h", "tf_psa_crypto_common.h", "point.h"} {
				decoy := "#error " + name + " is a decoy from the temporary directory\n"
				if err := os.WriteFile(filepath.Join(decoys, name), []byte(decoy), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"ffi/point/point.h": "int twice(int x);\n",
				"ffi/point/point.c": "#include \"point.h\"\nint twice(int x) { return 2 * x; }\n",
				"main.ard": `use ard/crypto/sha2
use ard/io
use c:ffi/point

fn main() {
  io::print("{point::twice(21)} {sha2::sha256("abc".bytes()).size()}")
}
`,
			})
			t.Setenv("ARD_CACHE_DIR", t.TempDir())
			t.Setenv("ARD_NATIVE_CACHE", cache)
			t.Setenv("TMPDIR", decoys)
			stdout, stderr, code := runWith(t, buildNativeC(t, mainPath))
			if code != 0 || stdout != "42 32\n" {
				t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
			}
		})
	}
}
