// The parts of `ard/crypto` that are over PSA, Mbed TLS's crypto, and what
// every part of the glue but hash.c starts it with. See ard_mbedtls.h.
//
// A key is handed to Mbed TLS for one call and destroyed after it: nothing
// is kept between calls, and nothing is left for the collector to free.
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#ifdef _WIN32
#define _CRT_RAND_S
#endif
#include "ard_mbedtls.h"

#include <pthread.h>
#include <stdlib.h>
#include <time.h>
#ifndef _WIN32
#include <unistd.h>
#if defined(__APPLE__)
#include <sys/random.h>
#endif
#endif

#include "mbedtls/asn1write.h"
#include "mbedtls/constant_time.h"
#include "mbedtls/platform_util.h"
#include "psa/crypto.h"

static pthread_once_t started = PTHREAD_ONCE_INIT;
static psa_status_t start_status;

static void start(void) { start_status = psa_crypto_init(); }

void ard_mbedtls_start(void) {
  pthread_once(&started, start);
  if (start_status != PSA_SUCCESS) ard_panic_cstr("crypto: Mbed TLS would not start");
}

ard_str ard_mbedtls_text(const char *text) {
  size_t len = strlen(text);
  if (len == 0) return (ard_str){(const uint8_t *)"", 0};
  return ard_str_dup((ard_str){(const uint8_t *)text, (int64_t)len});
}

static _Thread_local int pinned;
static _Thread_local time_t pinned_time;

void ard_mbedtls_pin_time(int64_t now) {
  pinned_time = (time_t)now;
  pinned = 1;
}

void ard_mbedtls_unpin_time(void) { pinned = 0; }

// The time Mbed TLS reads (ard_crypto_config.h).
time_t ard_mbedtls_time(time_t *now) {
  time_t t = pinned ? pinned_time : time(NULL);
  if (now) *now = t;
  return t;
}

// Random bytes, for Mbed TLS, from the system's own source, as the
// runtime's ard_random takes them.
psa_status_t mbedtls_psa_external_get_random(mbedtls_psa_external_random_context_t *context, uint8_t *output,
                                             size_t size, size_t *length) {
  (void)context;
  size_t left = size;
  uint8_t *at = output;
  while (left > 0) {
#ifdef _WIN32
    unsigned int word;
    size_t some = left < sizeof word ? left : sizeof word;
    if (rand_s(&word) != 0) return PSA_ERROR_INSUFFICIENT_ENTROPY;
    memcpy(at, &word, some);
#else
    size_t some = left < 256 ? left : 256;
    if (getentropy(at, some) != 0) return PSA_ERROR_INSUFFICIENT_ENTROPY;
#endif
    at += some;
    left -= some;
  }
  *length = size;
  return PSA_SUCCESS;
}

// Where a list's bytes are, for Mbed TLS, which is not to be handed NULL
// for an empty one.
static const uint8_t *bytes_of(ard_list list) { return list.len > 0 ? (const uint8_t *)list.ptr : (const uint8_t *)""; }

// The hash ard/crypto/sha2 numbers `hash`: 0 SHA-256, 1 SHA-384, 2
// SHA-512.
static psa_algorithm_t hash_of(int64_t hash) {
  switch (hash) {
  case 0:
    return PSA_ALG_SHA_256;
  case 1:
    return PSA_ALG_SHA_384;
  default:
    return PSA_ALG_SHA_512;
  }
}

// ---- HMAC and HKDF ----

// ard_hmac_sum gives the tag of `message` under `key`.
ard_list ard_hmac_sum(int64_t hash, ard_list key, ard_list message) {
  ard_mbedtls_start();
  psa_algorithm_t alg = PSA_ALG_HMAC(hash_of(hash));
  size_t size = PSA_HASH_LENGTH(hash_of(hash));
  // PSA takes no key of no bytes, nor one longer than it keeps. HMAC fills
  // a key out to a block with zeros, so a key of no bytes is the key of a
  // zero byte, and hashes one longer than a block down to a digest first,
  // as is done here.
  uint8_t digest[PSA_HASH_MAX_SIZE];
  const uint8_t *bytes = key.ptr;
  size_t length = (size_t)key.len;
  if (length == 0) {
    digest[0] = 0;
    bytes = digest;
    length = 1;
  } else if (length > PSA_HASH_BLOCK_LENGTH(hash_of(hash))) {
    if (psa_hash_compute(hash_of(hash), key.ptr, length, digest, sizeof digest, &length) != PSA_SUCCESS) {
      ard_panic_cstr("hmac: Mbed TLS would not hash the key");
    }
    bytes = digest;
  }
  psa_key_attributes_t attributes = PSA_KEY_ATTRIBUTES_INIT;
  psa_set_key_type(&attributes, PSA_KEY_TYPE_HMAC);
  psa_set_key_usage_flags(&attributes, PSA_KEY_USAGE_SIGN_MESSAGE);
  psa_set_key_algorithm(&attributes, alg);
  psa_key_id_t id = 0;
  psa_status_t status = psa_import_key(&attributes, bytes, length, &id);
  mbedtls_platform_zeroize(digest, sizeof digest);
  if (status != PSA_SUCCESS) ard_panic_cstr("hmac: Mbed TLS would not take the key");
  ard_list out = ard_list_make((int64_t)size, (int64_t)size, 1, 1);
  size_t written = 0;
  status = psa_mac_compute(id, alg, bytes_of(message), (size_t)message.len, out.ptr, size, &written);
  psa_destroy_key(id);
  if (status != PSA_SUCCESS || written != size) ard_panic_cstr("hmac: Mbed TLS could not make the tag");
  return out;
}

