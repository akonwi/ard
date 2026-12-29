// What `ard/tls` and `ard/crypto/aead` are over: Mbed TLS
// (compiler/native/mbedtls).
//
// ---- TLS ----
//
// Mbed TLS never touches a socket here. What it sends is kept in a buffer
// for Ard to write to the connection, and what it reads comes from a
// buffer Ard fills from the connection; when that runs dry a call returns
// ARD_TLS_WANT, Ard reads more with its own timeouts, and calls again. So
// no call into this file waits, and a fiber that waits for the network
// waits as any other does.
//
// A connection is a handle, a number, into a table of what Mbed TLS keeps
// for it. All of that is allocated by Mbed TLS with malloc and is never
// seen by the collector; none of it points at anything the collector
// manages. It is freed by ard_tls_free.
//
// This file is compiled, with Mbed TLS, only into a program that calls it.
// It includes ard_rt.h, so a change to the runtime's header compiles it
// again.
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#ifdef _WIN32
#define _CRT_RAND_S
#endif
// The alert a server sent is read from where Mbed TLS keeps it.
#define MBEDTLS_ALLOW_PRIVATE_ACCESS
#include "ard_rt.h"

#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifndef _WIN32
#include <unistd.h>
#if defined(__APPLE__)
#include <sys/random.h>
#endif
#endif

#include "mbedtls/asn1.h"
#include "mbedtls/error.h"
#include "mbedtls/ssl.h"
#include "mbedtls/x509_crt.h"
#include "psa/crypto.h"

// What a call says when it has not failed.
enum {
  ARD_TLS_DONE = 0,
  // More is needed from the other side: write what ard_tls_output gives,
  // read from the connection, ard_tls_feed it, and call again.
  ARD_TLS_WANT = 1,
  // The other side said it has finished.
  ARD_TLS_END = 2,
};

typedef struct tls_buffer {
  uint8_t *data;
  size_t len, cap, at;
} tls_buffer;

typedef struct tls_conn {
  mbedtls_ssl_config conf;
  mbedtls_ssl_context ssl;
  mbedtls_x509_crt roots;
  int ciphers[16];
  const char *protocols[9];
  char *protocol_names[8];
  // Bytes from the other side not yet read by Mbed TLS, and bytes for the
  // other side not yet taken by Ard.
  tls_buffer in, out;
  // What the last read found, when it returned nothing.
  int64_t read_status;
  // The host the server is to show it is, and the first byte the server
  // sent, which tells whether what it sent was TLS at all; -1 until then.
  char host[256];
  int first;
  // Why the connection failed, once it has.
  char problem[256];
} tls_conn;

// The table of connections. A free slot is NULL.
static pthread_mutex_t tls_lock = PTHREAD_MUTEX_INITIALIZER;
static tls_conn **tls_table;
static int64_t tls_count;

static pthread_once_t tls_once = PTHREAD_ONCE_INIT;
static psa_status_t tls_init_status;

static void tls_init(void) { tls_init_status = psa_crypto_init(); }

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

static tls_conn *tls_get(int64_t handle) {
  tls_conn *conn = NULL;
  pthread_mutex_lock(&tls_lock);
  if (handle >= 0 && handle < tls_count) conn = tls_table[handle];
  pthread_mutex_unlock(&tls_lock);
  return conn;
}

static int buffer_put(tls_buffer *b, const uint8_t *data, size_t len) {
  if (b->at > 0 && b->at == b->len) b->at = b->len = 0;
  if (b->len + len > b->cap) {
    size_t cap = b->cap ? b->cap : 4096;
    while (cap < b->len + len) cap *= 2;
    uint8_t *grown = realloc(b->data, cap);
    if (!grown) return 0;
    b->data = grown;
    b->cap = cap;
  }
  memcpy(b->data + b->len, data, len);
  b->len += len;
  return 1;
}

static int tls_send(void *ctx, const unsigned char *data, size_t len) {
  tls_conn *conn = ctx;
  if (!buffer_put(&conn->out, data, len)) return MBEDTLS_ERR_SSL_ALLOC_FAILED;
  return (int)len;
}

