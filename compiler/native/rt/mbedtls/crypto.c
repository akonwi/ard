// The parts of `ard/crypto` that are over PSA, Mbed TLS's crypto, and what
// every part of the glue but hash.c starts it with. See ard_mbedtls.h.
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#ifdef _WIN32
#define _CRT_RAND_S
#endif
#include "ard_mbedtls.h"

#include <pthread.h>
#include <stdlib.h>
#ifndef _WIN32
#include <unistd.h>
#if defined(__APPLE__)
#include <sys/random.h>
#endif
#endif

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