// ard_ct_equal is 1 when two lists of the same length hold the same bytes,
// in a time that depends on the length alone.
int64_t ard_ct_equal(ard_list a, ard_list b) {
  if (a.len != b.len) return 0;
  return mbedtls_ct_memcmp(bytes_of(a), bytes_of(b), (size_t)a.len) == 0;
}

// derived runs a key derivation of PSA's to its end: `size` bytes from the
// inputs given, in order, each a step and its bytes.
static ard_list derived(psa_algorithm_t alg, size_t size, int count, const psa_key_derivation_step_t *steps,
                        const ard_list *inputs) {
  ard_mbedtls_start();
  psa_key_derivation_operation_t op = PSA_KEY_DERIVATION_OPERATION_INIT;
  psa_status_t status = psa_key_derivation_setup(&op, alg);
  for (int i = 0; i < count && status == PSA_SUCCESS; i++) {
    status = psa_key_derivation_input_bytes(&op, steps[i], bytes_of(inputs[i]), (size_t)inputs[i].len);
  }
  ard_list out = ard_list_make((int64_t)size, (int64_t)size, 1, 1);
  if (status == PSA_SUCCESS) status = psa_key_derivation_output_bytes(&op, out.ptr, size);
  psa_key_derivation_abort(&op);
  if (status != PSA_SUCCESS) ard_panic_cstr("hkdf: Mbed TLS could not derive the key");
  return out;
}

// ard_hkdf_extract gives a key of the hash's size from a secret and a salt.
ard_list ard_hkdf_extract(int64_t hash, ard_list salt, ard_list secret) {
  const psa_key_derivation_step_t steps[] = {PSA_KEY_DERIVATION_INPUT_SALT, PSA_KEY_DERIVATION_INPUT_SECRET};
  const ard_list inputs[] = {salt, secret};
  return derived(PSA_ALG_HKDF_EXTRACT(hash_of(hash)), PSA_HASH_LENGTH(hash_of(hash)), 2, steps, inputs);
}

// ard_hkdf_expand gives `size` bytes from a key of the hash's size, which
// ard/crypto/hkdf has checked, as it has that `size` is not more than the
// key gives.
ard_list ard_hkdf_expand(int64_t hash, ard_list key, ard_list info, int64_t size) {
  const psa_key_derivation_step_t steps[] = {PSA_KEY_DERIVATION_INPUT_SECRET, PSA_KEY_DERIVATION_INPUT_INFO};
  const ard_list inputs[] = {key, info};
  return derived(PSA_ALG_HKDF_EXPAND(hash_of(hash)), (size_t)size, 2, steps, inputs);
}

// ---- X25519 ----

// x25519_key imports a private key of 32 bytes, which ard/crypto/x25519
// has checked, for agreeing on a secret.
static psa_key_id_t x25519_key(ard_list key) {
  ard_mbedtls_start();
  psa_key_attributes_t attributes = PSA_KEY_ATTRIBUTES_INIT;
  psa_set_key_type(&attributes, PSA_KEY_TYPE_ECC_KEY_PAIR(PSA_ECC_FAMILY_MONTGOMERY));
  psa_set_key_bits(&attributes, 255);
  psa_set_key_usage_flags(&attributes, PSA_KEY_USAGE_DERIVE);
  psa_set_key_algorithm(&attributes, PSA_ALG_ECDH);
  psa_key_id_t id = 0;
  if (psa_import_key(&attributes, key.ptr, (size_t)key.len, &id) != PSA_SUCCESS) {
    ard_panic_cstr("x25519: Mbed TLS would not take the key");
  }
  return id;
}

