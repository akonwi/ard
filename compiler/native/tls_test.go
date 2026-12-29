package native

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// tlsAuthority is a certificate that signs others, made for one test, and
// the file of PEM a client trusts it by.
type tlsAuthority struct {
	certificate *x509.Certificate
	key         any
	file        string
}

var tlsSerial int64

// tlsCertificate makes a certificate for a key, signed by parent, or by
// itself when there is none.
func tlsCertificate(t *testing.T, name string, key any, public any, authority bool, parent *tlsAuthority) (*x509.Certificate, []byte) {
	t.Helper()
	tlsSerial++
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(tlsSerial),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  authority,
	}
	if authority {
		template.KeyUsage = x509.KeyUsageCertSign
	} else {
		template.KeyUsage = x509.KeyUsageDigitalSignature
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.DNSNames = []string{"localhost"}
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent.certificate, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, public, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return certificate, der
}

// newTLSAuthority makes a certificate that signs others, on the curve
// given, signed by parent or by itself.
func newTLSAuthority(t *testing.T, name string, curve elliptic.Curve, parent *tlsAuthority) *tlsAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate, der := tlsCertificate(t, name, key, &key.PublicKey, true, parent)
	file := filepath.Join(t.TempDir(), "roots.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	return &tlsAuthority{certificate: certificate, key: key, file: file}
}

// serverCertificate makes what a server shows: a certificate for
// localhost with a key of the kind named, signed by parent, with the
// certificates between it and the root after it.
func serverCertificate(t *testing.T, kind string, parent *tlsAuthority, between ...*tlsAuthority) tls.Certificate {
	t.Helper()
	var key, public any
	switch kind {
	case "rsa":
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		key, public = k, &k.PublicKey
	case "p384":
		k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, public = k, &k.PublicKey
	default:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, public = k, &k.PublicKey
	}
	_, der := tlsCertificate(t, "localhost", key, public, false, parent)
	shown := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	for _, one := range between {
		shown.Certificate = append(shown.Certificate, one.certificate.Raw)
	}
	return shown
}

// tlsServer is a server on this machine that speaks TLS as Go does. What
// each connection's handshake came to is kept, for a test of what the
// client told the server.
type tlsServer struct {
	address string
	mu      sync.Mutex
	errors  []string
}

func (s *tlsServer) failed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.errors, "; ")
}

// startTLSServer listens and gives each connection that completes the
// handshake to serve.
func startTLSServer(t *testing.T, config *tls.Config, serve func(*tls.Conn)) *tlsServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	server := &tlsServer{address: listener.Addr().String()}
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				conn := tls.Server(raw, config)
				conn.SetDeadline(time.Now().Add(20 * time.Second))
				if err := conn.Handshake(); err != nil {
					server.mu.Lock()
					server.errors = append(server.errors, err.Error())
					server.mu.Unlock()
					return
				}
				serve(conn)
			}()
		}
	}()
	return server
}

// echoBack sends a connection whatever comes in on it.
func echoBack(conn *tls.Conn) {
	io.Copy(conn, conn)
	conn.Close()
}

