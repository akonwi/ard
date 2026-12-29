package native

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
)

// buildTLS13Example builds the client of testdata/tls13 over the TLS 1.3
// client written in Ard that examples/tls13 keeps, as a project of its
// own, for the example's tests.
func buildTLS13Example(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	example := filepath.Join("..", "..", "examples", "tls13")
	files := map[string]string{
		filepath.Join(example, "ard.toml"):               "ard.toml",
		filepath.Join(example, "tls13.ard"):              "tls13.ard",
		filepath.Join("testdata", "tls13", "client.ard"): "main.ard",
	}
	crypto, err := filepath.Glob(filepath.Join(example, "crypto", "*.ard"))
	if err != nil || len(crypto) == 0 {
		t.Fatalf("the example's crypto: %v", err)
	}
	for _, from := range crypto {
		files[from] = filepath.Join("crypto", filepath.Base(from))
	}
	if err := os.Mkdir(filepath.Join(dir, "crypto"), 0o755); err != nil {
		t.Fatal(err)
	}
	for from, to := range files {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var diagnostics bytes.Buffer
	loaded, err := frontend.LoadModuleWithOptions(filepath.Join(dir, "main.ard"), frontend.LoadOptions{
		GoResolver:       NewHostResolver(),
		TargetModules:    Modules(),
		DiagnosticWriter: &diagnostics,
	})
	if err != nil {
		t.Fatalf("frontend: %v\n%s", err, diagnostics.String())
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "client")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	return binary
}

// rawTLS is a server of TLS 1.3 written out a message at a time, for
// saying what Go's own server never would: a handshake with more in it
// than there is to be, and records after it that are not right. It has
// one cipher, AES-128-GCM, and one key exchange, X25519.
type rawTLS struct {
	shown tls.Certificate
	// More for the hello, in the open: before what it has to say, and
	// after.
	helloBefore, helloExtra []byte
	// Whether a record of the handshake with nothing in it comes after
	// the hello.
	hollow bool
	// What is said of each certificate.
	noted []byte
	// What is said of the connection, and bytes after it.
	said, saidAfter []byte
	// A request for the client's certificate, if there is to be one.
	request []byte
	// Bytes after the certificates, and after the signature.
	shownAfter, signedAfter []byte
	// What to do once the handshake is done.
	after func(c *rawConn)
}

// rawConn is one connection of a rawTLS: the keys each way and how many
// records have gone under them.
type rawConn struct {
	conn                net.Conn
	in, out             cipher.AEAD
	inIV, outIV         []byte
	inSeq, outSeq       uint64
	inSecret, outSecret []byte
	// What the next sealed record says it is, if not what one is to.
	outer byte
}

func rawExtract(salt, secret []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(secret)
	return mac.Sum(nil)
}

func rawExpand(secret []byte, label string, context []byte, size int) []byte {
	info := []byte{byte(size >> 8), byte(size), byte(len(label) + 6)}
	info = append(info, "tls13 "+label...)
	info = append(info, byte(len(context)))
	info = append(info, context...)
	mac := hmac.New(sha256.New, secret)
	mac.Write(info)
	mac.Write([]byte{1})
	return mac.Sum(nil)[:size]
}

func rawKeys(secret []byte) (cipher.AEAD, []byte) {
	block, err := aes.NewCipher(rawExpand(secret, "key", nil, 16))
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead, rawExpand(secret, "iv", nil, 12)
}

func rawMessage(kind byte, body []byte) []byte {
	return append([]byte{kind, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}

func rawNonce(iv []byte, seq uint64) []byte {
	nonce := append([]byte{}, iv...)
	for i := 0; i < 8; i++ {
		nonce[11-i] ^= byte(seq >> (8 * i))
	}
	return nonce
}

// writeWith and readWith change the keys for one way.
func (c *rawConn) writeWith(secret []byte) {
	c.out, c.outIV = rawKeys(secret)
	c.outSecret, c.outSeq = secret, 0
}

func (c *rawConn) readWith(secret []byte) {
	c.in, c.inIV = rawKeys(secret)
	c.inSecret, c.inSeq = secret, 0
}

// send seals one record: the body, its kind, and as many zeros after.
func (c *rawConn) send(kind byte, body []byte, padding int) {
	inner := append(append([]byte{}, body...), kind)
	inner = append(inner, make([]byte, padding)...)
	size := len(inner) + 16
	header := []byte{23, 3, 3, byte(size >> 8), byte(size)}
	if c.outer != 0 {
		header[0], c.outer = c.outer, 0
	}
	sealed := c.out.Seal(nil, rawNonce(c.outIV, c.outSeq), inner, header)
	c.outSeq++
	c.conn.Write(append(header, sealed...))
}

// finish says that the server has no more to send.
func (c *rawConn) finish() {
	c.send(21, []byte{1, 0}, 0)
}

// read gives the next record, opened if records are sealed by now. One
// that says only that keys are changing is passed over.
func (c *rawConn) read() (byte, []byte, error) {
	for {
		header := make([]byte, 5)
		if _, err := io.ReadFull(c.conn, header); err != nil {
			return 0, nil, err
		}
		body := make([]byte, int(header[3])<<8|int(header[4]))
		if _, err := io.ReadFull(c.conn, body); err != nil {
			return 0, nil, err
		}
		if header[0] == 20 {
			continue
		}
		if c.in == nil || header[0] != 23 {
			// In the open, as an alert is before the client has keys.
			return header[0], body, nil
		}
		opened, err := c.in.Open(nil, rawNonce(c.inIV, c.inSeq), body, header)
		if err != nil {
			return 0, nil, err
		}
		c.inSeq++
		opened = bytes.TrimRight(opened, "\x00")
		return opened[len(opened)-1], opened[:len(opened)-1], nil
	}
}

// told gives what the client next says of the connection: "alert 2 47"
// for an alert, and otherwise the kind of record it sent.
func (c *rawConn) told() string {
	kind, body, err := c.read()
	if err != nil {
		return err.Error()
	}
	if kind == 21 && len(body) == 2 {
		return fmt.Sprintf("alert %d %d", body[0], body[1])
	}
	return fmt.Sprintf("a record of kind %d, %x", kind, body)
}

// serve is the handshake with one client, and then whatever is to come
// after it.
func (s *rawTLS) serve(conn net.Conn) error {
	c := &rawConn{conn: conn}
	kind, hello, err := c.read()
	if err != nil {
		return err
	}
	if kind != 22 || len(hello) < 40 || hello[0] != 1 {
		return fmt.Errorf("the first record was not a hello")
	}
	body := hello[4:]
	at := 2 + 32
	session := body[at+1 : at+1+int(body[at])]
	at += 1 + len(session)
	at += 2 + (int(body[at])<<8 | int(body[at+1]))
	at += 1 + int(body[at])
	var theirs []byte
	for extensions := body[at+2:]; len(extensions) > 0; {
		size := int(extensions[2])<<8 | int(extensions[3])
		if int(extensions[0])<<8|int(extensions[1]) == 51 {
			// The length of the list, the group, the length of the key.
			theirs = extensions[4+6 : 4+6+32]
		}
		extensions = extensions[4+size:]
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	public, err := ecdh.X25519().NewPublicKey(theirs)
	if err != nil {
		return err
	}
	shared, err := private.ECDH(public)
	if err != nil {
		return err
	}

	random := make([]byte, 32)
	rand.Read(random)
	reply := append([]byte{3, 3}, random...)
	reply = append(reply, byte(len(session)))
	reply = append(reply, session...)
	reply = append(reply, 0x13, 0x01, 0)
	extensions := append(append([]byte{}, s.helloBefore...), 0, 43, 0, 2, 3, 4, 0, 51, 0, 36, 0, 0x1d, 0, 32)
	extensions = append(extensions, private.PublicKey().Bytes()...)
	extensions = append(extensions, s.helloExtra...)
	reply = append(reply, byte(len(extensions)>>8), byte(len(extensions)))
	reply = append(reply, extensions...)
	answer := rawMessage(2, reply)
	transcript := sha256.New()
	transcript.Write(hello)
	transcript.Write(answer)
	conn.Write(append([]byte{22, 3, 3, byte(len(answer) >> 8), byte(len(answer))}, answer...))

	zeros := make([]byte, 32)
	empty := sha256.Sum256(nil)
	handshake := rawExtract(rawExpand(rawExtract(zeros, zeros), "derived", empty[:], 32), shared)
	clientSecret := rawExpand(handshake, "c hs traffic", transcript.Sum(nil), 32)
	serverSecret := rawExpand(handshake, "s hs traffic", transcript.Sum(nil), 32)
	c.writeWith(serverSecret)
	c.readWith(clientSecret)
	say := func(kind byte, body []byte) {
		message := rawMessage(kind, body)
		transcript.Write(message)
		c.send(22, message, 0)
	}

	if s.hollow {
		c.send(22, nil, 0)
	}
	said := append([]byte{byte(len(s.said) >> 8), byte(len(s.said))}, s.said...)
	say(8, append(said, s.saidAfter...))
	if s.request != nil {
		say(13, s.request)
	}
	var list []byte
	for _, der := range s.shown.Certificate {
		list = append(list, byte(len(der)>>16), byte(len(der)>>8), byte(len(der)))
		list = append(list, der...)
		list = append(list, byte(len(s.noted)>>8), byte(len(s.noted)))
		list = append(list, s.noted...)
	}
	shown := []byte{0, byte(len(list) >> 16), byte(len(list) >> 8), byte(len(list))}
	shown = append(shown, list...)
	say(11, append(shown, s.shownAfter...))

	covered := bytes.Repeat([]byte{' '}, 64)
	covered = append(covered, "TLS 1.3, server CertificateVerify"...)
	covered = append(covered, 0)
	covered = append(covered, transcript.Sum(nil)...)
	digest := sha256.Sum256(covered)
	signature, err := ecdsa.SignASN1(rand.Reader, s.shown.PrivateKey.(*ecdsa.PrivateKey), digest[:])
	if err != nil {
		return err
	}
	signed := append([]byte{4, 3, byte(len(signature) >> 8), byte(len(signature))}, signature...)
	say(15, append(signed, s.signedAfter...))

	proof := hmac.New(sha256.New, rawExpand(serverSecret, "finished", nil, 32))
	proof.Write(transcript.Sum(nil))
	say(20, proof.Sum(nil))
	master := rawExtract(rawExpand(handshake, "derived", empty[:], 32), zeros)
	clientTraffic := rawExpand(master, "c ap traffic", transcript.Sum(nil), 32)
	serverTraffic := rawExpand(master, "s ap traffic", transcript.Sum(nil), 32)

	// The client's part: no certificate, if one was asked for, and its
	// proof. Anything else is the client giving up.
	for {
		kind, body, err := c.read()
		if err != nil {
			return err
		}
		if kind == 21 && len(body) == 2 {
			return fmt.Errorf("alert %d %d", body[0], body[1])
		}
		if kind == 22 && len(body) > 0 && body[0] == 20 {
			break
		}
	}
	c.writeWith(serverTraffic)
	c.readWith(clientTraffic)
	if s.after != nil {
		s.after(c)
	}
	return nil
}

// TestTLS13ExampleOfAServerThatIsWrong runs the TLS 1.3 client written in
// Ard (examples/tls13) against a server that says what a server may not:
// each thing is refused, with the server told why, and a connection that
// has failed stays failed. `ard/tls` is held to BoringSSL's runner in
// TestBogo.
func TestTLS13ExampleOfAServerThatIsWrong(t *testing.T) {
	if !socketsSupported() {
		t.Skipf("the native runtime has no socket poller for this system yet")
	}
	client := buildTLS13Example(t)
	root := newTLSAuthority(t, "the root", elliptic.P256(), nil)
	shown := serverCertificate(t, "p256", root)

	// The outcome of one connection: what the client printed, and what
	// the server made of it.
	run := func(t *testing.T, host string, server rawTLS) (string, string) {
		t.Helper()
		server.shown = shown
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		served := make(chan string, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				served <- err.Error()
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(20 * time.Second))
			if err := server.serve(conn); err != nil {
				served <- err.Error()
				return
			}
			served <- ""
		}()
		cmd := exec.Command(client, "drain", listener.Addr().String(), host, root.file)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("the client failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
		return strings.TrimSpace(stdout.String()), <-served
	}

	hello := func(c *rawConn) {
		c.send(23, []byte("hello"), 0)
		c.finish()
	}
	unknown := []byte{0xff, 0xa5, 0, 0}
	groups := []byte{0, 10, 0, 4, 0, 2, 0, 0x1d}
	// A ticket to pick the session up with: how long it lasts, what to
	// add to its age, a nonce, the ticket, and nothing more.
	ticket := rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 1, 7, 0, 3, 1, 2, 3, 0, 0})

	t.Run("a handshake", func(t *testing.T) {
		tests := []struct {
			name   string
			host   string
			server rawTLS
			want   string
			told   string
		}{
			{name: "a name taken", server: rawTLS{said: []byte{0, 0, 0, 0}, after: hello}, want: "5 bytes, then the end"},
			{name: "a name taken that was not given", host: "127.0.0.1", server: rawTLS{said: []byte{0, 0, 0, 0}},
				want: "failed: tls: the server says of the connection what it was not asked, 0", told: "alert 2 110"},
			{name: "as it is to be", server: rawTLS{said: groups, after: hello}, want: "5 bytes, then the end"},
			{name: "a hello that says more than it may", server: rawTLS{helloExtra: unknown},
				want: "failed: tls: a hello from the server that says what it cannot say there, 65445", told: "alert 2 47"},
			{name: "a hello that says its version twice", server: rawTLS{helloExtra: []byte{0, 43, 0, 2, 3, 4}},
				want: "failed: tls: a hello from the server that says what it cannot say there, 43", told: "alert 2 47"},
			{name: "a hello that says its version twice, the first time as none", server: rawTLS{helloBefore: []byte{0, 43, 0, 2, 0, 0}},
				want: "failed: tls: a hello from the server that says what it cannot say there, 43", told: "alert 2 47"},
			{name: "a hello that gives its key twice, the first time as none", server: rawTLS{helloBefore: []byte{0, 51, 0, 4, 0, 0x1d, 0, 0}},
				want: "failed: tls: a hello from the server that says what it cannot say there, 51", told: "alert 2 47"},
			{name: "a record with nothing in it", server: rawTLS{hollow: true},
				want: "failed: tls: a record of the handshake with nothing in it", told: "alert 2 10"},
			{name: "key exchanges that are none", server: rawTLS{said: []byte{0, 10, 0, 2, 0, 0}},
				want: "failed: tls: key exchanges of the server's that are not a list of them", told: "alert 2 50"},
			{name: "something said that ends before it says it does", server: rawTLS{said: []byte{0, 10, 0, 9, 0}},
				want: "failed: tls: a message that ends part of the way through", told: "alert 2 50"},
			{name: "a certificate asked for", server: rawTLS{request: []byte{0, 0, 8, 0, 13, 0, 4, 0, 2, 4, 3}, after: hello},
				want: "5 bytes, then the end"},
			{name: "a certificate asked for without how it is to be signed", server: rawTLS{request: []byte{0, 0, 0}},
				want: "failed: tls: the server asks for a certificate and not how it is to be signed", told: "alert 2 50"},
			{name: "a certificate asked for with no way of signing it", server: rawTLS{request: []byte{0, 0, 6, 0, 13, 0, 2, 0, 0}},
				want: "failed: tls: ways of signing that are not a list of them", told: "alert 2 50"},
			{name: "a certificate asked for with the same said twice", server: rawTLS{request: []byte{0, 0, 16, 0, 13, 0, 4, 0, 2, 4, 3, 0, 13, 0, 4, 0, 2, 4, 3}},
				want: "failed: tls: the server asks the same of a certificate twice, 13", told: "alert 2 50"},
			{name: "something said of a certificate that was not asked", server: rawTLS{noted: []byte{0, 5, 0, 0}},
				want: "failed: tls: the server says of a certificate what it was not asked", told: "alert 2 110"},
			{name: "something said that was not asked", server: rawTLS{said: unknown},
				want: "failed: tls: the server says of the connection what it was not asked, 65445", told: "alert 2 110"},
			{name: "a protocol chosen when none was asked for", server: rawTLS{said: []byte{0, 16, 0, 5, 0, 3, 2, 'h', '2'}},
				want: "failed: tls: the server says of the connection what it was not asked, 16", told: "alert 2 110"},
			{name: "the same said twice", server: rawTLS{said: append(append([]byte{}, groups...), groups...)},
				want: "failed: tls: the server says the same of the connection twice, 10", told: "alert 2 50"},
			{name: "more after what is said", server: rawTLS{saidAfter: []byte{0}},
				want: "failed: tls: more after what the server says of the connection than there is to be", told: "alert 2 50"},
			{name: "a certificate asked for with more than a request has", server: rawTLS{request: []byte{1, 7, 0, 0}},
				want: "failed: tls: the server asks for a certificate in a way that it cannot be asked", told: "alert 2 50"},
			{name: "more after the certificates", server: rawTLS{shownAfter: []byte{0}},
				want: "failed: tls: more after the server's certificates than there is to be", told: "alert 2 50"},
			{name: "more after the signature", server: rawTLS{signedAfter: []byte{0}},
				want: "failed: tls: more after the server's signature than there is to be", told: "alert 2 50"},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				host := test.host
				if host == "" {
					host = "localhost"
				}
				got, told := run(t, host, test.server)
				if got != test.want {
					t.Errorf("got %q, want %q", got, test.want)
				}
				if told != test.told {
					t.Errorf("the server was told %q, want %q", told, test.told)
				}
			})
		}
	})

	t.Run("after the handshake", func(t *testing.T) {
		// What the client told the server once something was wrong.
		var told string
		wrong := func(send func(c *rawConn)) func(c *rawConn) {
			return func(c *rawConn) {
				send(c)
				told = c.told()
			}
		}
		tests := []struct {
			name  string
			after func(c *rawConn)
			want  string
			told  string
		}{
			{name: "a ticket", after: func(c *rawConn) {
				c.send(22, ticket, 0)
				hello(c)
			}, want: "5 bytes, then the end"},
			{name: "a ticket in two records, the first with part of its length", after: func(c *rawConn) {
				c.send(22, ticket[:2], 0)
				c.send(22, ticket[2:], 0)
				hello(c)
			}, want: "5 bytes, then the end"},
			{name: "a ticket with something said of it", after: func(c *rawConn) {
				c.send(22, rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 9, 0, 8, 0, 42, 0, 4, 0, 0, 64, 0}), 0)
				hello(c)
			}, want: "5 bytes, then the end"},
			{name: "a ticket with nothing in it", after: wrong(func(c *rawConn) {
				c.send(22, rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}), 0)
			}), want: "0 bytes, then tls: a ticket that is not one", told: "alert 2 50"},
			{name: "a ticket with more after it", after: wrong(func(c *rawConn) {
				c.send(22, rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 9, 0, 0, 0}), 0)
			}), want: "0 bytes, then tls: a ticket that is not one", told: "alert 2 50"},
			{name: "a ticket that ends before it says it does", after: wrong(func(c *rawConn) {
				c.send(22, rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 9, 9}), 0)
			}), want: "0 bytes, then tls: a message that ends part of the way through", told: "alert 2 50"},
			{name: "a ticket that says the same thing twice", after: wrong(func(c *rawConn) {
				c.send(22, rawMessage(4, []byte{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 9, 0, 16, 0, 42, 0, 4, 0, 0, 64, 0, 0, 42, 0, 4, 0, 0, 64, 0}), 0)
			}), want: "0 bytes, then tls: a ticket that says the same thing twice, 42", told: "alert 2 47"},
			{name: "a sealed record that says it is of the handshake", after: wrong(func(c *rawConn) {
				c.outer = 22
				c.send(23, []byte("hello"), 0)
			}), want: "0 bytes, then tls: a sealed record that does not say it is one", told: "alert 2 10"},
			{name: "a ticket cut off by something else", after: wrong(func(c *rawConn) {
				c.send(22, ticket[:2], 0)
				c.send(23, []byte("hello"), 0)
			}), want: "0 bytes, then tls: a message cut off by a record of another kind", told: "alert 2 10"},
			{name: "a ticket cut off by an alert that is not the end", after: wrong(func(c *rawConn) {
				c.send(22, ticket[:2], 0)
				c.send(21, []byte{1, 90}, 0)
				c.send(22, ticket[2:], 0)
			}), want: "0 bytes, then tls: a message cut off by a record of another kind", told: "alert 2 10"},
			{name: "an alert that is not the end", after: func(c *rawConn) {
				c.send(21, []byte{1, 90}, 0)
				hello(c)
			}, want: "5 bytes, then the end"},
			{name: "tickets and nothing else", after: wrong(func(c *rawConn) {
				for range 40 {
					c.send(22, ticket, 0)
				}
			}), want: "0 bytes, then tls: more tickets than a server gives with nothing sent between", told: "alert 2 10"},
			{name: "the end part of the way through a ticket", after: wrong(func(c *rawConn) {
				c.send(22, ticket[:2], 0)
				c.finish()
			}), want: "0 bytes, then tls: the server finished part of the way through a message", told: "alert 2 10"},
			{name: "a message that does not come after a handshake", after: wrong(func(c *rawConn) {
				c.send(22, rawMessage(13, []byte{0, 0, 0}), 0)
			}), want: "0 bytes, then tls: a message of kind 13 after the handshake", told: "alert 2 10"},
			{name: "a record of the handshake with nothing in it", after: wrong(func(c *rawConn) {
				c.send(22, nil, 0)
			}), want: "0 bytes, then tls: a record of the handshake with nothing in it", told: "alert 2 10"},
			{name: "keys changed", after: func(c *rawConn) {
				c.send(23, []byte("hello"), 0)
				c.send(22, rawMessage(24, []byte{0}), 0)
				c.writeWith(rawExpand(c.outSecret, "traffic upd", nil, 32))
				hello(c)
			}, want: "10 bytes, then the end"},
			{name: "keys changed, with something asked that cannot be", after: wrong(func(c *rawConn) {
				c.send(23, []byte("hello"), 0)
				c.send(22, rawMessage(24, []byte{2}), 0)
			}), want: "5 bytes, then tls: a change of keys that asks for neither thing it can ask for", told: "alert 2 47"},
			{name: "keys changed, with more after in the same record", after: wrong(func(c *rawConn) {
				c.send(22, append(rawMessage(24, []byte{0}), ticket...), 0)
			}), want: "0 bytes, then tls: a change of keys that is not one", told: "alert 2 50"},
			{name: "a record with zeros after it", after: func(c *rawConn) {
				c.send(23, make([]byte, 16000), 384)
				hello(c)
			}, want: "16005 bytes, then the end"},
			{name: "a record longer than one may be, with its zeros", after: wrong(func(c *rawConn) {
				c.send(23, make([]byte, 16384), 1)
			}), want: "0 bytes, then tls: a record too long once opened", told: "alert 2 22"},
			{name: "a record of nothing but zeros", after: wrong(func(c *rawConn) {
				c.send(0, nil, 10)
			}), want: "0 bytes, then tls: a record with nothing in it", told: "alert 2 10"},
			{name: "a record under the wrong key", after: wrong(func(c *rawConn) {
				c.outSeq++
				c.send(23, []byte("hello"), 0)
			}), want: "0 bytes, then tls: a record that is not what the other side sealed", told: "alert 2 20"},
			{name: "an alert", after: func(c *rawConn) {
				c.send(21, []byte{2, 80}, 0)
			}, want: "0 bytes, then tls: the server gave up, saying: a fault of its own"},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				told = ""
				got, failed := run(t, "localhost", rawTLS{after: test.after})
				if got != test.want {
					t.Errorf("got %q, want %q", got, test.want)
				}
				if failed != "" {
					t.Errorf("the handshake failed: %s", failed)
				}
				if told != test.told && !(test.told == "" && (told == "" || told == "EOF" || strings.HasPrefix(told, "alert 1 0"))) {
					t.Errorf("the server was told %q, want %q", told, test.told)
				}
			})
		}
	})
}
