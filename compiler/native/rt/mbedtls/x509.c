// `x509::verify` of ard/crypto/x509, over Mbed TLS's checking of
// certificates: the same checking a connection of ard/tls does, so that
// the two give the same answer for the same chain. See ard_mbedtls.h.
//
// Ard reads the certificates and gives them here as they were shown, as
// DER, each after its length; Mbed TLS reads them again for itself.
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#include "ard_mbedtls.h"

#include <stdio.h>

#include "mbedtls/asn1.h"
#include "mbedtls/oid.h"
#include "mbedtls/x509_crt.h"

void ard_mbedtls_untrusted(uint32_t flags, const char *host, char *out, size_t size) {
  if (flags & MBEDTLS_X509_BADCERT_CN_MISMATCH) {
    snprintf(out, size, "x509: the certificate is not for %s", host);
  } else if (flags & MBEDTLS_X509_BADCERT_FUTURE) {
    snprintf(out, size, "x509: the certificate does not hold yet");
  } else if (flags & MBEDTLS_X509_BADCERT_EXPIRED) {
    snprintf(out, size, "x509: the certificate is out of date");
  } else if (flags & MBEDTLS_X509_BADCERT_KEY_USAGE) {
    snprintf(out, size, "x509: the certificate's key is not one to sign with");
  } else if (flags & MBEDTLS_X509_BADCERT_EXT_KEY_USAGE) {
    snprintf(out, size, "x509: the certificate is not one for a server to show");
  } else if (flags & (MBEDTLS_X509_BADCERT_BAD_MD | MBEDTLS_X509_BADCERT_BAD_PK | MBEDTLS_X509_BADCERT_BAD_KEY)) {
    snprintf(out, size, "x509: the certificate of %s is signed, or holds a key, in a way that is not trusted", host);
  } else {
    // Not signed by one that is trusted, or by one that may not sign it.
    snprintf(out, size, "x509: nothing this machine trusts vouches for the certificate of %s", host);
  }
}

// dates is what was found of when the certificates hold: whether the
// first does not, and the first above it that does not, named as a person
// is told which it is, by its common name.
typedef struct dates {
  uint32_t first;
  uint32_t above;
  char name[128];
} dates;

// noted is what Mbed TLS calls with each certificate of the way it found,
// and the faults it found with it.
static int noted(void *context, mbedtls_x509_crt *crt, int depth, uint32_t *flags) {
  dates *found = context;
  uint32_t faults = *flags & (MBEDTLS_X509_BADCERT_EXPIRED | MBEDTLS_X509_BADCERT_FUTURE);
  if (depth == 0) found->first = faults;
  if (depth == 0 || faults == 0 || found->above != 0) return 0;
  found->above = faults;
  snprintf(found->name, sizeof found->name, "the one above it");
  for (const mbedtls_x509_name *part = &crt->subject; part != NULL; part = part->next) {
    if (part->oid.p != NULL && MBEDTLS_OID_CMP(MBEDTLS_OID_AT_CN, &part->oid) == 0) {
      int size = part->val.len < sizeof found->name ? (int)part->val.len : (int)sizeof found->name - 1;
      snprintf(found->name, sizeof found->name, "%.*s", size, (const char *)part->val.p);
      break;
    }
  }
  return 0;
}

// read takes each certificate of `ders` into `into`, and gives how many
// of them Mbed TLS could read. Each is its length, in four bytes with the
// greatest first, and then its DER, which is to be one certificate and no
// more. One that is not, or that Mbed TLS cannot read, is passed over;
// with `first`, the first is given in `*first` as read or not.
static int read(mbedtls_x509_crt *into, ard_list ders, int *first) {
  if (first) *first = 0;
  if (ders.len <= 0) return 0;
  const uint8_t *at = ders.ptr;
  const uint8_t *end = at + ders.len;
  int count = 0;
  for (int index = 0; end - at >= 4; index++) {
    size_t size = (size_t)at[0] << 24 | (size_t)at[1] << 16 | (size_t)at[2] << 8 | (size_t)at[3];
    at += 4;
    if (size > (size_t)(end - at)) break;
    // A SEQUENCE that fills it, which Mbed TLS would otherwise read and
    // pass over what follows.
    unsigned char *inside = (unsigned char *)at;
    size_t length = 0;
    int whole = size > 0 &&
                mbedtls_asn1_get_tag(&inside, at + size, &length, MBEDTLS_ASN1_CONSTRUCTED | MBEDTLS_ASN1_SEQUENCE) == 0 &&
                (size_t)(inside - at) + length == size;
    int ok = whole && mbedtls_x509_crt_parse_der(into, at, size) == 0;
    if (index == 0 && first) *first = ok;
    count += ok;
    at += size;
  }
  return count;
}

// ard_x509_verify checks that the first certificate of `shown` is for
// `host`, holds at `now`, in seconds since 1970, may be what a server
// shows, and is vouched for by one of `roots`, through the others of
// `shown` where it takes them. It gives "" when it is, and why not when
// it is not.
ard_str ard_x509_verify(ard_list shown, ard_list roots, ard_str host, int64_t now) {
  ard_mbedtls_start();
  char name[256];
  if (host.len >= (int64_t)sizeof name || memchr(host.ptr, 0, (size_t)host.len)) {
    return ard_mbedtls_text("x509: the certificate is not for that host");
  }
  memcpy(name, host.ptr, (size_t)host.len);
  name[host.len] = 0;

  mbedtls_x509_crt chain, trusted;
  mbedtls_x509_crt_init(&chain);
  mbedtls_x509_crt_init(&trusted);
  int leaf = 0;
  read(&chain, shown, &leaf);
  read(&trusted, roots, NULL);
  char why[300] = "";
  if (!leaf) {
    snprintf(why, sizeof why, "x509: the certificate could not be read");
  } else {
    uint32_t flags = 0;
    dates found = {0};
    ard_mbedtls_pin_time(now);
    int failed = mbedtls_x509_crt_verify_with_profile(&chain, &trusted, NULL, &mbedtls_x509_crt_profile_default,
                                                      name, &flags, noted, &found);
    ard_mbedtls_unpin_time();
    // What a connection of ard/tls asks of the certificate a server shows
    // besides: that its key may sign, and that it is for a server.
    if (mbedtls_x509_crt_check_key_usage(&chain, MBEDTLS_X509_KU_DIGITAL_SIGNATURE) != 0) {
      flags |= MBEDTLS_X509_BADCERT_KEY_USAGE;
    }
    if (mbedtls_x509_crt_check_extended_key_usage(&chain, MBEDTLS_OID_SERVER_AUTH,
                                                  MBEDTLS_OID_SIZE(MBEDTLS_OID_SERVER_AUTH)) != 0) {
      flags |= MBEDTLS_X509_BADCERT_EXT_KEY_USAGE;
    }
    if ((flags & MBEDTLS_X509_BADCERT_CN_MISMATCH) == 0 && found.first == 0 && found.above != 0) {
      snprintf(why, sizeof why, "x509: the certificate of %s %s", found.name,
               found.above & MBEDTLS_X509_BADCERT_EXPIRED ? "is out of date" : "does not hold yet");
    } else if (flags != 0) {
      ard_mbedtls_untrusted(flags, name, why, sizeof why);
    } else if (failed != 0) {
      snprintf(why, sizeof why, "x509: the certificate of %s could not be checked", name);
    }
  }
  mbedtls_x509_crt_free(&chain);
  mbedtls_x509_crt_free(&trusted);
  return ard_mbedtls_text(why);
}