static int tls_recv(void *ctx, unsigned char *data, size_t len) {
  tls_conn *conn = ctx;
  size_t have = conn->in.len - conn->in.at;
  if (have == 0) return MBEDTLS_ERR_SSL_WANT_READ;
  if (len > have) len = have;
  if (conn->first < 0) conn->first = conn->in.data[conn->in.at];
  memcpy(data, conn->in.data + conn->in.at, len);
  conn->in.at += len;
  return (int)len;
}

// A string of the program's own with the text of a C string in it.
static ard_str text_of(const char *text) {
  size_t len = strlen(text);
  if (len == 0) return (ard_str){(const uint8_t *)"", 0};
  return ard_str_dup((ard_str){(const uint8_t *)text, (int64_t)len});
}

// What an alert's number means.
static const char *alert_name(int code) {
  switch (code) {
  case 0: return "it has finished";
  case 10: return "a message it did not expect";
  case 20: return "a record that was not sealed right";
  case 22: return "a record too long";
  case 40: return "no way of talking that both sides have";
  case 42: return "a bad certificate";
  case 43: return "a certificate of a kind it does not take";
  case 45: return "a certificate out of date";
  case 46: return "a certificate it could not accept";
  case 47: return "something in the handshake that cannot be";
  case 48: return "a certificate signed by no one it knows";
  case 49: return "access denied";
  case 50: return "a message it could not read";
  case 51: return "a signature or a check that was wrong";
  case 70: return "a version of TLS it does not speak";
  case 71: return "security below what it asks";
  case 80: return "a fault of its own";
  case 86: return "a fallback it does not allow";
  case 90: return "the user gave up";
  case 109: return "something missing from the handshake";
  case 110: return "something in the handshake it does not take";
  case 112: return "a name it does not serve";
  case 116: return "that a certificate is required of the client";
  case 120: return "none of the protocols asked for";
  }
  return NULL;
}

// Whether Mbed TLS looked at the server's certificate and found fault.
static int verified(tls_conn *conn) {
  uint32_t flags = mbedtls_ssl_get_verify_result(&conn->ssl);
  return flags != 0 && flags != (uint32_t)-1;
}

// Why the server's certificate was not trusted, from what Mbed TLS found.
static void untrusted(tls_conn *conn) {
  uint32_t flags = mbedtls_ssl_get_verify_result(&conn->ssl);
  const char *host = conn->host;
  if (flags & MBEDTLS_X509_BADCERT_CN_MISMATCH) {
    snprintf(conn->problem, sizeof conn->problem, "tls: x509: the certificate is not for %s", host);
  } else if (flags & MBEDTLS_X509_BADCERT_FUTURE) {
    snprintf(conn->problem, sizeof conn->problem, "tls: x509: the certificate does not hold yet");
  } else if (flags & MBEDTLS_X509_BADCERT_EXPIRED) {
    snprintf(conn->problem, sizeof conn->problem, "tls: x509: the certificate is out of date");
  } else if (flags & MBEDTLS_X509_BADCERT_KEY_USAGE) {
    snprintf(conn->problem, sizeof conn->problem, "tls: x509: the certificate's key is not one to sign with");
  } else if (flags & MBEDTLS_X509_BADCERT_EXT_KEY_USAGE) {
    snprintf(conn->problem, sizeof conn->problem, "tls: x509: the certificate is not one for a server to show");
  } else if (flags & (MBEDTLS_X509_BADCERT_BAD_MD | MBEDTLS_X509_BADCERT_BAD_PK | MBEDTLS_X509_BADCERT_BAD_KEY)) {
    snprintf(conn->problem, sizeof conn->problem,
             "tls: x509: the certificate of %s is signed, or holds a key, in a way that is not trusted", host);
  } else {
    // Not signed by one that is trusted, or by one that may not sign it.
    snprintf(conn->problem, sizeof conn->problem,
             "tls: x509: nothing this machine trusts vouches for the certificate of %s", host);
  }
}