// ard_x25519_public gives the public half of a key.
ard_list ard_x25519_public(ard_list key) {
  psa_key_id_t id = x25519_key(key);
  ard_list out = ard_list_make(32, 32, 1, 1);
  size_t length = 0;
  psa_status_t status = psa_export_public_key(id, out.ptr, 32, &length);
  psa_destroy_key(id);
  if (status != PSA_SUCCESS || length != 32) ard_panic_cstr("x25519: Mbed TLS could not make the public half");
  return out;
}

// ard_x25519_shared gives what a key and the other side's public half
// share, or nothing when Mbed TLS refuses the public half: one of the few
// that give the same secret whatever the key.
ard_list ard_x25519_shared(ard_list key, ard_list theirs) {
  psa_key_id_t id = x25519_key(key);
  ard_list out = ard_list_make(32, 32, 1, 1);
  size_t length = 0;
  psa_status_t status = psa_raw_key_agreement(PSA_ALG_ECDH, id, theirs.ptr, (size_t)theirs.len, out.ptr, 32, &length);
  psa_destroy_key(id);
  if (status != PSA_SUCCESS || length != 32) out.len = 0;
  return out;
}

// ---- Signatures ----
//
// Only checked: a public key is imported for one check and destroyed after
// it. A key Mbed TLS will not take, as a point that is not on its curve,
// checks no signature.

// verified says whether `signature` is the key's over `digest` by `alg`,
// with the key given as PSA writes it, and of `bits`, or 0 for as many as
// it is.
static int64_t verified(psa_key_type_t type, size_t bits, psa_algorithm_t alg, const uint8_t *key, size_t key_size,
                        ard_list digest, ard_list signature) {
  ard_mbedtls_start();
  psa_key_attributes_t attributes = PSA_KEY_ATTRIBUTES_INIT;
  psa_set_key_type(&attributes, type);
  psa_set_key_bits(&attributes, bits);
  psa_set_key_usage_flags(&attributes, PSA_KEY_USAGE_VERIFY_HASH);
  psa_set_key_algorithm(&attributes, alg);
  psa_key_id_t id = 0;
  if (psa_import_key(&attributes, key, key_size, &id) != PSA_SUCCESS) return 0;
  psa_status_t status =
      psa_verify_hash(id, alg, bytes_of(digest), (size_t)digest.len, bytes_of(signature), (size_t)signature.len);
  psa_destroy_key(id);
  return status == PSA_SUCCESS;
}

// ard_ecdsa_verify says whether `signature`, the two numbers of a
// signature each as long as the curve's and the first first, is the
// signature of `digest` by the key whose public half is `public`, a point
// as certificates write one. `curve` is 0 for P-256 and 1 for P-384. A
// digest longer than the curve's numbers has its first bytes used.
int64_t ard_ecdsa_verify(int64_t curve, ard_list public, ard_list digest, ard_list signature) {
  psa_key_type_t type = PSA_KEY_TYPE_ECC_PUBLIC_KEY(PSA_ECC_FAMILY_SECP_R1);
  return verified(type, curve == 0 ? 256 : 384, PSA_ALG_ECDSA_ANY, bytes_of(public), (size_t)public.len, digest,
                  signature);
}

// write_number writes a number, as bytes with the greatest first, as an
// INTEGER of DER, before `*at`, and gives how many bytes it wrote.
static int write_number(uint8_t **at, uint8_t *start, ard_list number) {
  const uint8_t *bytes = bytes_of(number);
  size_t size = (size_t)number.len;
  while (size > 1 && bytes[0] == 0) {
    bytes++;
    size--;
  }
  int written = mbedtls_asn1_write_raw_buffer(at, start, bytes, size);
  if (written < 0) return written;
  int more = 0;
  if (size == 0 || bytes[0] & 0x80) {
    more = mbedtls_asn1_write_raw_buffer(at, start, (const uint8_t *)"", 1);
    if (more < 0) return more;
  }
  int total = written + more;
  int header = mbedtls_asn1_write_len(at, start, (size_t)total);
  if (header < 0) return header;
  total += header;
  header = mbedtls_asn1_write_tag(at, start, MBEDTLS_ASN1_INTEGER);
  return header < 0 ? header : total + header;
}

