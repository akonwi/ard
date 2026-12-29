package native

import (
	"fmt"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/platform"
)

// HostResolver answers `use go:` imports for the native target.
//
// The native target has no Go toolchain, so Go packages cannot be imported.
// Until Ard has a library surface of its own, the target implements a small
// fixed set of functions under their Go names so that existing programs can
// print and parse without change. Every function listed here is implemented
// by the native runtime; nothing is resolved from Go.
//
// It also answers `use c:` and `use ard/c` (ADR 0136), reading C headers
// with clang for the platform the program is built for.
type HostResolver struct {
	packages map[string]*checker.GoPackage
	c        *cResolver
}

// NewHostResolver returns the resolver for the native target's built-in
// host packages, for a program built for the system doing the build.
func NewHostResolver() *HostResolver {
	return NewHostResolverFor(platform.Platform{}, "")
}

// NewHostResolverFor returns the resolver for a program built for target
// (the system doing the build when zero) with the C compiler cc (the
// default when empty), which read the headers of its C imports.
func NewHostResolverFor(target platform.Platform, cc string) *HostResolver {
	r := &HostResolver{packages: map[string]*checker.GoPackage{}, c: newCResolver(target)}
	r.c.cc = cc
	r.packages["fmt"] = fmtPackage()
	r.packages["strconv"] = strconvPackage()
	r.packages["strings"] = stringsPackage()
	return r
}

// ResolveGoPackage implements checker.GoPackageResolver.
func (r *HostResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	if cimport.IsGoPath(path) {
		return r.c.resolveGoPackage(path)
	}
	pkg, ok := r.packages[path]
	if !ok {
		return nil, fmt.Errorf("Go package %q is not available on the native target (available: %s)", path, strings.Join(r.available(), ", "))
	}
	return pkg, nil
}

// ResolveCImport implements checker.CImportResolver.
func (r *HostResolver) ResolveCImport(packageID string, name string) (string, map[string]string, error) {
	return r.c.resolveCImport(packageID, name)
}

// PrimeForeignImports implements checker.ForeignImportPrimer: it learns the
// C names the program uses before its headers are read.
func (r *HostResolver) PrimeForeignImports(mr *checker.ModuleResolver, imports checker.ForeignImports) error {
	r.c.prime(mr, imports)
	return nil
}

// CImports are the C imports the resolver read, for the build.
func (r *HostResolver) CImports() *CImports {
	return r.c.imports
}

func (r *HostResolver) available() []string {
	names := make([]string, 0, len(r.packages))
	for name := range r.packages {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func newHostPackage(path string) *checker.GoPackage {
	return &checker.GoPackage{
		Path:                 path,
		TypesName:            path,
		Functions:            map[string]*checker.FunctionDef{},
		Types:                map[string]checker.Type{},
		Constants:            map[string]checker.Type{},
		Variables:            map[string]checker.Type{},
		UnsupportedTypes:     map[string]string{},
		UnsupportedConstants: map[string]string{},
		UnsupportedVariables: map[string]string{},
		UnsupportedFunctions: map[string]string{},
	}
}

func hostFunc(pkg *checker.GoPackage, name string, ret checker.Type, shape checker.ForeignResultShape, params ...checker.Parameter) {
	pkg.Functions[name] = &checker.FunctionDef{
		Name:               name,
		Parameters:         params,
		ReturnType:         ret,
		ForeignResultShape: shape,
	}
}

func fmtPackage() *checker.GoPackage {
	pkg := newHostPackage("fmt")
	values := checker.Parameter{Name: "a", Type: checker.Any, Variadic: true}
	written := checker.MakeResult(checker.Int, checker.BuiltinError)
	hostFunc(pkg, "Println", written, checker.ForeignResultValueError, values)
	hostFunc(pkg, "Print", written, checker.ForeignResultValueError, values)
	hostFunc(pkg, "Sprint", checker.Str, checker.ForeignResultDirect, values)
	hostFunc(pkg, "Sprintln", checker.Str, checker.ForeignResultDirect, values)
	return pkg
}

func strconvPackage() *checker.GoPackage {
	pkg := newHostPackage("strconv")
	hostFunc(pkg, "Itoa", checker.Str, checker.ForeignResultDirect, checker.Parameter{Name: "i", Type: checker.Int})
	hostFunc(pkg, "Atoi", checker.MakeResult(checker.Int, checker.BuiltinError), checker.ForeignResultValueError, checker.Parameter{Name: "s", Type: checker.Str})
	return pkg
}

func stringsPackage() *checker.GoPackage {
	pkg := newHostPackage("strings")
	s := checker.Parameter{Name: "s", Type: checker.Str}
	hostFunc(pkg, "TrimSpace", checker.Str, checker.ForeignResultDirect, s)
	hostFunc(pkg, "Contains", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "substr", Type: checker.Str})
	hostFunc(pkg, "HasPrefix", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "prefix", Type: checker.Str})
	hostFunc(pkg, "HasSuffix", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "suffix", Type: checker.Str})
	return pkg
}

