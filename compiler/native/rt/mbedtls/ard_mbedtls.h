// What the runtime's glue over Mbed TLS (compiler/native/mbedtls) shares:
// the program's random bytes for it, starting its crypto, and making text.
//
// The glue is three files, each compiled into a program only when it calls
// what is in it (mbedtls.go): hash.c, for `ard/crypto/sha2`, which needs
// nothing of Mbed TLS but its hashes; crypto.c, for the rest of
// `ard/crypto`, over PSA; and tls.c, for `ard/tls` and `x509::verify`.
// Each includes ard_rt.h, so a change to the runtime's header compiles it
// again.
#ifndef ARD_MBEDTLS_H
#define ARD_MBEDTLS_H

#include "ard_rt.h"

#include <stdint.h>
#include <string.h>

// ard_mbedtls_start starts Mbed TLS's crypto, once, and ends the program
// if it cannot be started.
void ard_mbedtls_start(void);

// ard_mbedtls_text is a string of the program's own with the text of a C
// string in it.
ard_str ard_mbedtls_text(const char *text);

// ard_mbedtls_untrusted words why Mbed TLS did not trust a certificate, from
// the flags its checking gave, as `x509: ...`. `host` is the host it was to
// be for.
void ard_mbedtls_untrusted(uint32_t flags, const char *host, char *out, size_t size);

#endif