// ard_rsa_verify says whether `signature` is the signature of `digest` by
// the RSA key of `modulus` and `exponent`, made with PSS when `pss` is 1,
// with a salt as long as the digest, and the older way, PKCS #1 v1.5,
// when it is 0. `hash` is as ard/crypto/sha2 numbers it. ard/crypto/rsa
// has checked that the modulus is not more than 4096 bits, which is the
// most Mbed TLS takes.
int64_t ard_rsa_verify(int64_t pss, int64_t hash, ard_list modulus, ard_list exponent, ard_list digest,
                       ard_list signature) {
  // The key as PSA takes it: the DER of a SEQUENCE of the two numbers,
  // written from the end.
  uint8_t der[600];
  uint8_t *at = der + sizeof der;
  int written = write_number(&at, der, exponent);
  int modulus_written = written < 0 ? written : write_number(&at, der, modulus);
  if (modulus_written < 0) return 0;
  written += modulus_written;
  int header = mbedtls_asn1_write_len(&at, der, (size_t)written);
  if (header < 0) return 0;
  written += header;
  header = mbedtls_asn1_write_tag(&at, der, MBEDTLS_ASN1_CONSTRUCTED | MBEDTLS_ASN1_SEQUENCE);
  if (header < 0) return 0;
  written += header;
  psa_algorithm_t alg = pss ? PSA_ALG_RSA_PSS(hash_of(hash)) : PSA_ALG_RSA_PKCS1V15_SIGN(hash_of(hash));
  return verified(PSA_KEY_TYPE_RSA_PUBLIC_KEY, 0, alg, at, (size_t)written, digest, signature);
}

// ---- AEAD ----
//
// One call seals or opens one message: the key is handed to Mbed TLS for
// the call and destroyed after it. `cipher` is as for ard_tls_new: 0
// ChaCha20-Poly1305, 1 AES-128-GCM, 2 AES-256-GCM. ard/crypto/aead has
// checked the lengths of the key and the nonce.

static psa_key_id_t aead_key(int64_t cipher, ard_list key, psa_algorithm_t *alg) {
  ard_mbedtls_start();
  psa_key_attributes_t attributes = PSA_KEY_ATTRIBUTES_INIT;
  *alg = cipher == 0 ? PSA_ALG_CHACHA20_POLY1305 : PSA_ALG_GCM;
  psa_set_key_type(&attributes, cipher == 0 ? PSA_KEY_TYPE_CHACHA20 : PSA_KEY_TYPE_AES);
  psa_set_key_bits(&attributes, (size_t)key.len * 8);
  psa_set_key_usage_flags(&attributes, PSA_KEY_USAGE_ENCRYPT | PSA_KEY_USAGE_DECRYPT);
  psa_set_key_algorithm(&attributes, *alg);
  psa_key_id_t id = 0;
  if (psa_import_key(&attributes, key.ptr, (size_t)key.len, &id) != PSA_SUCCESS) {
    ard_panic_cstr("aead: Mbed TLS would not take the key");
  }
  return id;
}

// ard_aead_seal returns the message made secret with its tag after it.
ard_list ard_aead_seal(int64_t cipher, ard_list key, ard_list nonce, ard_list message, ard_list extra) {
  psa_algorithm_t alg;
  psa_key_id_t id = aead_key(cipher, key, &alg);
  int64_t size = message.len + 16;
  ard_list out = ard_list_make(size, size, 1, 1);
  size_t length = 0;
  psa_status_t status = psa_aead_encrypt(id, alg, nonce.ptr, (size_t)nonce.len, extra.ptr, (size_t)extra.len,
                                         message.ptr, (size_t)message.len, out.ptr, (size_t)size, &length);
  psa_destroy_key(id);
  if (status != PSA_SUCCESS || (int64_t)length != size) ard_panic_cstr("aead: Mbed TLS could not seal the message");
  return out;
}

// ard_aead_open returns a byte that is 1 when what was sealed is as it was,
// and after it the message; or 0 alone, and nothing of the message, when
// it is not.
ard_list ard_aead_open(int64_t cipher, ard_list key, ard_list nonce, ard_list sealed, ard_list extra) {
  psa_algorithm_t alg;
  psa_key_id_t id = aead_key(cipher, key, &alg);
  int64_t size = sealed.len - 16;
  if (size < 0) size = 0;
  ard_list out = ard_list_make(size + 1, size + 1, 1, 1);
  uint8_t *plain = (uint8_t *)out.ptr + 1;
  size_t length = 0;
  psa_status_t status = psa_aead_decrypt(id, alg, nonce.ptr, (size_t)nonce.len, extra.ptr, (size_t)extra.len,
                                         sealed.ptr, (size_t)sealed.len, plain, (size_t)size, &length);
  psa_destroy_key(id);
  if (status != PSA_SUCCESS || (int64_t)length != size) {
    mbedtls_platform_zeroize(plain, (size_t)size);
    out.len = 1;
    ((uint8_t *)out.ptr)[0] = 0;
    return out;
  }
  ((uint8_t *)out.ptr)[0] = 1;
  return out;
}
