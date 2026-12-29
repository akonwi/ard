package native

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// The suites `ard/crypto` and `ard/tls` are held to are the ones Go's own
// crypto is: Project Wycheproof for the parts, x509-limbo for
// certificates, and BoringSSL's runner for TLS. Each is fetched as Go's
// tests fetch it, as a module at the version Go 1.27 pins, so that what
// passes there and fails here is a difference worth knowing of.
const (
	wycheproofModule  = "github.com/c2sp/wycheproof"
	wycheproofVersion = "v0.0.0-20260625212325-ee7b4f7e6119"
	limboModule       = "github.com/C2SP/x509-limbo"
	limboVersion      = "v0.0.0-20260522003327-feb7caccc1af"
	bogoModule        = "boringssl.googlesource.com/boringssl.git"
	bogoVersion       = "v0.0.0-20260209204302-2a7ca5404e13"
)

// fetchConformance gives the directory of a module of test cases, fetched
// if it has not been. A test that needs one is skipped when run short, or
// where there is no network to fetch it over.
func fetchConformance(t *testing.T, module, version string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("a conformance suite is fetched over the network, and is not run short")
	}
	cmd := exec.Command("go", "mod", "download", "-json", module+"@"+version)
	cmd.Dir = t.TempDir()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var fetched struct{ Dir, Error string }
	if json.Unmarshal(out, &fetched) != nil || err != nil || fetched.Dir == "" {
		if os.Getenv("ARD_CONFORMANCE") != "" {
			t.Fatalf("could not fetch %s@%s: %v\n%s%s%s", module, version, err, fetched.Error, out, stderr.String())
		}
		t.Skipf("could not fetch %s@%s (set ARD_CONFORMANCE=1 to fail instead): %v %s", module, version, err, fetched.Error)
	}
	return fetched.Dir
}

// wycheproofCase is one case of a file of Wycheproof's, with the fields
// of every kind of file: a case has those of its own kind.
type wycheproofCase struct {
	TcID    int      `json:"tcId"`
	Comment string   `json:"comment"`
	Flags   []string `json:"flags"`
	Result  string   `json:"result"`

	Public, Private, Shared string
	Key, IV, AAD, Msg, CT   string
	Tag, Sig                string
	IKM, Salt, Info, OKM    string
	Size                    int
}

type wycheproofGroup struct {
	KeySize, IVSize, TagSize int
	SHA                      string `json:"sha"`
	MGFSHA                   string `json:"mgfSha"`
	SLen                     int    `json:"sLen"`
	PublicKeyASN             string `json:"publicKeyAsn"`
	PublicKey                json.RawMessage
	Tests                    []wycheproofCase
}

// asked is one case as it is put to the program: the line it is given,
// and what to make of the line it prints.
type asked struct {
	name  string
	line  string
	judge func(got string) string
}

func hexField(text string) string {
	if text == "" {
		return "-"
	}
	return text
}

// wycheproofCases reads a file of cases and gives each as a line for the
// program, with how to judge what comes back. Groups of cases that are of
// what `ard/crypto` does not have are counted and left out.
func wycheproofCases(t *testing.T, dir, file string, each func(g wycheproofGroup, c wycheproofCase) (line string, judge func(string) string)) []asked {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "testvectors_v1", file))
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		TestGroups []wycheproofGroup `json:"testGroups"`
	}
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	var cases []asked
	left := 0
	for _, group := range read.TestGroups {
		for _, one := range group.Tests {
			line, judge := each(group, one)
			if line == "" {
				left++
				continue
			}
			cases = append(cases, asked{name: fmt.Sprintf("%s #%d (%s)", file, one.TcID, one.Comment), line: line, judge: judge})
		}
	}
	if len(cases) == 0 {
		t.Fatalf("%s: no cases that could be run", file)
	}
	if left > 0 {
		t.Logf("%s: %d cases run, %d left out as of what there is not", file, len(cases), left)
	}
	return cases
}

// passes says whether a case is to pass, as Go's tests have it: a case
// that is acceptable passes unless one of its flags is among those that
// are to fail. A flag that has not been thought about fails the test.
func passes(t *testing.T, name string, c wycheproofCase, flags map[string]bool) bool {
	switch c.Result {
	case "valid":
		return true
	case "invalid":
		return false
	case "acceptable":
		for _, flag := range c.Flags {
			pass, known := flags[flag]
			if !known {
				t.Fatalf("%s: a flag that nothing says what to do with: %q", name, flag)
			}
			if !pass {
				return false
			}
		}
		return true
	}
	t.Fatalf("%s: a result that is none of the three: %q", name, c.Result)
	return false
}

// verified judges a case of a signature: the program prints whether it
// took it.
func verified(want bool) func(string) string {
	return func(got string) string {
		if got != fmt.Sprint(want) {
			return fmt.Sprintf("the signature was taken: %s, want %t", got, want)
		}
		return ""
	}
}

