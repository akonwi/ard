// `ard/crypto/sha2`, over Mbed TLS's own SHA-256 and SHA-512. See
// ard_mbedtls.h.
//
// A hash in the making is an Ard value, `sha2::Hasher`, and Ard has no way
// to free what C allocates for it when it is no longer used. So what Mbed
// TLS keeps of a hash, its context, is kept in the value itself, as bytes:
// each call is given those bytes, works on a context of its own made from
// them, and gives back the bytes of what it made. Nothing outlives a call.
//
// The contexts are declared in Mbed TLS's private headers, as are the
// functions over them: PSA has hashes in the making too, but holds them in
// an operation that cannot be moved to an Ard value and back. This is the
// one place the glue relies on a private header, and what it relies on is
// held to two things:
//
//   - The contexts are the size the Ard values are made with. A release
//     of Mbed TLS that changes one fails to compile here, rather than
//     hashing with a context cut short.
//   - A context is made only by mbedtls_shaXXX_init and _starts, and
//     duplicated only by mbedtls_shaXXX_clone, which is what Mbed TLS says
//     may be done with one. Bytes become a context only by being copied
//     whole into an object of the context's type, which is then cloned
//     into the context a call works on; and a context becomes bytes only
//     by being copied whole, as C copies any object. Clone is itself such
//     a copy: the contexts hold numbers and bytes and nothing that points.
#define MBEDTLS_DECLARE_PRIVATE_IDENTIFIERS
#include "ard_mbedtls.h"

#include "mbedtls/platform_util.h"
#include "mbedtls/private/sha256.h"
#include "mbedtls/private/sha512.h"

// How many bytes the context of each hash is, which is how many the Ard
// value holds.
#define ARD_SHA256_STATE 104
#define ARD_SHA512_STATE 216

_Static_assert(sizeof(mbedtls_sha256_context) == ARD_SHA256_STATE,
               "Mbed TLS's SHA-256 context is not the size ard/crypto/sha2 keeps");
_Static_assert(sizeof(mbedtls_sha512_context) == ARD_SHA512_STATE,
               "Mbed TLS's SHA-512 context is not the size ard/crypto/sha2 keeps");

// Which hash, as ard/crypto/sha2 numbers them.
enum { ARD_SHA256 = 0, ARD_SHA384 = 1, ARD_SHA512 = 2 };

static int64_t state_size(int64_t hash) { return hash == ARD_SHA256 ? ARD_SHA256_STATE : ARD_SHA512_STATE; }

static int64_t digest_size(int64_t hash) {
  switch (hash) {
  case ARD_SHA256:
    return 32;
  case ARD_SHA384:
    return 48;
  default:
    return 64;
  }
}

// The context the bytes of a hasher hold, which a call works on.
typedef union hash_context {
  mbedtls_sha256_context narrow;
  mbedtls_sha512_context wide;
} hash_context;

// load makes ctx a clone of the context the bytes of a hasher hold.
static void load(int64_t hash, ard_list state, hash_context *ctx) {
  if (state.len != state_size(hash)) ard_panic_cstr("sha2: a hasher that is not one");
  hash_context held;
  if (hash == ARD_SHA256) {
    memcpy(&held.narrow, state.ptr, sizeof held.narrow);
    mbedtls_sha256_init(&ctx->narrow);
    mbedtls_sha256_clone(&ctx->narrow, &held.narrow);
  } else {
    memcpy(&held.wide, state.ptr, sizeof held.wide);
    mbedtls_sha512_init(&ctx->wide);
    mbedtls_sha512_clone(&ctx->wide, &held.wide);
  }
  mbedtls_platform_zeroize(&held, sizeof held);
}

static ard_list kept(int64_t hash, const hash_context *ctx) {
  int64_t size = state_size(hash);
  ard_list out = ard_list_make(size, size, 1, 1);
  memcpy(out.ptr, hash == ARD_SHA256 ? (const void *)&ctx->narrow : (const void *)&ctx->wide, (size_t)size);
  return out;
}

static void forget(int64_t hash, hash_context *ctx) {
  if (hash == ARD_SHA256) {
    mbedtls_sha256_free(&ctx->narrow);
  } else {
    mbedtls_sha512_free(&ctx->wide);
  }
}

// ard_sha2_start gives the bytes of a hasher nothing has been written to.
ard_list ard_sha2_start(int64_t hash) {
  hash_context ctx;
  int failed;
  if (hash == ARD_SHA256) {
    mbedtls_sha256_init(&ctx.narrow);
    failed = mbedtls_sha256_starts(&ctx.narrow, 0);
  } else {
    mbedtls_sha512_init(&ctx.wide);
    failed = mbedtls_sha512_starts(&ctx.wide, hash == ARD_SHA384);
  }
  if (failed) ard_panic_cstr("sha2: Mbed TLS would not start a hash");
  ard_list out = kept(hash, &ctx);
  forget(hash, &ctx);
  return out;
}

// ard_sha2_write gives the bytes of a hasher that has taken `data` after
// what it had. The bytes it was given are left as they were.
ard_list ard_sha2_write(int64_t hash, ard_list state, ard_list data) {
  hash_context ctx;
  load(hash, state, &ctx);
  int failed = hash == ARD_SHA256 ? mbedtls_sha256_update(&ctx.narrow, data.ptr, (size_t)data.len)
                                  : mbedtls_sha512_update(&ctx.wide, data.ptr, (size_t)data.len);
  if (failed) ard_panic_cstr("sha2: Mbed TLS would not hash");
  ard_list out = kept(hash, &ctx);
  forget(hash, &ctx);
  return out;
}

// ard_sha2_sum gives the digest of all a hasher has taken. The hasher is
// left as it was: a clone of it is finished.
//
// The state says whether it is SHA-384 or SHA-512, which are of one size,
// and how long a digest it writes; and an Ard program can give a hasher
// another's state. So it is finished into room for the longer, and as
// much is given as the hash asked for is long.
ard_list ard_sha2_sum(int64_t hash, ard_list state) {
  hash_context ctx, done;
  load(hash, state, &ctx);
  uint8_t digest[64];
  int failed;
  if (hash == ARD_SHA256) {
    mbedtls_sha256_init(&done.narrow);
    mbedtls_sha256_clone(&done.narrow, &ctx.narrow);
    failed = mbedtls_sha256_finish(&done.narrow, digest);
  } else {
    mbedtls_sha512_init(&done.wide);
    mbedtls_sha512_clone(&done.wide, &ctx.wide);
    failed = mbedtls_sha512_finish(&done.wide, digest);
  }
  forget(hash, &done);
  forget(hash, &ctx);
  if (failed) ard_panic_cstr("sha2: Mbed TLS would not finish a hash");
  ard_list out = ard_list_from(digest, digest_size(hash), 1, 1);
  mbedtls_platform_zeroize(digest, sizeof digest);
  return out;
}

// ard_sha2_digest gives the digest of `data`, in one call.
ard_list ard_sha2_digest(int64_t hash, ard_list data) {
  ard_list out = ard_list_make(digest_size(hash), digest_size(hash), 1, 1);
  int failed = hash == ARD_SHA256 ? mbedtls_sha256(data.ptr, (size_t)data.len, out.ptr, 0)
                                  : mbedtls_sha512(data.ptr, (size_t)data.len, out.ptr, hash == ARD_SHA384);
  if (failed) ard_panic_cstr("sha2: Mbed TLS would not hash");
  return out;
}
