/*
 * The crypto half of Mbed TLS's configuration for Ard's native programs, in
 * place of tf-psa-crypto/include/psa/crypto_config.h: what the TLS client
 * of ard_mbedtls_config.h needs, and no more.
 */
#define TF_PSA_CRYPTO_CONFIG_VERSION 0x01000000

/* Ciphers: AES-GCM and ChaCha20-Poly1305. */
#define PSA_WANT_ALG_CHACHA20_POLY1305 1
#define PSA_WANT_ALG_GCM 1
#define PSA_WANT_KEY_TYPE_AES 1
#define PSA_WANT_KEY_TYPE_CHACHA20 1

/* Hashes, and what TLS makes its keys with. SHA-1 is here only so that a
 * certificate signed with it can be read: servers still send such roots at
 * the end of a chain, and a chain Mbed TLS cannot read fails whole. The
 * default profile of certificates does not take a SHA-1 signature, nor
 * does TLS. */
#define PSA_WANT_ALG_SHA_1 1
#define PSA_WANT_ALG_SHA_256 1
#define PSA_WANT_ALG_SHA_384 1
#define PSA_WANT_ALG_SHA_512 1
#define PSA_WANT_ALG_HMAC 1
#define PSA_WANT_ALG_HKDF 1
#define PSA_WANT_ALG_HKDF_EXTRACT 1
#define PSA_WANT_ALG_HKDF_EXPAND 1
#define PSA_WANT_ALG_TLS12_PRF 1
#define PSA_WANT_KEY_TYPE_DERIVE 1
#define PSA_WANT_KEY_TYPE_HMAC 1
#define PSA_WANT_KEY_TYPE_RAW_DATA 1

/* Agreeing on a key: X25519 and the NIST curves. */
#define PSA_WANT_ALG_ECDH 1
#define PSA_WANT_ECC_MONTGOMERY_255 1
#define PSA_WANT_ECC_SECP_R1_256 1
#define PSA_WANT_ECC_SECP_R1_384 1
#define PSA_WANT_ECC_SECP_R1_521 1
#define PSA_WANT_KEY_TYPE_ECC_KEY_PAIR_BASIC 1
#define PSA_WANT_KEY_TYPE_ECC_KEY_PAIR_IMPORT 1
#define PSA_WANT_KEY_TYPE_ECC_KEY_PAIR_EXPORT 1
#define PSA_WANT_KEY_TYPE_ECC_KEY_PAIR_GENERATE 1

/* Checking signatures: ECDSA and RSA. */
#define PSA_WANT_ALG_ECDSA 1
#define PSA_WANT_ALG_RSA_PKCS1V15_SIGN 1
#define PSA_WANT_ALG_RSA_PSS 1
#define PSA_WANT_KEY_TYPE_ECC_PUBLIC_KEY 1
#define PSA_WANT_KEY_TYPE_RSA_PUBLIC_KEY 1
/* TLS 1.2's ECDHE-RSA asks for this, though a client only checks. */
#define PSA_WANT_KEY_TYPE_RSA_KEY_PAIR_BASIC 1

#define MBEDTLS_HAVE_TIME
#define MBEDTLS_HAVE_TIME_DATE
/* The time is the runtime's (rt/mbedtls/crypto.c): the system's, but for
 * while x509::verify checks certificates at the time it was given. */
#include <time.h>
time_t ard_mbedtls_time(time_t *now);
#define MBEDTLS_PLATFORM_TIME_MACRO ard_mbedtls_time
#define MBEDTLS_PLATFORM_C

#define MBEDTLS_MD_C
#define MBEDTLS_PK_C
#define MBEDTLS_PK_PARSE_C
#define MBEDTLS_ASN1_PARSE_C
#define MBEDTLS_ASN1_WRITE_C

#define MBEDTLS_PSA_CRYPTO_C
/* Random bytes come from the system's own source, through the runtime
 * (rt/mbedtls/crypto.c), as every other random byte of an Ard program does. */
#define MBEDTLS_PSA_CRYPTO_EXTERNAL_RNG
#define MBEDTLS_PSA_KEY_STORE_DYNAMIC

/* An Ard program runs its fibers on several threads. */
#define MBEDTLS_THREADING_C
#define MBEDTLS_THREADING_PTHREAD

#define MBEDTLS_AESNI_C
#define MBEDTLS_AESCE_C
#define MBEDTLS_ECP_NIST_OPTIM
#define MBEDTLS_HAVE_ASM

/* SHA-256 and SHA-512 with the instructions of 64-bit Arm for them, on a
 * processor that has them, which Linux, macOS and Windows are asked; the C
 * otherwise. On another processor these are turned off where they are
 * read. */
#define MBEDTLS_SHA256_USE_ARMV8_A_CRYPTO_IF_PRESENT
#define MBEDTLS_SHA512_USE_A64_CRYPTO_IF_PRESENT