// TestWycheproof holds `ard/crypto` to Project Wycheproof's cases, which
// are made to find the mistakes implementations have made before: keys
// and signatures at the edges of what is allowed, and ones just past
// them. The cases run are those Go runs for the same things.
func TestWycheproof(t *testing.T) {
	dir := fetchConformance(t, wycheproofModule, wycheproofVersion)
	source, err := os.ReadFile(filepath.Join("testdata", "conformance", "wycheproof.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := buildForTest(t, string(source))

	hashes := map[string]string{"SHA-256": "sha256", "SHA-384": "sha384", "SHA-512": "sha512"}
	var cases []asked

	// X25519: Go's flags, of which the ones that fail are the keys that
	// give a secret of nothing but zeros.
	exchange := map[string]bool{
		"Twist": true, "SmallPublicKey": false, "LowOrderPublic": false, "ZeroSharedSecret": false,
		"NonCanonicalPublic": true, "SpecialPublicKey": true, "EdgeCaseMultiplication": true,
		"EdgeCaseShared": true, "Ktv": true,
	}
	cases = append(cases, wycheproofCases(t, dir, "x25519_test.json", func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
		pass := passes(t, "x25519", c, exchange)
		return fmt.Sprintf("x25519 %s %s", c.Private, c.Public), func(got string) string {
			if pass && got != c.Shared {
				return fmt.Sprintf("the secret is %s, want %s", got, c.Shared)
			}
			if !pass && got != "err" {
				return fmt.Sprintf("a secret was given, %s, for a key that is to be refused", got)
			}
			return ""
		}
	})...)

	// The two ciphers, with the one length of nonce and of tag there is.
	for file, names := range map[string]map[int]string{
		"chacha20_poly1305_test.json": {256: "chacha"},
		"aes_gcm_test.json":           {128: "aes128", 256: "aes256"},
	} {
		cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
			name := names[g.KeySize]
			if name == "" || g.IVSize != 96 || g.TagSize != 128 {
				return "", nil
			}
			pass := passes(t, file, c, nil)
			line := fmt.Sprintf("aead %s %s %s %s %s %s", name, c.Key, c.IV, hexField(c.AAD), hexField(c.Msg), c.CT+c.Tag)
			return line, func(got string) string {
				sealed, opened, _ := strings.Cut(got, " ")
				if !pass {
					if opened != "err" {
						return fmt.Sprintf("what was sealed wrong was opened, as %s", opened)
					}
					return ""
				}
				if sealed != c.CT+c.Tag {
					return fmt.Sprintf("sealed as %s, want %s", sealed, c.CT+c.Tag)
				}
				if opened != hexField(c.Msg) {
					return fmt.Sprintf("opened as %s, want %s", opened, hexField(c.Msg))
				}
				return ""
			}
		})...)
	}

	for wide, name := range hashes {
		short := strings.ToLower(strings.ReplaceAll(wide, "-", ""))
		// HMAC: a tag may be asked for cut short, and is then the start
		// of the whole one.
		file := "hmac_" + short + "_test.json"
		cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
			pass := passes(t, file, c, nil)
			return fmt.Sprintf("hmac %s %s %s", name, hexField(c.Key), hexField(c.Msg)), func(got string) string {
				if size := g.TagSize / 4; len(got) >= size {
					got = got[:size]
				}
				if (got == c.Tag) != pass {
					return fmt.Sprintf("the tag is %s; the case's is %s, and is to match: %t", got, c.Tag, pass)
				}
				return ""
			}
		})...)

		// HKDF: the cases that are to fail ask for more than a key gives,
		// which is an error.
		file = "hkdf_" + short + "_test.json"
		cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
			pass := passes(t, file, c, nil)
			line := fmt.Sprintf("hkdf %s %s %s %s %d", name, hexField(c.IKM), hexField(c.Salt), hexField(c.Info), c.Size)
			return line, func(got string) string {
				if !pass {
					if got != "err" {
						return fmt.Sprintf("gave %s for a case that is to fail", got)
					}
					return ""
				}
				if got != hexField(c.OKM) {
					return fmt.Sprintf("gave %s, want %s", got, hexField(c.OKM))
				}
				return ""
			}
		})...)
	}

	// ECDSA, on the two curves there are, with each hash Go runs them
	// with that there is.
	for curve, with := range map[string][]string{"secp256r1": {"sha256", "sha512"}, "secp384r1": {"sha256", "sha384", "sha512"}} {
		short := map[string]string{"secp256r1": "p256", "secp384r1": "p384"}[curve]
		for _, hash := range with {
			file := fmt.Sprintf("ecdsa_%s_%s_test.json", curve, hash)
			cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
				var key struct{ Uncompressed string }
				if err := json.Unmarshal(g.PublicKey, &key); err != nil || key.Uncompressed == "" {
					t.Fatalf("%s: a group with no key: %v", file, err)
				}
				line := fmt.Sprintf("ecdsa %s %s %s %s %s", short, hash, key.Uncompressed, hexField(c.Msg), hexField(c.Sig))
				return line, verified(passes(t, file, c, nil))
			})...)
		}
	}

	// RSA, the older way: a signature that leaves out what is to say
	// nothing is not taken, as it is not by Go.
	for _, size := range []int{2048, 3072, 4096} {
		for wide, name := range hashes {
			file := fmt.Sprintf("rsa_signature_%d_%s_test.json", size, strings.ToLower(strings.ReplaceAll(wide, "-", "")))
			cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
				line := fmt.Sprintf("rsa %s %s %s %s", name, g.PublicKeyASN, hexField(c.Msg), hexField(c.Sig))
				return line, verified(passes(t, file, c, map[string]bool{"MissingNull": false}))
			})...)
		}
	}

	// RSA with PSS, as TLS 1.3 has it: the same hash throughout, and a
	// salt as long as the hash. The other files are of other ways.
	for _, file := range []string{
		"rsa_pss_2048_sha256_mgf1_32_test.json",
		"rsa_pss_3072_sha256_mgf1_32_test.json",
		"rsa_pss_4096_sha256_mgf1_32_test.json",
		"rsa_pss_2048_sha384_mgf1_48_test.json",
		"rsa_pss_4096_sha384_mgf1_48_test.json",
		"rsa_pss_4096_sha512_mgf1_64_test.json",
	} {
		cases = append(cases, wycheproofCases(t, dir, file, func(g wycheproofGroup, c wycheproofCase) (string, func(string) string) {
			name := hashes[g.SHA]
			if name == "" || g.MGFSHA != g.SHA {
				t.Fatalf("%s: a group that is not of the one way there is", file)
			}
			line := fmt.Sprintf("rsapss %s %s %s %s", name, g.PublicKeyASN, hexField(c.Msg), hexField(c.Sig))
			return line, verified(passes(t, file, c, nil))
		})...)
	}

	var lines strings.Builder
	for _, one := range cases {
		lines.WriteString(one.line)
		lines.WriteByte('\n')
	}
	file := filepath.Join(t.TempDir(), "cases")
	if err := os.WriteFile(file, []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if keep := os.Getenv("ARD_CONFORMANCE_KEEP"); keep != "" {
		// The cases as the program is given them, to run it by hand.
		os.WriteFile(filepath.Join(keep, "wycheproof.cases"), []byte(lines.String()), 0o644)
	}
	cmd := exec.Command(program, file)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	answers := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if err != nil || len(answers) != len(cases) {
		at := len(answers)
		if at >= len(cases) {
			at = len(cases) - 1
		}
		t.Fatalf("the program gave %d answers to %d cases: %v\nit stopped at or after %s\nstderr:\n%s", len(answers), len(cases), err, cases[at].name, stderr.String())
	}
	failed := 0
	for i, one := range cases {
		if problem := one.judge(answers[i]); problem != "" {
			failed++
			if failed <= 40 {
				t.Errorf("%s: %s", one.name, problem)
			}
		}
	}
	t.Logf("%d cases, %d failed", len(cases), failed)
}