// runtimePackagePath is how the target's own `ard/` modules import the
// runtime functions that have no Ard source.
const runtimePackagePath = "ard/rt"

// runtimeModuleFuncs names the runtime function behind each function of
// `ard/rt`. Their signatures are the runtime functions' own (runtimeFuncs),
// so a function is added here and there, and nowhere else.
var runtimeModuleFuncs = map[string]string{
	"sleep":               "ard_sleep",
	"test_virtual_time":   "ard_test_virtual_time",
	"clock_monotonic":     "ard_clock_monotonic",
	"clock_wall":          "ard_clock_wall",
	"random":              "ard_random",
	"clock_local_offset":  "ard_clock_local_offset",
	"clock_local_zone":    "ard_clock_local_zone",
	"net_listen":          "ard_net_listen",
	"net_dial":            "ard_net_dial",
	"net_accept":          "ard_net_accept",
	"net_read":            "ard_net_read",
	"io_status":           "ard_io_status",
	"net_write":           "ard_net_write",
	"net_close":           "ard_net_close",
	"net_address":         "ard_net_address",
	"net_peer":            "ard_net_peer",
	"net_listen_unix":     "ard_net_listen_unix",
	"net_dial_unix":       "ard_net_dial_unix",
	"net_bind_udp":        "ard_net_bind_udp",
	"net_send_to":         "ard_net_send_to",
	"net_receive":         "ard_net_receive",
	"net_sender":          "ard_net_sender",
	"io_error_text":       "ard_io_error_text",
	"fs_read":             "ard_fs_read",
	"fs_read_text":        "ard_fs_read_text",
	"fs_write":            "ard_fs_write",
	"fs_write_text":       "ard_fs_write_text",
	"fs_kind":             "ard_fs_kind",
	"fs_info":             "ard_fs_info",
	"fs_read_link":        "ard_fs_read_link",
	"fs_remove":           "ard_fs_remove",
	"fs_remove_all":       "ard_fs_remove_all",
	"fs_rename":           "ard_fs_rename",
	"fs_set_mode":         "ard_fs_set_mode",
	"fs_set_modified":     "ard_fs_set_modified",
	"fs_link":             "ard_fs_link",
	"fs_temp_dir":         "ard_fs_temp_dir",
	"fs_make_temp":        "ard_fs_make_temp",
	"fs_copy":             "ard_fs_copy",
	"fs_make_dirs":        "ard_fs_make_dirs",
	"fs_list":             "ard_fs_list",
	"fs_open":             "ard_fs_open",
	"fs_file_read":        "ard_fs_file_read",
	"fs_file_write":       "ard_fs_file_write",
	"fs_file_write_text":  "ard_fs_file_write_text",
	"fs_file_seek":        "ard_fs_file_seek",
	"fs_file_position":    "ard_fs_file_position",
	"fs_file_size":        "ard_fs_file_size",
	"fs_file_info":        "ard_fs_file_info",
	"fs_file_close":       "ard_fs_file_close",
	"fs_file_read_line":   "ard_fs_file_read_line",
	"fs_file_buffer":      "ard_fs_file_buffer",
	"fs_file_flush":       "ard_fs_file_flush",
	"io_buffer_output":    "ard_io_buffer_output",
	"io_flush":            "ard_io_flush",
	"io_write":            "ard_io_write",
	"io_write_bytes":      "ard_io_write_bytes",
	"io_read_line":        "ard_io_read_line",
	"io_read":             "ard_io_read",
	"io_is_text":          "ard_io_is_text",
	"env_program":         "ard_env_program",
	"env_args":            "ard_env_args",
	"env_get":             "ard_env_get",
	"env_user_name":       "ard_env_user_name",
	"env_group_name":      "ard_env_group_name",
	"process_exit":        "ard_process_exit",
	"process_watch":       "ard_process_watch",
	"process_next_signal": "ard_process_next_signal",
	"process_run":         "ard_process_run",
	"process_run_output":  "ard_process_run_output",
	"process_run_done":    "ard_process_run_done",
	"process_start":       "ard_process_start",
	"process_started":     "ard_process_started",
	"process_wait":        "ard_process_wait",
	"process_signal":      "ard_process_signal",
	"fs_cwd":              "ard_fs_cwd",
	"fs_abs":              "ard_fs_abs",
	"tls_new":             "ard_tls_new",
	"tls_root":            "ard_tls_root",
	"tls_feed":            "ard_tls_feed",
	"tls_output":          "ard_tls_output",
	"tls_handshake":       "ard_tls_handshake",
	"tls_read":            "ard_tls_read",
	"tls_read_status":     "ard_tls_read_status",
	"tls_write":           "ard_tls_write",
	"tls_close":           "ard_tls_close",
	"tls_free":            "ard_tls_free",
	"tls_error":           "ard_tls_error",
	"tls_protocol":        "ard_tls_protocol",
	"tls_cipher":          "ard_tls_cipher",
	"tls_version":         "ard_tls_version",
	"aead_seal":           "ard_aead_seal",
	"aead_open":           "ard_aead_open",
	"sha2_start":          "ard_sha2_start",
	"sha2_write":          "ard_sha2_write",
	"sha2_sum":            "ard_sha2_sum",
	"sha2_digest":         "ard_sha2_digest",
	"hmac_sum":            "ard_hmac_sum",
	"ct_equal":            "ard_ct_equal",
	"hkdf_extract":        "ard_hkdf_extract",
	"hkdf_expand":         "ard_hkdf_expand",
	"x25519_public":       "ard_x25519_public",
	"x25519_shared":       "ard_x25519_shared",
	"ecdsa_verify":        "ard_ecdsa_verify",
	"rsa_verify":          "ard_rsa_verify",
	"x509_verify":         "ard_x509_verify",
}