// What Mbed TLS says of a failure, as a sentence: "SSL - The handshake
// negotiation failed" is "the handshake negotiation failed".
static void described(int code, char *out, size_t size) {
  char why[200];
  mbedtls_strerror(code, why, sizeof why);
  const char *text = why;
  const char *dash = strstr(why, " - ");
  if (dash && dash - why < 8) text = dash + 3;
  snprintf(out, size, "%s", text);
  if (out[0] >= 'A' && out[0] <= 'Z' && !(out[1] >= 'A' && out[1] <= 'Z')) out[0] = (char)(out[0] - 'A' + 'a');
}

// What a call that failed says, as Ard reports it. The common failures are
// worded as the rest of Ard words them; the others are Mbed TLS's own.
static int64_t tls_fail(tls_conn *conn, int code) {
  char why[200];
  if (conn->first >= 0 && conn->first != MBEDTLS_SSL_MSG_HANDSHAKE && conn->first != MBEDTLS_SSL_MSG_ALERT &&
      !mbedtls_ssl_is_handshake_over(&conn->ssl)) {
    snprintf(conn->problem, sizeof conn->problem, "tls: what the server sent is not TLS");
  } else if (code == MBEDTLS_ERR_X509_CERT_VERIFY_FAILED ||
             (code == MBEDTLS_ERR_SSL_BAD_CERTIFICATE && verified(conn))) {
    // A certificate refused for what it says, as well as for who signed
    // it: Mbed TLS checks what the key may do while it reads the message.
    untrusted(conn);
  } else if (code == MBEDTLS_ERR_SSL_FATAL_ALERT_MESSAGE && conn->ssl.in_msg) {
    int alert = conn->ssl.in_msg[1];
    const char *name = alert_name(alert);
    if (name) {
      snprintf(conn->problem, sizeof conn->problem, "tls: the server gave up, saying: %s", name);
    } else {
      snprintf(conn->problem, sizeof conn->problem, "tls: the server gave up, saying: alert %d", alert);
    }
  } else if (code == MBEDTLS_ERR_SSL_INVALID_MAC) {
    snprintf(conn->problem, sizeof conn->problem, "tls: a record that is not what the other side sealed");
  } else if ((code <= MBEDTLS_ERR_ASN1_OUT_OF_DATA && code >= MBEDTLS_ERR_ASN1_INVALID_DATA) ||
             (-code >= 0x2000 && -code < 0x3000)) {
    // A certificate that is not written as DER is, or as X.509 is: Mbed
    // TLS's X.509 errors are those from 0x2000 to 0x3000, and it says
    // nothing of the ASN.1 ones on their own.
    if (-code >= 0x2000) {
      described(code, why, sizeof why);
      snprintf(conn->problem, sizeof conn->problem, "tls: the server's certificate cannot be read: %s", why);
    } else {
      snprintf(conn->problem, sizeof conn->problem, "tls: the server's certificate cannot be read");
    }
  } else if ((code <= -0x80 && code > -0xa0) || code == -0x70) {
    // A failure of PSA's, which Mbed TLS passes on as it is, or as one of
    // hardware: something of the server's, as a key or a message, that
    // the crypto could not take.
    snprintf(conn->problem, sizeof conn->problem,
             "tls: what the server sent could not be used (Mbed TLS error -0x%04x)", -code);
  } else {
    described(code, why, sizeof why);
    snprintf(conn->problem, sizeof conn->problem, "tls: %s", why);
  }
  return code < 0 ? code : -1;
}

