package native

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"fmt"
	"strings"
	"testing"
)

// TestMbedTLSPartOfAProgram checks that a program is built with as much of
// Mbed TLS as what it calls needs, and no more: a program that does not
// use it is built without it, and one that seals a message without the
// units of TLS.
func TestMbedTLSPartOfAProgram(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   MbedTLSPart
	}{
		{"nothing of it", `
use ard/io
fn main() { io::print("hi") }
`, MbedTLSNone},
		{"a hash", `
use ard/crypto/sha2
use ard/io
fn main() { io::print("{sha2::sha256([1, 2, 3]).size()}") }
`, MbedTLSHash},
		{"a tag", `
use ard/crypto/hmac
use ard/crypto/sha2
use ard/io
fn main() { io::print("{hmac::sum(sha2::Hash::sha256, [1], [2]).size()}") }
`, MbedTLSCrypto},
		{"a key exchange", `
use ard/crypto/x25519
use ard/io
fn main() { io::print("{x25519::public_key([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32]).size()}") }
`, MbedTLSCrypto},
		{"a cipher", `
use ard/crypto/aead
use ard/io
fn main() {
  let key = aead::Cipher::aes_128_gcm.key([0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0])
  io::print("{key.seal([0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0], [], []).size()}")
}
`, MbedTLSCrypto},
		{"a certificate checked", `
use ard/crypto/x509
fn main() { let _ = x509::verify([], x509::roots(""), "example.com", 0) }
`, MbedTLSX509},
		{"a connection", `
use ard/tls
fn main() { let _ = tls::dial("example.com:443") }
`, MbedTLSTLS},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, err := frontendForTest("main.ard", tt.source)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			lowered, err := Lower(program)
			if err != nil {
				t.Fatal(err)
			}
			if lowered.MbedTLS != tt.want {
				t.Fatalf("built with part %d of Mbed TLS, want %d", lowered.MbedTLS, tt.want)
			}
		})
	}
}

// TestMbedTLSUnitsOfAPart checks which of Mbed TLS's units each part
// compiles: each takes in those before it, and crypto alone takes none of
// the units of X.509 or of TLS.
func TestMbedTLSUnitsOfAPart(t *testing.T) {
	tree, err := loadMbedTLS()
	if err != nil {
		t.Fatal(err)
	}
	has := func(units []string, unit string) bool {
		for _, one := range units {
			if one == unit {
				return true
			}
		}
		return false
	}
	hash := tree.unitsFor(MbedTLSHash)
	crypto := tree.unitsFor(MbedTLSCrypto)
	all := tree.unitsFor(MbedTLSTLS)
	// Hashing is SHA-2 alone: Mbed TLS's own SHA-256 and SHA-512, and what
	// they stand on, with none of PSA.
	if !has(hash, "ard/hash.c") || !has(hash, "tf-psa-crypto/drivers/builtin/src/sha256.c") || len(hash) > 5 {
		t.Fatalf("hashing's units: %v", hash)
	}
	for _, unit := range hash {
		if !has(crypto, unit) {
			t.Errorf("hashing compiles %s, and crypto does not", unit)
		}
	}
	if !has(crypto, "ard/crypto.c") || has(crypto, "ard/tls.c") {
		t.Fatalf("crypto's glue: %v", crypto)
	}
	// Checking certificates takes Mbed TLS's X.509 and nothing of TLS.
	certificates := tree.unitsFor(MbedTLSX509)
	if !has(certificates, "ard/x509.c") || !has(certificates, "library/x509_crt.c") || has(certificates, "library/ssl_tls.c") {
		t.Fatalf("X.509's units: %v", certificates)
	}
	for _, unit := range crypto {
		if strings.HasPrefix(unit, "library/") {
			t.Errorf("crypto compiles %s, which is of X.509 or TLS", unit)
		}
		if !has(all, unit) {
			t.Errorf("crypto compiles %s, and TLS does not", unit)
		}
	}
	if !has(all, "ard/tls.c") || !has(all, "library/ssl_tls.c") {
		t.Fatalf("TLS's units: %v", all)
	}
	if len(tree.unitsFor(MbedTLSNone)) != 0 {
		t.Fatal("no part compiles units")
	}
}

// TestHasherOfAnotherHash checks that a hasher given the state of another
// hash, as its fields let a program do, gives a digest of its own length
// and writes nothing past it: SHA-384 and SHA-512 keep states of one size,
// and the state says which it is, and how much it writes. What it gives
// is the start of the other's digest.
func TestHasherOfAnotherHash(t *testing.T) {
	expectOutput(t, `
use ard/crypto/sha2
use ard/encoding/hex
use ard/io
fn main() {
  let wide = &mut sha2::Hash::sha512.new()
  wide.write("abc".bytes())
  let narrow = &mut sha2::Hash::sha384.new()
  narrow.state = wide.state
  let digest = narrow.sum()
  io::print("{digest.size()} {hex::encode(wide.sum()).starts_with(hex::encode(digest))}")
}
`, "48 true\n")
}

// TestRSAKeysAsChecked checks that a signature is checked only with a key
// rsa::public_key would give, however the key was made, and that PSS is
// taken only with a salt as long as the digest.
func TestRSAKeysAsChecked(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	large, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	message := []byte("signed")
	wide := sha512.Sum512(message)
	// A key of 1024 bits has room for a salt of 62 bytes beside a digest
	// of SHA-512, not of 64.
	pss, err := rsa.SignPSS(rand.Reader, small, crypto.SHA512, wide[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto})
	if err != nil {
		t.Fatal(err)
	}
	narrow := sha256.Sum256(message)
	old, err := rsa.SignPKCS1v15(rand.Reader, large, crypto.SHA256, narrow[:])
	if err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf(`
use ard/crypto/rsa
use ard/crypto/sha2
use ard/encoding/hex
use ard/io

fn unhex(text: Str) [Byte] {
  hex::decode(text).expect("digits")
}

fn main() {
  let small = rsa::public_key(unhex("%x")).expect("a key")
  io::print("{small.verify_pss(sha2::Hash::sha512, sha2::sha512("signed".bytes()), unhex("%x"))}")
  let large = rsa::public_key(unhex("%x")).expect("a key")
  let digest = sha2::sha256("signed".bytes())
  io::print("{large.verify(sha2::Hash::sha256, digest, unhex("%x"))}")
  // The exponent written in more bytes than a key's may be.
  let padded = rsa::PublicKey{modulus: large.modulus, exponent: [0, 0, 1, 0, 1]}
  io::print("{padded.verify(sha2::Hash::sha256, digest, unhex("%x"))}")
}
`, x509.MarshalPKCS1PublicKey(&small.PublicKey), pss, x509.MarshalPKCS1PublicKey(&large.PublicKey), old, old)
	expectOutput(t, source, "false\ntrue\nfalse\n")
}