// limboCase is one of x509-limbo's cases: certificates, what they are to
// be checked as, and whether the checking is to pass.
type limboCase struct {
	ID                    string   `json:"id"`
	Features              []string `json:"features"`
	ValidationKind        string   `json:"validation_kind"`
	TrustedCerts          []string `json:"trusted_certs"`
	UntrustedIntermediate []string `json:"untrusted_intermediates"`
	PeerCertificate       string   `json:"peer_certificate"`
	ValidationTime        *string  `json:"validation_time"`
	SignatureAlgorithms   []string `json:"signature_algorithms"`
	KeyUsage              []string `json:"key_usage"`
	ExtendedKeyUsage      []string `json:"extended_key_usage"`
	ExpectedResult        string   `json:"expected_result"`
	ExpectedPeerName      *struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"expected_peer_name"`
	MaxChainDepth *int `json:"max_chain_depth"`
}

// limboUnrun says why a case is of something `x509::verify` does not do,
// or nothing for a case to run. They are the reasons Go's test has, and
// those of what is narrower here: a server's certificate is all that is
// checked, and always for a name.
func limboUnrun(c limboCase) string {
	switch {
	case c.ValidationKind != "SERVER":
		return "only a server's certificate is checked"
	case slices.Contains(c.Features, "has-crl"):
		return "whether a certificate was revoked is not asked"
	case slices.Contains(c.Features, "max-chain-depth") || c.MaxChainDepth != nil:
		return "how long a chain may be is not for the caller to say"
	case len(c.SignatureAlgorithms) != 0:
		return "which signatures to take is not for the caller to say"
	case len(c.KeyUsage) != 0 && !slices.Contains(c.KeyUsage, "digitalSignature"):
		return "a key is checked only for signing"
	case len(c.ExtendedKeyUsage) > 1 || len(c.ExtendedKeyUsage) == 1 && c.ExtendedKeyUsage[0] != "serverAuth":
		return "a certificate is checked only as a server's"
	case c.ExpectedPeerName == nil:
		return "a certificate is always checked for a name"
	case c.ExpectedPeerName.Kind != "DNS" && c.ExpectedPeerName.Kind != "IP":
		return "a certificate is for a host's name or an address"
	}
	return ""
}

// limboHex gives the certificates in PEM as the program takes them.
func limboHex(t *testing.T, id string, certificates ...string) string {
	var out []string
	for _, text := range certificates {
		block, _ := pem.Decode([]byte(text))
		if block == nil {
			t.Fatalf("%s: a certificate that is not PEM", id)
		}
		out = append(out, hex.EncodeToString(block.Bytes))
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ",")
}

// TestX509Limbo holds `x509::verify` to x509-limbo's cases: chains made
// to be right and to be wrong in each way the standards and the browsers'
// rules name. A case this differs on is either a mistake here or is
// named below, with why.
func TestX509Limbo(t *testing.T) {
	dir := fetchConformance(t, limboModule, limboVersion)
	data, err := os.ReadFile(filepath.Join(dir, "limbo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var limbo struct {
		Testcases []limboCase `json:"testcases"`
	}
	if err := json.Unmarshal(data, &limbo); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join("testdata", "conformance", "limbo.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := buildForTest(t, string(source))

	var run []limboCase
	unrun := map[string]int{}
	var lines strings.Builder
	for _, c := range limbo.Testcases {
		if why := limboUnrun(c); why != "" {
			unrun[why]++
			continue
		}
		now := time.Now()
		if c.ValidationTime != nil {
			now, err = time.Parse(time.RFC3339, *c.ValidationTime)
			if err != nil {
				t.Fatalf("%s: %v", c.ID, err)
			}
		}
		fmt.Fprintf(&lines, "%d %s %s %s %s\n", now.Unix(), c.ExpectedPeerName.Value,
			limboHex(t, c.ID, c.PeerCertificate), limboHex(t, c.ID, c.TrustedCerts...), limboHex(t, c.ID, c.UntrustedIntermediate...))
		run = append(run, c)
	}
	file := filepath.Join(t.TempDir(), "cases")
	if err := os.WriteFile(file, []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if keep := os.Getenv("ARD_CONFORMANCE_KEEP"); keep != "" {
		os.WriteFile(filepath.Join(keep, "limbo.cases"), []byte(lines.String()), 0o644)
	}
	cmd := exec.Command(program, file)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	answers := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if err != nil || len(answers) != len(run) {
		at := min(len(answers), len(run)-1)
		t.Fatalf("the program gave %d answers to %d cases: %v\nit stopped at or after %s\nstderr:\n%s", len(answers), len(run), err, run[at].ID, stderr.String())
	}

	failed, taken, refused := 0, 0, 0
	used := map[string]bool{}
	for i, c := range run {
		passed := answers[i] == "ok"
		if passed == (c.ExpectedResult == "SUCCESS") {
			continue
		}
		if _, known := limboTaken[c.ID]; known && passed {
			used[c.ID] = true
			taken++
			continue
		}
		// One that is refused is to be refused for the reason it is
		// named with, and not for another.
		if refusal, name, known := limboRefusalOf(c.ID); known && !passed && strings.Contains(answers[i], refusal.said) {
			used[name] = true
			refused++
			continue
		}
		failed++
		if failed <= 60 {
			t.Errorf("%s: wants %s, got %q", c.ID, c.ExpectedResult, answers[i])
		}
	}
	// A case that is named as a difference and is one no longer has to
	// come off the list, or the list says less than it seems to.
	for id := range limboTaken {
		if !used[id] {
			t.Errorf("%s is named as a difference, and is not one", id)
		}
	}
	for id := range limboRefused {
		if !used[id] {
			t.Errorf("%s is named as a difference, and is not one", id)
		}
	}
	for prefix := range limboRefusedUnder {
		if !used[prefix] {
			t.Errorf("the cases under %s are named as differences, and none is one", prefix)
		}
	}
	var reasons []string
	for why, count := range unrun {
		reasons = append(reasons, fmt.Sprintf("%d: %s", count, why))
	}
	sort.Strings(reasons)
	t.Logf("%d cases run, %d failed, %d named as differences (%d taken that are to fail, %d refused that are to pass); not run:\n  %s",
		len(run), failed, taken+refused, taken, refused, strings.Join(reasons, "\n  "))
}

// limboTaken are the cases x509-limbo says are to fail that are taken
// here, and limboRefused the ones it says are to pass that are refused,
// each with why that is left so. Under `x509::verify` is Mbed TLS, the
// checking `ard/tls` does, and these are where Mbed TLS is not what
// x509-limbo asks: it reads less of a certificate than the browsers have
// agreed to, and it builds a way up a chain more simply.
var limboTaken = map[string]string{}

func init() {
	for _, group := range []struct {
		why   string
		cases []string
	}{
		{why: "who signed a certificate is found by its name: key identifiers are not asked for or compared, nor held to not being critical", cases: []string{
			"rfc5280::aki::critical-aki",
			"rfc5280::aki::leaf-missing-aki",
			"rfc5280::aki::intermediate-missing-aki",
			"rfc5280::aki::cross-signed-root-missing-aki",
			"rfc5280::ski::critical-ski",
			"rfc5280::ski::root-missing-ski",
			"rfc5280::ski::intermediate-missing-ski",
			"webpki::aki::root-with-aki-missing-keyidentifier",
			"webpki::aki::root-with-aki-all-fields",
			"webpki::aki::root-with-aki-ski-mismatch",
		}},
		{why: "limits on names are not read, and one that does not say it has to be understood is passed over", cases: []string{
			"rfc5280::nc::permitted-dns-match-noncritical",
			"rfc5280::nc::not-allowed-in-ee-noncritical",
		}},
		{why: "what a certificate says of policies is not read where it does not say it has to be understood", cases: []string{
			"rfc5280::pc::ica-noncritical-pc",
		}},
		{why: "whether the names are said to have to be understood, and whether there is a subject beside them, is not asked", cases: []string{
			"rfc5280::san::noncritical-with-empty-subject",
			"webpki::san::san-critical-with-nonempty-subject",
		}},
		{why: "the number a certificate was given is not asked about: roots in use have zero, and private ones long numbers", cases: []string{
			"rfc5280::serial::too-long",
			"rfc5280::serial::zero",
		}},
		{why: "a trusted certificate is not asked what it is for, nor whether it says it signs others in a way that has to be understood", cases: []string{
			"rfc5280::root-non-critical-basic-constraints",
			"webpki::eku::root-has-eku",
		}},
		{why: "what a server shows may also be allowed to sign certificates: only whether it may sign a handshake is asked", cases: []string{
			"rfc5280::leaf-ku-keycertsign",
			"webpki::ee-basicconstraints-ca",
		}},
		{why: "where a certificate lists the names it is for, its common name is not compared with them", cases: []string{
			"webpki::cn::ipv4-hex-mismatch",
			"webpki::cn::ipv4-leading-zeros-mismatch",
			"webpki::cn::ipv6-uppercase-mismatch",
			"webpki::cn::ipv6-uncompressed-mismatch",
			"webpki::cn::ipv6-non-rfc5952-mismatch",
			"webpki::cn::punycode-not-in-san",
			"webpki::cn::utf8-vs-punycode-mismatch",
			"webpki::cn::not-in-san",
			"webpki::cn::case-mismatch",
		}},
		{why: "a certificate that lists no names it is for is taken for the one its common name is", cases: []string{
			"webpki::san::no-san",
			"bettertls::nameconstraints::tc736",
		}},
		{why: "a server's certificate that says it is for any use, or says nothing of its use, may be a server's", cases: []string{
			"webpki::eku::ee-anyeku",
			"webpki::eku::ee-critical-eku",
			"webpki::eku::ee-without-eku",
		}},
		{why: "what a certificate between is for is not asked: one for mail alone may vouch for a server's", cases: []string{
			"bettertls::pathbuilding::tc5",
			"bettertls::pathbuilding::tc12",
			"bettertls::pathbuilding::tc38",
			"bettertls::pathbuilding::tc71",
			"bettertls::pathbuilding::tc77",
		}},
		{why: "which names are ones anyone may register under is a list that is not kept", cases: []string{
			"webpki::san::public-suffix-wildcard-san",
		}},
		{why: "a certificate of an older version, which cannot say what it is for, is taken as a server's", cases: []string{
			"webpki::v1-cert",
		}},
	} {
		for _, id := range group.cases {
			limboTaken[id] = group.why
		}
	}
}

// limboRefusal is why a case that is to pass is refused: what the refusal
// says, and why that is left so.
type limboRefusal struct{ said, why string }

var limboRefused = map[string]limboRefusal{}

// limboRefusedUnder are refusals named for every case whose name begins
// with the key, as a suite's cases are.
var limboRefusedUnder = map[string]limboRefusal{
	// BetterTLS's certificates that limit names all say the limit has to be
	// understood, as RFC 5280 has it.
	"bettertls::nameconstraints::": {said: unvouched, why: unreadLimits},
}

// What Mbed TLS says of a chain it found no way up, and why it finds none
// through a certificate that limits names.
const (
	unvouched    = "x509: nothing this machine trusts vouches for the certificate of"
	unreadLimits = "Mbed TLS cannot read a certificate whose limits on names say they have to be understood, and so finds no way up through one"
)

func init() {
	for _, group := range []struct {
		limboRefusal
		cases []string
	}{
		{limboRefusal{said: unvouched, why: unreadLimits}, []string{
			"rfc5280::nc::permitted-dns-match",
			"rfc5280::nc::permitted-dns-match-more",
			"rfc5280::nc::permitted-ipv4-match",
			"rfc5280::nc::permitted-ipv6-match",
			"rfc5280::nc::permitted-self-issued",
			"rfc5280::nc::permitted-different-constraint-type",
			"rfc5280::nc::excluded-different-constraint-type",
			"rfc5280::nc::nc-forbids-alternate-chain-ica",
			"rfc5280::nc::nc-forbids-same-chain-ica",
			"rfc5280::nc::nc-forbids-othername-noop",
			"webpki::nc::nc-permits-dns-san-pattern",
		}},
		{limboRefusal{said: unvouched, why: "Mbed TLS takes the first certificate it finds that signed one, and does not go back to try another when that way ends short of a trusted one"}, []string{
			"bettertls::pathbuilding::tc2",
			"bettertls::pathbuilding::tc23",
			"bettertls::pathbuilding::tc30",
			"bettertls::pathbuilding::tc32",
			"bettertls::pathbuilding::tc56",
			"bettertls::pathbuilding::tc58",
			"bettertls::pathbuilding::tc59",
		}},
		{limboRefusal{said: "is signed, or holds a key, in a way that is not trusted", why: "Mbed TLS takes the first certificate it finds that signed one, and does not go back to try another when that one is signed with SHA-1"}, []string{
			"bettertls::pathbuilding::tc35",
			"bettertls::pathbuilding::tc60",
		}},
		{limboRefusal{said: unvouched, why: "Mbed TLS looks for the one that signed a certificate only after it in the chain, as a server is to send them, and the case has them in another order"}, []string{
			"pathlen::intermediate-pathlen-may-increase",
		}},
		{limboRefusal{said: unvouched, why: "Mbed TLS counts a certificate its holder issued to itself against the limit of the one above it on how many may be below"}, []string{
			"pathlen::self-issued-certs-pathlen",
		}},
		// A server signs its part of a handshake with its certificate's
		// key (RFC 8446, 4.4.2.2), and these are certificates whose keys
		// are kept for signing other certificates.
		{limboRefusal{said: "x509: the certificate's key is not one to sign with", why: "the key is not one to sign a handshake with"}, []string{
			"pathlen::validation-ignores-pathlen-in-leaf",
			"rfc5280::ca-as-leaf",
		}},
	} {
		for _, id := range group.cases {
			limboRefused[id] = group.limboRefusal
		}
	}
}

// limboRefusalOf is why a case that is to pass is refused, if that is
// named.
func limboRefusalOf(id string) (limboRefusal, string, bool) {
	if refused, known := limboRefused[id]; known {
		return refused, id, true
	}
	for prefix, refused := range limboRefusedUnder {
		if strings.HasPrefix(id, prefix) {
			return refused, prefix, true
		}
	}
	return limboRefusal{}, "", false
}

// bogoDiffers are the tests of BoringSSL's runner that do not go here as
// the runner says they are to, each with what the runner says of it and
// why that is left so. Under `ard/tls` is Mbed TLS, and most of these are
// where it is not BoringSSL: it takes some things BoringSSL refuses, it
// refuses some things with another alert, and there are a few things it
// does not do.
var bogoDiffers = map[string]struct{ said, why string }{}

func init() {
	// What the runner says when the client went on where the test is of
	// its giving up, when it gave up with another alert than the test
	// names, and when it gave up where it was to go on.
	const (
		went     = "unexpected success"
		refused  = "unexpected error"
		gaveUp   = "unexpected failure"
		notTaken = "no cipher suite supported by both client and server"
	)
	for _, group := range []struct {
		said, why string
		tests     []string
	}{
		// Not offered here.
		{said: notTaken,
			why: "the test is of what is not offered: a cipher in blocks with a MAC after, a key agreed with RSA, or a TLS older than 1.2",
			tests: []string{
				"Downgrade-TLS1-Client-TLS",
				"Downgrade-TLS11-Client-TLS",
				"MaxCBCPadding",
				"MinimumVersion-Client-TLS1-TLS1-TLS",
				"MinimumVersion-Client-TLS1-TLS11-TLS",
				"MinimumVersion-Client-TLS11-TLS11-TLS",
				"MinimumVersion-Client2-TLS1-TLS1-TLS",
				"MinimumVersion-Client2-TLS1-TLS11-TLS",
				"MinimumVersion-Client2-TLS11-TLS11-TLS",
				"NoSSL3-Client-Unsolicited",
				"RSAKeyUsage-Client-WantEncipherment-GotEnciphermentTLS12",
				"TLS-TLS12-ECDHE_ECDSA_WITH_AES_128_CBC_SHA-LargeRecord",
				"TLS-TLS12-ECDHE_ECDSA_WITH_AES_128_CBC_SHA256-LargeRecord",
				"TLS-TLS12-ECDHE_ECDSA_WITH_AES_256_CBC_SHA-LargeRecord",
				"TLS-TLS12-ECDHE_RSA_WITH_AES_128_CBC_SHA-LargeRecord",
				"TLS-TLS12-ECDHE_RSA_WITH_AES_128_CBC_SHA256-LargeRecord",
				"TLS-TLS12-ECDHE_RSA_WITH_AES_256_CBC_SHA-LargeRecord",
				"TLS-TLS12-RSA_WITH_AES_128_CBC_SHA-LargeRecord",
				"TLS-TLS12-RSA_WITH_AES_128_GCM_SHA256-LargeRecord",
				"TLS-TLS12-RSA_WITH_AES_256_CBC_SHA-LargeRecord",
				"TLS-TLS12-RSA_WITH_AES_256_GCM_SHA384-LargeRecord",
			}},
		{said: `local: "tls: ClientHello record size is 293, but expected 512"`,
			why: "a hello is not padded out to a length that servers of one make once needed",
			tests: []string{
				"ClientHelloPadding",
			}},

		// What Mbed TLS 4.1 does not do.
		{said: gaveUp,
			why: "Mbed TLS cannot change keys once the handshake is done (RFC 8446, 4.6.3), and gives up on a server that changes its own",
			tests: []string{
				"KeyUpdate-Requested",
				"KeyUpdate-ToClient",
			}},
		{said: "unsupported extension",
			why: "Mbed TLS's client does not send back the cookie a server's HelloRetryRequest gives it, and refuses the request",
			tests: []string{
				"HelloRetryRequest-Cookie-Curve-TLS13",
				"HelloRetryRequest-Cookie-TLS13",
				"HelloRetryRequest-DuplicateCookie-TLS13",
			}},
		{said: gaveUp,
			why: "Mbed TLS refuses a handshake that comes in records of a byte or so",
			tests: []string{
				"ClientAuth-NoCertificate-Client-TLS-Sync-SplitHandshakeRecords",
				"ClientAuth-NoCertificate-Client-TLS13-TLS-Sync-SplitHandshakeRecords",
				"SessionTicketsDisabled-Client-TLS-Sync-SplitHandshakeRecords",
				"Shutdown-Runner-TLS-Sync-SplitHandshakeRecords",
			}},
		{said: gaveUp,
			why: "Mbed TLS reads a message of the handshake whole into a buffer of 16 KiB, and the test's is larger",
			tests: []string{
				"LargeMessage",
			}},
		{said: gaveUp,
			why: "Mbed TLS takes at most three records with nothing in them in a row, and the runner sends more",
			tests: []string{
				"SendEmptyRecords-Pass",
			}},
		{said: "i/o timeout",
			why: "renegotiation is not built in, and Mbed TLS lets a server's asking for it go by without an answer",
			tests: []string{
				"Renegotiate-Client-Forbidden-1",
			}},

		// What Mbed TLS takes that BoringSSL refuses.
		{said: went,
			why: "renegotiation is not built in, and Mbed TLS lets a server's asking for it go by",
			tests: []string{
				"Renegotiate-Client-NoIgnore",
			}},
		{said: went,
			why: "Mbed TLS reads no ticket, since a session is never picked up again, and so finds nothing wrong in one, nor in a message that comes where a ticket would",
			tests: []string{
				"SendEmptySessionTicket-TLS13",
				"SkipNewSessionTicket",
				"TLS13-Client-EmptyTicketFlags",
				"TLS13-Client-NonminimalTicketFlags",
				"TLS13-DuplicateTicketEarlyDataSupport",
				"TrailingMessageData-NewSessionTicket-TLS",
				"WrongMessageType-NewSessionTicket-TLS",
			}},
		{said: went,
			why: "Mbed TLS lets alerts that are not the end, and changes of cipher spec, go by without counting them or looking at what they are",
			tests: []string{
				"SendBogusAlertType",
				"SendPostHandshakeChangeCipherSpec-TLS13",
				"SendUserCanceledAlerts-TooMany-TLS13",
				"SendWarningAlerts-TLS13",
				"SendWarningAlerts-TooMany",
				"TooManyChangeCipherSpec-Client-TLS13",
			}},
		{said: went,
			why: "Mbed TLS takes a hello from the server that says something twice, says what was not asked, leaves out what it is to say, or gives back a session it was not given",
			tests: []string{
				"DuplicateExtensionClient-TLS-TLS12",
				"EchoTLS13CompatibilitySessionID",
				"PointFormat-Client-MissingUncompressed",
				"UnknownExtension-Client",
				"UnsolicitedServerNameAck-TLS-TLS12",
				"UnsolicitedServerNameAck-TLS-TLS13",
			}},
		{said: went,
			why: "Mbed TLS takes a key or a curve of the server's that does not go with what was agreed or offered, when it can use it all the same",
			tests: []string{
				"CertificateCipherMismatch-ECDSA",
				"CertificateCipherMismatch-RSA",
				"CheckLeafCurve",
				"DisabledCurve-HelloRetryRequest-TLS13",
				"ECDSACurveMismatch-Verify-TLS13",
				"UnsupportedCurve",
			}},
		{said: went,
			why: "Mbed TLS takes a sealed record whose padding makes it longer than one may be, or that says on the outside it is not of application data",
			tests: []string{
				"LargePlaintext-TLS13-Padded-16384-1",
				"LargePlaintext-TLS13-Padded-8193-8192",
				"TLS13-WrongOuterRecord-TLS",
			}},
		{said: went,
			why: "Mbed TLS does not look for the mark that servers of Java 11 left in their random bytes when they fell back to TLS 1.2 by mistake",
			tests: []string{
				"Client-RejectJDK11DowngradeRandom",
			}},

		// Refused, as the test is to be, but not with the alert it names.
		// Mbed TLS sends an alert of the TLS 1.3 handshake before it
		// seals with the keys of the handshake, so that the runner reads
		// a record that is not sealed right; and it names some faults
		// otherwise than BoringSSL does.
		{said: refused,
			why: "refused, with another alert than BoringSSL's",
			tests: []string{
				"ALPNClient-RejectUnknown-TLS-TLS12",
				"ALPNClient-RejectUnknown-TLS-TLS13",
				"CurveTest-Invalid-Compressed-Client-P-256-TLS12",
				"CurveTest-Invalid-Compressed-Client-P-384-TLS12",
				"CurveTest-Invalid-Compressed-Client-P-521-TLS12",
				"CurveTest-Invalid-LowOrderX25519Point-Client-X25519-TLS12",
				"CurveTest-Invalid-NotOnCurve-Client-P-256-TLS12",
				"CurveTest-Invalid-NotOnCurve-Client-P-384-TLS12",
				"CurveTest-Invalid-NotOnCurve-Client-P-521-TLS12",
				"CurveTest-Invalid-PadKeyShare-Client-P-256-TLS12",
				"CurveTest-Invalid-PadKeyShare-Client-P-384-TLS12",
				"CurveTest-Invalid-PadKeyShare-Client-P-521-TLS12",
				"CurveTest-Invalid-PadKeyShare-Client-X25519-TLS12",
				"CurveTest-Invalid-TruncateKeyShare-Client-P-256-TLS12",
				"CurveTest-Invalid-TruncateKeyShare-Client-P-384-TLS12",
				"CurveTest-Invalid-TruncateKeyShare-Client-P-521-TLS12",
				"CurveTest-Invalid-TruncateKeyShare-Client-X25519-TLS12",
				"DuplicateExtensionClient-TLS-TLS13",
				"Ed25519DefaultDisable-NoAccept",
				"EmptyEncryptedExtensions-TLS13",
				"EncryptedExtensionsWithKeyShare-TLS13",
				"HelloRetryRequest-Empty-TLS13",
				"HelloRetryRequest-Unknown-TLS13",
				"LargePlaintext",
				"PartialFinishedWithServerHelloDone",
				"PartialNewSessionTicketWithServerHelloDone",
				"TLS-ECH-Client-UnsolictedHRRExtension",
				"TLS13-HRR-InvalidCompressionMethod",
				"TrailingDataWithFinished-Client-TLS12",
				"TrailingDataWithFinished-Client-TLS13",
				"TrailingMessageData-ServerFinished-TLS",
				"TrailingMessageData-TLS13-CertificateRequest-TLS",
				"TrailingMessageData-TLS13-EncryptedExtensions-TLS",
				"TrailingMessageData-TLS13-ServerCertificate-TLS",
				"TrailingMessageData-TLS13-ServerCertificateVerify-TLS",
				"TrailingMessageData-TLS13-ServerFinished-TLS",
				"TrustAnchors-Unsolicited-Certificate",
				"TrustAnchors-Unsolicited-EncryptedExtensions",
				"UnencryptedEncryptedExtensions",
				"UnknownExtension-Client-TLS13",
				"UnofferedExtension-Client-TLS13",
				"WrongMessageType-CertificateRequest-TLS",
				"WrongMessageType-ServerHelloDone-TLS",
				"WrongMessageType-TLS13-CertificateRequest-TLS",
				"WrongMessageType-TLS13-EncryptedExtensions-TLS",
				"WrongMessageType-TLS13-ServerCertificate-TLS",
				"WrongMessageType-TLS13-ServerCertificateVerify-TLS",
				"WrongMessageType-TLS13-ServerFinished-TLS",
			}},
	} {
		for _, name := range group.tests {
			bogoDiffers[name] = struct{ said, why string }{group.said, group.why}
		}
	}
}

// bogoPasses are tests that have to have been run and passed: a handshake
// and what follows it of each kind there is, so that a shim that ran
// nothing, or said of everything that it was not for it, is not taken for
// one that passed.
var bogoPasses = []string{
	"ServerBogusVersion",
	"TLS-TLS13-AES_128_GCM_SHA256-LargeRecord",
	"TLS-TLS13-AES_256_GCM_SHA384-LargeRecord",
	"TLS-TLS13-CHACHA20_POLY1305_SHA256-LargeRecord",
	"TLS-TLS13-CHACHA20_POLY1305_SHA256-BadRecord",
	"TLS-TLS12-ECDHE_ECDSA_WITH_AES_128_GCM_SHA256-LargeRecord",
	"TLS-TLS12-ECDHE_RSA_WITH_AES_256_GCM_SHA384-LargeRecord",
	"TLS-TLS12-ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256-LargeRecord",
	"TLS-TLS12-ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256-BadRecord",
	"MinimumVersion-Client-TLS12-TLS13-TLS",
	"Downgrade-TLS12-Client-TLS",
	"CurveTest-Invalid-LowOrderX25519Point-Client-X25519-TLS13",
	"ServerNameExtensionClient-TLS-TLS13",
	"ServerNameExtensionClientMismatch-TLS-TLS13",
	"ServerNameExtensionClient-TLS-TLS12",
	"ClientAuth-NoCertificate-Client-TLS13-TLS-Sync",
	"HelloRetryRequest-EmptyCookie-TLS13",
	"SecondHelloRetryRequest-TLS13",
	"TooManyKeyUpdates",
	"TLS13-RecordPadding-TLS",
	"SendUserCanceledAlerts-TLS13",
	"Shutdown-Runner-TLS-Sync",
	"BadFinished-Client-TLS13",
	"BadECDSA-1-1-TLS13",
	"BadECDSA-1-1",
	"TrailingMessageData-TLS13-ServerHello-TLS",
}

// TestBogo runs `ard/tls` against BoringSSL's runner, which plays a
// server that is right, or wrong in one way, some thousands of times, and
// says of each what is to come of it. Most of its tests are of what
// `ard/tls` is not: a server, sessions picked up again, a choice of
// versions and curves the program can make. The program says of those
// that they are not for it, and the runner counts them as left out.
//
// The runner is run as Go's own tests of `crypto/tls` run it. What the
// client says went wrong is not compared with what BoringSSL would say,
// only that it failed where it was to, and with the alert the runner
// names where it names one.
func TestBogo(t *testing.T) {
	if !socketsSupported() {
		t.Skipf("the native runtime has no socket poller for this system yet")
	}
	dir := fetchConformance(t, bogoModule, bogoVersion)
	source, err := os.ReadFile(filepath.Join("testdata", "conformance", "bogo.ard"))
	if err != nil {
		t.Fatal(err)
	}
	shim := buildForTest(t, string(source))

	results := filepath.Join(t.TempDir(), "results.json")
	cmd := exec.Command("go", "test", ".",
		"-shim-path="+shim,
		"-allow-unimplemented",
		"-loose-errors",
		"-json-output="+results,
	)
	cmd.Dir = filepath.Join(dir, "ssl", "test", "runner")
	// Whether the runner failed is told by what it wrote, as it ends the
	// same way when a test fails as when it could not run at all.
	out, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(results)
	if err != nil {
		if os.Getenv("ARD_CONFORMANCE") == "" && bytes.Contains(out, []byte("dial tcp")) {
			t.Skipf("could not fetch what the runner is built from (set ARD_CONFORMANCE=1 to fail instead): %s", out)
		}
		t.Fatalf("the runner did not run: %v\n%s", runErr, out)
	}
	var ran struct {
		Tests map[string]struct {
			Actual string `json:"actual"`
			Error  string `json:"error"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(data, &ran); err != nil {
		t.Fatal(err)
	}

	var passed, unrun int
	differs := map[string]bool{}
	names := make([]string, 0, len(ran.Tests))
	for name := range ran.Tests {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		result := ran.Tests[name]
		switch result.Actual {
		case "PASS":
			passed++
		case "SKIP":
			unrun++
		default:
			// One that differs is to differ as it is named to, and not
			// in some other way.
			if known, named := bogoDiffers[name]; named && strings.Contains(result.Error, known.said) {
				differs[name] = true
				continue
			}
			t.Errorf("%s: %s\n%s", name, result.Actual, result.Error)
		}
	}
	for name := range bogoDiffers {
		if !differs[name] {
			t.Errorf("%s is said to differ, and did not: %q", name, ran.Tests[name].Actual)
		}
	}
	for _, name := range bogoPasses {
		if got := ran.Tests[name].Actual; got != "PASS" {
			t.Errorf("%s was to pass, and is %q", name, got)
		}
	}
	t.Logf("%d passed, %d differ and are named, %d are not for this client", passed, len(differs), unrun)
}