// ard_tls_new starts a connection as a client, to a server that is to show
// it is `host`. `protocols` are offered by ALPN. `ciphers` say which AEADs
// to offer, most wanted first: 0 ChaCha20-Poly1305, 1 AES-128-GCM, 2
// AES-256-GCM. `versions` is 0 for TLS 1.2 and 1.3, 1 for 1.3 alone.
// Returns the handle. What can fail here is only memory running out, which
// ends the program.
int64_t ard_tls_new(ard_str host, ard_list protocols, ard_list ciphers, int64_t versions) {
  pthread_once(&tls_once, tls_init);
  if (tls_init_status != PSA_SUCCESS) ard_panic_cstr("tls: the crypto library would not start");
  tls_conn *conn = calloc(1, sizeof *conn);
  if (!conn) ard_panic_cstr("tls: out of memory");
  mbedtls_ssl_config_init(&conn->conf);
  mbedtls_ssl_init(&conn->ssl);
  mbedtls_x509_crt_init(&conn->roots);
  int status = mbedtls_ssl_config_defaults(&conn->conf, MBEDTLS_SSL_IS_CLIENT, MBEDTLS_SSL_TRANSPORT_STREAM,
                                           MBEDTLS_SSL_PRESET_DEFAULT);
  if (status != 0) ard_panic_cstr("tls: the configuration would not start");
  mbedtls_ssl_conf_authmode(&conn->conf, MBEDTLS_SSL_VERIFY_REQUIRED);
  mbedtls_ssl_conf_ca_chain(&conn->conf, &conn->roots, NULL);
  mbedtls_ssl_conf_min_tls_version(&conn->conf,
                                   versions == 1 ? MBEDTLS_SSL_VERSION_TLS1_3 : MBEDTLS_SSL_VERSION_TLS1_2);
  mbedtls_ssl_conf_max_tls_version(&conn->conf, MBEDTLS_SSL_VERSION_TLS1_3);

  // Each AEAD is offered for TLS 1.3, and for 1.2 with ECDHE and either
  // kind of certificate.
  int n = 0;
  const int64_t *wanted = ciphers.ptr;
  for (int64_t i = 0; i < ciphers.len && i < 3; i++) {
    switch (wanted[i]) {
    case 0:
      conn->ciphers[n++] = MBEDTLS_TLS1_3_CHACHA20_POLY1305_SHA256;
      break;
    case 1:
      conn->ciphers[n++] = MBEDTLS_TLS1_3_AES_128_GCM_SHA256;
      break;
    case 2:
      conn->ciphers[n++] = MBEDTLS_TLS1_3_AES_256_GCM_SHA384;
      break;
    }
  }
  if (versions != 1) {
    for (int64_t i = 0; i < ciphers.len && i < 3; i++) {
      switch (wanted[i]) {
      case 0:
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256;
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256;
        break;
      case 1:
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256;
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256;
        break;
      case 2:
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384;
        conn->ciphers[n++] = MBEDTLS_TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384;
        break;
      }
    }
  }
  conn->ciphers[n] = 0;
  mbedtls_ssl_conf_ciphersuites(&conn->conf, conn->ciphers);

  const ard_str *names = protocols.ptr;
  int64_t count = protocols.len < 8 ? protocols.len : 8;
  for (int64_t i = 0; i < count; i++) {
    char *name = malloc((size_t)names[i].len + 1);
    if (!name) ard_panic_cstr("tls: out of memory");
    memcpy(name, names[i].ptr, (size_t)names[i].len);
    name[names[i].len] = '\0';
    conn->protocol_names[i] = name;
    conn->protocols[i] = name;
  }
  conn->protocols[count] = NULL;
  if (count > 0) mbedtls_ssl_conf_alpn_protocols(&conn->conf, conn->protocols);

  if (mbedtls_ssl_setup(&conn->ssl, &conn->conf) != 0) ard_panic_cstr("tls: out of memory");
  size_t len = host.len < (int64_t)sizeof conn->host - 1 ? (size_t)host.len : sizeof conn->host - 1;
  memcpy(conn->host, host.ptr, len);
  conn->host[len] = '\0';
  conn->first = -1;
  mbedtls_ssl_set_hostname(&conn->ssl, conn->host);
  mbedtls_ssl_set_bio(&conn->ssl, conn, tls_send, tls_recv, NULL);

  pthread_mutex_lock(&tls_lock);
  int64_t handle = -1;
  for (int64_t i = 0; i < tls_count; i++) {
    if (!tls_table[i]) {
      handle = i;
      break;
    }
  }
  if (handle < 0) {
    tls_conn **grown = realloc(tls_table, (size_t)(tls_count + 16) * sizeof *grown);
    if (!grown) ard_panic_cstr("tls: out of memory");
    memset(grown + tls_count, 0, 16 * sizeof *grown);
    tls_table = grown;
    handle = tls_count;
    tls_count += 16;
  }
  tls_table[handle] = conn;
  pthread_mutex_unlock(&tls_lock);
  return handle;
}

