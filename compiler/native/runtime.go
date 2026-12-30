package native

import (
	"embed"
	"sort"
)

// The C sources of the native runtime. They are compiled and linked into
// every native program.
//
//go:generate go run ./rt/casegen

//go:embed rt/ard_rt.h rt/ard_rt.c rt/ard_case.h rt/ard_win.h
var runtimeFS embed.FS

// RuntimeSources returns the runtime's files by name.
func RuntimeSources() (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, name := range []string{"ard_rt.h", "ard_rt.c", "ard_case.h", "ard_win.h"} {
		data, err := runtimeFS.ReadFile("rt/" + name)
		if err != nil {
			return nil, err
		}
		out[name] = data
	}
	return out, nil
}

// rtSig describes a runtime function with single-letter type codes:
// i=i64 u=u64 b=u8 r=i32 f=f64 p=ptr s=ard_str l=ard_list z=size (u64),
// and v or empty for no result. A function that `ard/rt` declares writes L
// for a list of strings and I for a list of Ints, since there l is a list
// of bytes.
type rtSig struct {
	params   string
	ret      byte
	noReturn bool
}

var runtimeFuncs = map[string]rtSig{
	"ard_panic":                  {"s", 'v', true},
	"ard_index_panic":            {"ii", 'v', true},
	"ard_alloc":                  {"z", 'p', false},
	"ard_alloc_leaf":             {"z", 'p', false},
	"ard_free":                   {"p", 'v', false},
	"ard_env_free":               {"p", 'v', false},
	"ard_int_div":                {"ii", 'i', false},
	"ard_int_mod":                {"ii", 'i', false},
	"ard_int_fits":               {"iib", 'b', false},
	"ard_uint_fits":              {"uib", 'b', false},
	"ard_float_fits":             {"fib", 'b', false},
	"ard_float_fits_f32":         {"f", 'b', false},
	"ard_int_is_rune":            {"i", 'b', false},
	"ard_uint_is_rune":           {"u", 'b', false},
	"ard_float_is_rune":          {"f", 'b', false},
	"ard_float_to_int":           {"fi", 'i', false},
	"ard_float_to_uint":          {"fi", 'u', false},
	"ard_str_concat":             {"ss", 's', false},
	"ard_str_dup":                {"s", 's', false},
	"ard_str_free":               {"s", 'v', false},
	"ard_str_eq":                 {"ss", 'b', false},
	"ard_str_cmp":                {"ss", 'i', false},
	"ard_str_hash":               {"s", 'u', false},
	"ard_str_from_int":           {"i", 's', false},
	"ard_str_from_uint":          {"u", 's', false},
	"ard_str_from_float":         {"f", 's', false},
	"ard_str_from_float_short":   {"f", 's', false},
	"ard_str_from_float32_short": {"f", 's', false},
	"ard_str_from_bool":          {"b", 's', false},
	"ard_str_from_rune":          {"r", 's', false},
	"ard_str_from_byte":          {"b", 's', false},
	"ard_str_contains":           {"ss", 'b', false},
	"ard_str_starts_with":        {"ss", 'b', false},
	"ard_str_ends_with":          {"ss", 'b', false},
	"ard_str_replace":            {"sssi", 's', false},
	"ard_str_trim":               {"s", 's', false},
	"ard_str_trim_start":         {"s", 's', false},
	"ard_str_trim_end":           {"s", 's', false},
	"ard_str_to_lower":           {"s", 's', false},
	"ard_str_to_upper":           {"s", 's', false},
	"ard_str_split":              {"ss", 'l', false},
	"ard_str_repeat":             {"si", 's', false},
	"ard_str_trim_prefix":        {"ss", 's', false},
	"ard_str_trim_suffix":        {"ss", 's', false},
	"ard_str_index_of":           {"ss", 'i', false},
	"ard_str_last_index_of":      {"ss", 'i', false},
	"ard_str_join":               {"ls", 's', false},
	"ard_list_write":             {"ps", 'v', false},
	"ard_str_pad":                {"sisb", 's', false},
	"ard_num_parse_int":          {"siibp", 'b', false},
	"ard_num_parse_float":        {"sbp", 'b', false},
	"ard_num_format_int":         {"iib", 's', false},
	"ard_num_format_float":       {"fi", 's', false},
	"ard_str_slice":              {"sii", 's', false},
	"ard_str_at":                 {"sip", 'b', false},
	"ard_str_bytes":              {"s", 'l', false},
	"ard_embed_read":             {"psbpp", 'b', false},
	"ard_embed_stat":             {"pspppp", 'b', false},
	"ard_embed_sub":              {"pspp", 'b', false},
	"ard_embed_read_dir":         {"pspp", 'b', false},
	"ard_str_runes":              {"s", 'l', false},
	"ard_str_from_bytes":         {"l", 's', false},
	"ard_str_from_runes":         {"l", 's', false},
	"ard_str_to_int":             {"sp", 'b', false},
	"ard_str_to_float":           {"sp", 'b', false},
	"ard_list_make":              {"iizb", 'l', false},
	"ard_list_from":              {"pizb", 'l', false},
	"ard_map_set_all":            {"pppi", 'v', false},
	"ard_list_push":              {"ppzb", 'v', false},
	"ard_list_grow":              {"pzb", 'v', false},
	"ard_list_make_cap":          {"iizb", 'l', false},
	"ard_list_truncate":          {"pizb", 'v', false},
	"ard_list_reserve":           {"pizb", 'v', false},
	"ard_list_append":            {"pliizb", 'v', false},
	"ard_list_prepend":           {"ppzb", 'v', false},
	"ard_list_copy":              {"lzb", 'l', false},
	"ard_list_swap":              {"liiz", 'v', false},
	"ard_list_sort":              {"lzbpp", 'v', false},
	"ard_map_new":                {"zzbpp", 'p', false},
	"ard_map_len":                {"p", 'i', false},
	"ard_map_copy":               {"p", 'p', false},
	"ard_map_free":               {"p", 'v', false},
	"ard_map_get":                {"pp", 'p', false},
	"ard_map_key":                {"pp", 'p', false},
	"ard_map_set":                {"ppp", 'v', false},
	"ard_map_delete":             {"pp", 'b', false},
	"ard_map_next":               {"pppp", 'b', false},
	"ard_write":                  {"rs", 'v', false},
	"ard_async_start":            {"pp", 'v', false},
	"ard_sleep":                  {"i", 'v', false},
	"ard_test_virtual_time":      {"", 'v', false},
	"ard_clock_monotonic":        {"", 'i', false},
	"ard_clock_wall":             {"", 'i', false},
	"ard_random":                 {"i", 'l', false},
	"ard_clock_local_offset":     {"i", 'i', false},
	"ard_clock_local_zone":       {"i", 's', false},
	"ard_net_listen":             {"s", 'i', false},
	"ard_net_dial":               {"si", 'i', false},
	"ard_net_accept":             {"ii", 'i', false},
	"ard_net_read":               {"iii", 'l', false},
	"ard_io_status":              {"", 'i', false},
	"ard_net_write":              {"ili", 'i', false},
	"ard_net_close":              {"i", 'i', false},
	"ard_net_address":            {"i", 's', false},
	"ard_net_peer":               {"i", 's', false},
	"ard_net_listen_unix":        {"s", 'i', false},
	"ard_net_dial_unix":          {"si", 'i', false},
	"ard_net_bind_udp":           {"s", 'i', false},
	"ard_net_send_to":            {"ilsi", 'i', false},
	"ard_net_receive":            {"iii", 'l', false},
	"ard_net_sender":             {"", 's', false},
	"ard_io_error_text":          {"i", 's', false},
	"ard_fs_read":                {"s", 'l', false},
	"ard_fs_read_text":           {"s", 's', false},
	"ard_fs_write":               {"sli", 'i', false},
	"ard_fs_write_text":          {"ssi", 'i', false},
	"ard_fs_kind":                {"s", 'i', false},
	"ard_fs_info":                {"si", 'I', false},
	"ard_fs_read_link":           {"s", 's', false},
	"ard_fs_remove":              {"s", 'i', false},
	"ard_fs_remove_all":          {"s", 'i', false},
	"ard_fs_rename":              {"ss", 'i', false},
	"ard_fs_copy":                {"ss", 'i', false},
	"ard_fs_make_dirs":           {"s", 'i', false},
	"ard_fs_list":                {"s", 'L', false},
	"ard_fs_open":                {"si", 'i', false},
	"ard_fs_file_read":           {"ii", 'l', false},
	"ard_fs_file_write":          {"il", 'i', false},
	"ard_fs_file_write_text":     {"is", 'i', false},
	"ard_fs_file_seek":           {"ii", 'i', false},
	"ard_fs_file_position":       {"i", 'i', false},
	"ard_fs_file_size":           {"i", 'i', false},
	"ard_fs_file_info":           {"i", 'I', false},
	"ard_fs_file_close":          {"i", 'i', false},
	"ard_fs_file_read_line":      {"i", 's', false},
	"ard_fs_file_buffer":         {"i", 'i', false},
	"ard_fs_file_flush":          {"i", 'i', false},
	"ard_io_buffer_output":       {"", 'i', false},
	"ard_io_flush":               {"", 'i', false},
	"ard_fs_set_mode":            {"si", 'i', false},
	"ard_fs_set_modified":        {"si", 'i', false},
	"ard_fs_link":                {"ssi", 'i', false},
	"ard_fs_temp_dir":            {"", 's', false},
	"ard_fs_make_temp":           {"ssi", 's', false},
	"ard_fs_cwd":                 {"", 's', false},
	"ard_fs_abs":                 {"s", 's', false},
	"ard_io_write":               {"isi", 'i', false},
	"ard_io_write_bytes":         {"il", 'i', false},
	"ard_io_read_line":           {"", 's', false},
	"ard_io_read":                {"i", 'l', false},
	"ard_io_is_text":             {"lii", 'i', false},
	"ard_env_program":            {"", 's', false},
	"ard_env_args":               {"", 'L', false},
	"ard_env_get":                {"s", 's', false},
	"ard_env_user_name":          {"i", 's', false},
	"ard_env_group_name":         {"i", 's', false},
	"ard_process_exit":           {"i", 'v', true},
	"ard_process_watch":          {"i", 'i', false},
	"ard_process_next_signal":    {"", 'i', false},
	"ard_process_run":            {"sL", 'i', false},
	"ard_process_run_output":     {"i", 'l', false},
	"ard_process_run_done":       {"", 'v', false},
	"ard_process_start":          {"sL", 'i', false},
	"ard_process_started":        {"i", 'i', false},
	"ard_process_wait":           {"i", 'i', false},
	"ard_process_signal":         {"ii", 'i', false},
	"ard_chan_new":               {"izb", 'p', false},
	"ard_chan_retain":            {"p", 'p', false},
	"ard_chan_release":           {"pp", 'v', false},
	"ard_chan_send":              {"pp", 'v', false},
	"ard_chan_recv":              {"pp", 'b', false},
	"ard_chan_close":             {"p", 'v', false},
	"ard_select":                 {"pib", 'i', false},
	"ard_tls_new":                {"sLIi", 'i', false},
	"ard_tls_root":               {"il", 'i', false},
	"ard_tls_feed":               {"il", 'i', false},
	"ard_tls_output":             {"i", 'l', false},
	"ard_tls_handshake":          {"i", 'i', false},
	"ard_tls_read":               {"ii", 'l', false},
	"ard_tls_read_status":        {"i", 'i', false},
	"ard_tls_write":              {"il", 'i', false},
	"ard_tls_close":              {"i", 'i', false},
	"ard_tls_free":               {"i", 'i', false},
	"ard_tls_error":              {"i", 's', false},
	"ard_tls_protocol":           {"i", 's', false},
	"ard_tls_cipher":             {"i", 'i', false},
	"ard_tls_version":            {"i", 's', false},
	"ard_aead_seal":              {"illll", 'l', false},
	"ard_aead_open":              {"illll", 'l', false},
	"ard_sha2_start":             {"i", 'l', false},
	"ard_sha2_write":             {"ill", 'l', false},
	"ard_sha2_sum":               {"il", 'l', false},
	"ard_sha2_digest":            {"il", 'l', false},
	"ard_hmac_sum":               {"ill", 'l', false},
	"ard_ct_equal":               {"ll", 'i', false},
	"ard_hkdf_extract":           {"ill", 'l', false},
	"ard_hkdf_expand":            {"illi", 'l', false},
	"ard_x25519_public":          {"l", 'l', false},
	"ard_x25519_shared":          {"ll", 'l', false},
	"ard_ecdsa_verify":           {"illl", 'i', false},
	"ard_rsa_verify":             {"iillll", 'i', false},
	"ard_x509_verify":            {"llsi", 's', false},
	"ard_c_free":                 {"u", 'v', false},
	"ard_c_list":                 {"uizb", 'l', false},
	"ard_c_string":               {"uibp", 'b', false},
	"ard_c_handle_new":           {"psp", 'u', false},
	"ard_c_handle_value":         {"usb", 'p', false},
	"ard_c_handle_return":        {"u", 'v', false},
	"ard_c_handle_delete":        {"us", 'v', false},
}

func (l *lowerer) rtType(code byte) *Type {
	switch code {
	case 'i':
		return l.i64
	case 'u', 'z':
		return l.u64
	case 'b':
		return l.u8
	case 'r':
		return l.i32
	case 'f':
		return l.f64
	case 'p':
		return l.ptr
	case 's':
		return l.strT
	case 'l', 'L', 'I':
		return l.listT
	}
	return nil
}

func (l *lowerer) runtimeExterns() []Extern {
	names := make([]string, 0, len(runtimeFuncs))
	for name := range runtimeFuncs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Extern, 0, len(names))
	for _, name := range names {
		sig := runtimeFuncs[name]
		ext := Extern{Name: name, NoReturn: sig.noReturn}
		for i := 0; i < len(sig.params); i++ {
			ext.Sig.Params = append(ext.Sig.Params, l.rtType(sig.params[i]))
		}
		ext.Sig.Ret = l.rtType(sig.ret)
		out = append(out, ext)
	}
	return out
}