// TestTLS runs a client written in Ard against servers that speak TLS as
// Go's own implementation does: each cipher, each kind of key, and each
// way a handshake is to be refused.
func TestTLS(t *testing.T) {
	if !socketsSupported() {
		t.Skipf("the native runtime has no socket poller for this system yet")
	}
	source, err := os.ReadFile(filepath.Join("testdata", "tls", "client.ard"))
	if err != nil {
		t.Fatal(err)
	}
	client := buildForTest(t, string(source))
	run := func(t *testing.T, env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(client, args...)
		cmd.Env = append(os.Environ(), env...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("the client failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
		return strings.TrimSpace(stdout.String())
	}

	root := newTLSAuthority(t, "the root", elliptic.P256(), nil)
	between := newTLSAuthority(t, "the one between", elliptic.P384(), root)
	stranger := newTLSAuthority(t, "another root", elliptic.P256(), nil)
	plain := serverCertificate(t, "p256", root)
	modern := func(shown tls.Certificate) *tls.Config {
		return &tls.Config{Certificates: []tls.Certificate{shown}, MinVersion: tls.VersionTLS13}
	}

	t.Run("each cipher", func(t *testing.T) {
		server := startTLSServer(t, modern(plain), echoBack)
		for asked, name := range map[string]string{"chacha": "ChaCha20-Poly1305", "aes128": "AES-128-GCM", "aes256": "AES-256-GCM"} {
			got := run(t, nil, "echo", server.address, "localhost", root.file, asked, "-")
			if want := "echoed 119253 bytes, sealed with " + name + ", speaking []"; got != want {
				t.Errorf("%s: got %q, want %q", asked, got, want)
			}
		}
	})

	t.Run("each kind of key", func(t *testing.T) {
		for _, kind := range []string{"p256", "p384", "rsa"} {
			// The one on P-384 is signed by a certificate between it and
			// the root, which the server shows with it.
			shown := serverCertificate(t, kind, root)
			if kind == "p384" {
				shown = serverCertificate(t, kind, between, between)
			}
			server := startTLSServer(t, modern(shown), echoBack)
			got := run(t, nil, "echo", server.address, "localhost", root.file, "-", "-")
			if want := "echoed 119253 bytes, sealed with ChaCha20-Poly1305, speaking []"; got != want {
				t.Errorf("%s: got %q, want %q", kind, got, want)
			}
		}
	})

	t.Run("by address", func(t *testing.T) {
		server := startTLSServer(t, modern(plain), echoBack)
		got := run(t, nil, "echo", server.address, "127.0.0.1", root.file, "-", "-")
		if !strings.HasPrefix(got, "echoed 119253 bytes") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("a protocol chosen", func(t *testing.T) {
		config := modern(plain)
		config.NextProtos = []string{"h2", "http/1.1"}
		server := startTLSServer(t, config, echoBack)
		for asked, want := range map[string]string{
			"spdy/3,http/1.1": "echoed 119253 bytes, sealed with ChaCha20-Poly1305, speaking [http/1.1]",
			"-":               "echoed 119253 bytes, sealed with ChaCha20-Poly1305, speaking []",
			"spdy/3":          "failed: tls: the server gave up, saying: none of the protocols asked for",
		} {
			if got := run(t, nil, "echo", server.address, "localhost", root.file, "-", asked); got != want {
				t.Errorf("%s: got %q, want %q", asked, got, want)
			}
		}
	})

	t.Run("a certificate asked of the client", func(t *testing.T) {
		config := modern(plain)
		config.ClientAuth = tls.RequestClientCert
		server := startTLSServer(t, config, echoBack)
		got := run(t, nil, "echo", server.address, "localhost", root.file, "-", "-")
		if !strings.HasPrefix(got, "echoed 119253 bytes") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("refused", func(t *testing.T) {
		older := modern(plain)
		older.MinVersion, older.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		other := modern(plain)
		other.CurvePreferences = []tls.CurveID{tls.CurveP256}
		tests := []struct {
			name   string
			config *tls.Config
			host   string
			roots  string
			want   string
			// What the server is to have been told, when the client is
			// the one that gave up.
			told string
		}{
			{name: "a certificate for another name", config: modern(plain), host: "example.org", roots: root.file,
				want: "failed: tls: x509: the certificate is not for example.org", told: "bad certificate"},
			{name: "a certificate no one trusted vouches for", config: modern(plain), host: "localhost", roots: stranger.file,
				want: "failed: tls: x509: nothing this machine trusts vouches for the certificate of localhost", told: "bad certificate"},
			{name: "a certificate whose signer is not shown", config: modern(serverCertificate(t, "p384", between)), host: "localhost", roots: root.file,
				want: "failed: tls: x509: nothing this machine trusts vouches for the certificate of localhost", told: "bad certificate"},
			{name: "a server with only an older TLS", config: older, host: "localhost", roots: root.file,
				want: "failed: tls: the server gave up, saying: a version of TLS it does not speak; it may speak only a TLS older than 1.3, which is not spoken here"},
			{name: "a server with no key exchange in common", config: other, host: "localhost", roots: root.file,
				want: "failed: tls: the server gave up, saying: no way of talking that both sides have; it may speak only a TLS older than 1.3, which is not spoken here"},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				server := startTLSServer(t, test.config, echoBack)
				if got := run(t, nil, "echo", server.address, test.host, test.roots, "-", "-"); got != test.want {
					t.Errorf("got %q, want %q", got, test.want)
				}
				if test.told == "" {
					return
				}
				// The server learns of the alert a moment after the client
				// has printed why it gave up.
				deadline := time.Now().Add(5 * time.Second)
				for !strings.Contains(server.failed(), test.told) && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if told := server.failed(); !strings.Contains(told, test.told) {
					t.Errorf("the server was told %q, want %q", told, test.told)
				}
			})
		}
	})

	t.Run("the end", func(t *testing.T) {
		said := startTLSServer(t, modern(plain), func(conn *tls.Conn) {
			conn.Write(make([]byte, 100000))
			conn.Close()
		})
		if got, want := run(t, nil, "drain", said.address, "localhost", root.file), "100000 bytes, then the end"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		// A connection that is cut, with nothing said, is not taken for
		// one that ended: someone between could have cut it.
		cut := startTLSServer(t, modern(plain), func(conn *tls.Conn) {
			conn.Write(make([]byte, 100000))
			conn.NetConn().Close()
		})
		if got, want := run(t, nil, "drain", cut.address, "localhost", root.file), "100000 bytes, then tls: the connection ended without the server saying it had finished"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("a record changed on the way", func(t *testing.T) {
		server := startTLSServer(t, modern(plain), func(conn *tls.Conn) {
			conn.Write(make([]byte, 400000))
			conn.Close()
		})
		// Between the two, something that passes every byte on but one:
		// the last byte of the twentieth record the server sends, which is
		// part of what seals a record of the data.
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			near, err := listener.Accept()
			if err != nil {
				return
			}
			defer near.Close()
			far, err := net.Dial("tcp", server.address)
			if err != nil {
				return
			}
			defer far.Close()
			go io.Copy(far, near)
			header := make([]byte, 5)
			for count := 1; ; count++ {
				if _, err := io.ReadFull(far, header); err != nil {
					return
				}
				body := make([]byte, int(header[3])<<8|int(header[4]))
				if _, err := io.ReadFull(far, body); err != nil {
					return
				}
				if count == 20 {
					body[len(body)-1] ^= 1
				}
				if _, err := near.Write(append(header, body...)); err != nil {
					return
				}
			}
		}()
		got := run(t, nil, "drain", listener.Addr().String(), "localhost", root.file)
		if !strings.HasSuffix(got, "bytes, then tls: a record that is not what the other side sealed") || strings.HasPrefix(got, "400000 ") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("https", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/hello", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "hello %s over %s", r.URL.Query().Get("name"), r.TLS.NegotiatedProtocol)
		})
		mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/hello?name=again", http.StatusFound)
		})
		mux.HandleFunc("/large", func(w http.ResponseWriter, r *http.Request) {
			// Sent in pieces, with no length said first.
			for i := 0; i < 50; i++ {
				w.Write(bytes.Repeat([]byte{'x'}, 10000))
				w.(http.Flusher).Flush()
			}
		})
		server := &http.Server{Handler: mux, TLSConfig: modern(plain)}
		go server.ServeTLS(listener, "", "")
		defer server.Close()
		base := "https://localhost:" + fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
		trusting := []string{"SSL_CERT_FILE=" + root.file}
		for path, want := range map[string]string{
			"/hello?name=ard": "200 hello ard over http/1.1",
			"/moved":          "200 hello again over http/1.1",
			"/large":          "200 500000 bytes",
			"/nowhere":        "404 404 page not found",
		} {
			if got := run(t, trusting, "get", base+path); got != want {
				t.Errorf("%s: got %q, want %q", path, got, want)
			}
		}
		// The certificates trusted are the ones the machine has, or the
		// file that names others; this server's is in neither.
		got := run(t, []string{"SSL_CERT_FILE=" + stranger.file}, "get", base+"/hello")
		if want := "failed: tls: x509: nothing this machine trusts vouches for the certificate of localhost"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("with the collector off", func(t *testing.T) {
		// The same client, built to free what it allocates itself: it
		// frees all of it, and nothing twice.
		owned := filepath.Join(t.TempDir(), "client")
		buildWithoutCollector(t, string(source), BuildOptions{Output: owned})
		server := startTLSServer(t, modern(plain), echoBack)
		for _, asked := range []string{"chacha", "aes128", "aes256"} {
			cmd := exec.Command(owned, "echo", server.address, "localhost", root.file, asked, "-")
			cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("the client failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
			}
			if got := stdout.String(); !strings.HasPrefix(got, "echoed 119253 bytes") {
				t.Errorf("%s: got %q", asked, got)
			}
			var collections, live int
			if _, err := fmt.Sscanf(stderr.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
				t.Fatalf("stderr = %q: %v", stderr.String(), err)
			}
			if collections != 0 || live > 32 {
				t.Errorf("%s: %d collections and %d objects live at exit, want 0 and at most 32", asked, collections, live)
			}
		}
	})

	t.Run("keys changed part of the way", func(t *testing.T) {
		// Go's server has no way to be told to change its keys, and
		// OpenSSL's has: a line of `K` typed to it changes them and asks
		// the client to change its own, and `k` changes only the server's.
		openssl, err := exec.LookPath("openssl")
		if err != nil {
			t.Skip("openssl is not installed")
		}
		dir := t.TempDir()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		_, der := tlsCertificate(t, "localhost", key, &key.PublicKey, false, root)
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
		os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
		os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)
		// A port that was free a moment ago: OpenSSL's server has to be
		// told one.
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := probe.Addr().String()
		probe.Close()
		server := exec.Command(openssl, "s_server", "-accept", address, "-cert", certFile, "-key", keyFile, "-tls1_3")
		typed, err := server.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		var said bytes.Buffer
		server.Stdout = &said
		server.Stderr = &said
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			typed.Close()
			server.Process.Kill()
			server.Wait()
		}()
		// Wait until it is listening.
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			conn, err := net.Dial("tcp", address)
			if err == nil {
				conn.Close()
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		go func() {
			// Each line is typed alone, with time for the one before to
			// be taken: a `K` counts only at the start of what is read.
			for _, line := range []string{"one", "K", "two", "k", "three"} {
				time.Sleep(400 * time.Millisecond)
				io.WriteString(typed, line+"\n")
			}
		}()
		got := run(t, nil, "chat", address, "localhost", root.file)
		if want := "heard one two three"; got != want {
			t.Fatalf("got %q, want %q\nthe server said:\n%s", got, want, said.String())
		}
		// What the client wrote after each change reached the server,
		// which could only read it with the client's new keys.
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(said.String(), "reply 3 to") && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		for _, reply := range []string{"reply 1 to 4 bytes", "reply 2 to 4 bytes", "reply 3 to 6 bytes"} {
			if !strings.Contains(said.String(), reply) {
				t.Errorf("the server did not read %q; it said:\n%s", reply, said.String())
			}
		}
	})
}