// ard_tls_root trusts a certificate, given as DER, before the handshake.
// A certificate Mbed TLS cannot read is left out, as one the system keeps
// and Ard's x509 cannot read is.
int64_t ard_tls_root(int64_t handle, ard_list der) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  return mbedtls_x509_crt_parse_der(&conn->roots, der.ptr, (size_t)der.len) == 0 ? 0 : -1;
}

// ard_tls_feed gives Mbed TLS bytes read from the other side.
int64_t ard_tls_feed(int64_t handle, ard_list data) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  return buffer_put(&conn->in, data.ptr, (size_t)data.len) ? 0 : -1;
}

// ard_tls_output takes what is waiting to be written to the other side.
ard_list ard_tls_output(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  if (!conn || conn->out.len == conn->out.at) return (ard_list){NULL, 0, 0};
  int64_t len = (int64_t)(conn->out.len - conn->out.at);
  ard_list bytes = ard_list_make(len, len, 1, 1);
  memcpy(bytes.ptr, conn->out.data + conn->out.at, (size_t)len);
  conn->out.at = conn->out.len = 0;
  return bytes;
}

// ard_tls_handshake goes on with the handshake: ARD_TLS_DONE once it is
// done, ARD_TLS_WANT when more is needed from the other side, or a number
// below zero with the reason in ard_tls_error.
int64_t ard_tls_handshake(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  int status = mbedtls_ssl_handshake(&conn->ssl);
  if (status == 0) return ARD_TLS_DONE;
  if (status == MBEDTLS_ERR_SSL_WANT_READ || status == MBEDTLS_ERR_SSL_WANT_WRITE) return ARD_TLS_WANT;
  return tls_fail(conn, status);
}

// ard_tls_read returns at most `max` bytes the other side sent. When it
// returns none, ard_tls_read_status says why: ARD_TLS_WANT, ARD_TLS_END,
// or a failure.
ard_list ard_tls_read(int64_t handle, int64_t max) {
  tls_conn *conn = tls_get(handle);
  ard_list none = {NULL, 0, 0};
  if (!conn) return none;
  if (max <= 0) {
    conn->read_status = ARD_TLS_DONE;
    return none;
  }
  if (max > 16384) max = 16384;
  uint8_t buffer[16384];
  for (;;) {
    int got = mbedtls_ssl_read(&conn->ssl, buffer, (size_t)max);
    if (got > 0) {
      ard_list bytes = ard_list_make(got, got, 1, 1);
      memcpy(bytes.ptr, buffer, (size_t)got);
      mbedtls_platform_zeroize(buffer, (size_t)got);
      conn->read_status = ARD_TLS_DONE;
      return bytes;
    }
    switch (got) {
    case 0:
      // A record with nothing in it: the connection does not end until the
      // other side says so, since Ard's reads never report an end to
      // Mbed TLS, and Mbed TLS limits how many come in a row.
      continue;
    case MBEDTLS_ERR_SSL_PEER_CLOSE_NOTIFY:
      conn->read_status = ARD_TLS_END;
      return none;
    case MBEDTLS_ERR_SSL_WANT_READ:
    case MBEDTLS_ERR_SSL_WANT_WRITE:
      conn->read_status = ARD_TLS_WANT;
      return none;
    case MBEDTLS_ERR_SSL_RECEIVED_NEW_SESSION_TICKET:
      // A ticket for a later connection, which this side does not keep.
      continue;
    default:
      conn->read_status = tls_fail(conn, got);
      return none;
    }
  }
}