// runtimePackage declares `ard/rt`. Only the target's own modules can
// import it, as `use ard/rt`; programs use the modules.
func runtimePackage() *checker.GoPackage {
	pkg := newHostPackage(runtimePackagePath)
	pkg.TypesName = "rt"
	for name, symbol := range runtimeModuleFuncs {
		sig := runtimeFuncs[symbol]
		params := make([]checker.Parameter, len(sig.params))
		for i := range params {
			params[i] = checker.Parameter{Name: fmt.Sprintf("a%d", i), Type: runtimeModuleType(sig.params[i])}
		}
		hostFunc(pkg, name, runtimeModuleType(sig.ret), checker.ForeignResultDirect, params...)
	}
	return pkg
}

// runtimeModuleType is the Ard type of a runtime signature code. The
// functions of `ard/rt` take and return only these.
func runtimeModuleType(code byte) checker.Type {
	switch code {
	case 'i':
		return checker.Int
	case 's':
		return checker.Str
	case 'l':
		return checker.MakeList(checker.Byte)
	case 'L':
		return checker.MakeList(checker.Str)
	case 'I':
		return checker.MakeList(checker.Int)
	case 'v':
		return checker.Void
	}
	panic(fmt.Sprintf("native: runtime signature code %q has no Ard type", code))
}