int64_t ard_tls_read_status(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  return conn ? conn->read_status : -1;
}

// ard_tls_write seals all of `data`; it is then in ard_tls_output.
int64_t ard_tls_write(int64_t handle, ard_list data) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  const uint8_t *at = data.ptr;
  size_t left = (size_t)data.len;
  while (left > 0) {
    int wrote = mbedtls_ssl_write(&conn->ssl, at, left);
    if (wrote < 0) return tls_fail(conn, wrote);
    at += wrote;
    left -= (size_t)wrote;
  }
  return ARD_TLS_DONE;
}

// ard_tls_close says to the other side that this side has finished; what
// it says is then in ard_tls_output.
int64_t ard_tls_close(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  int status = mbedtls_ssl_close_notify(&conn->ssl);
  return status == 0 ? ARD_TLS_DONE : tls_fail(conn, status);
}

// ard_tls_free lets a connection go.
int64_t ard_tls_free(int64_t handle) {
  pthread_mutex_lock(&tls_lock);
  tls_conn *conn = NULL;
  if (handle >= 0 && handle < tls_count) {
    conn = tls_table[handle];
    tls_table[handle] = NULL;
  }
  pthread_mutex_unlock(&tls_lock);
  if (!conn) return -1;
  mbedtls_ssl_free(&conn->ssl);
  mbedtls_ssl_config_free(&conn->conf);
  mbedtls_x509_crt_free(&conn->roots);
  for (int i = 0; i < 8; i++) free(conn->protocol_names[i]);
  if (conn->in.data) mbedtls_platform_zeroize(conn->in.data, conn->in.cap);
  free(conn->in.data);
  free(conn->out.data);
  free(conn);
  return 0;
}

// ard_tls_error is why a connection failed.
ard_str ard_tls_error(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  return text_of(conn ? conn->problem : "tls: the connection is closed");
}

// ard_tls_protocol is the protocol the server chose by ALPN, or "".
ard_str ard_tls_protocol(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  const char *name = conn ? mbedtls_ssl_get_alpn_protocol(&conn->ssl) : NULL;
  return text_of(name ? name : "");
}

// ard_tls_cipher is the AEAD the connection seals with: 0 ChaCha20-Poly1305,
// 1 AES-128-GCM, 2 AES-256-GCM.
int64_t ard_tls_cipher(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return -1;
  switch (mbedtls_ssl_get_ciphersuite_id_from_ssl(&conn->ssl)) {
  case MBEDTLS_TLS1_3_CHACHA20_POLY1305_SHA256:
  case MBEDTLS_TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256:
  case MBEDTLS_TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256:
    return 0;
  case MBEDTLS_TLS1_3_AES_128_GCM_SHA256:
  case MBEDTLS_TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256:
  case MBEDTLS_TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256:
    return 1;
  case MBEDTLS_TLS1_3_AES_256_GCM_SHA384:
  case MBEDTLS_TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384:
  case MBEDTLS_TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384:
    return 2;
  }
  return -1;
}

// ard_tls_version is the version of TLS spoken: "1.2" or "1.3".
ard_str ard_tls_version(int64_t handle) {
  tls_conn *conn = tls_get(handle);
  if (!conn) return text_of("");
  return text_of(mbedtls_ssl_get_version_number(&conn->ssl) == MBEDTLS_SSL_VERSION_TLS1_3 ? "1.3" : "1.2");
}

// ---- AEAD ----
//
// One call seals or opens one message: the key is handed to Mbed TLS for
// the call and destroyed after it. `cipher` is as for ard_tls_new: 0
// ChaCha20-Poly1305, 1 AES-128-GCM, 2 AES-256-GCM. ard/crypto/aead has
// checked the lengths of the key and the nonce.

static psa_key_id_t aead_key(int64_t cipher, ard_list key, psa_algorithm_t *alg) {
  pthread_once(&tls_once, tls_init);
  if (tls_init_status != PSA_SUCCESS) ard_panic_cstr("aead: the crypto library would not start");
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
