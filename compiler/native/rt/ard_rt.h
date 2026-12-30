// Ard native runtime: the C ABI generated programs call into.
//
// Everything a native Ard program needs beyond its own code lives here: the
// garbage collector, strings, list growth, maps, panics, and process I/O.
// The runtime depends on libc only.
#ifndef ARD_RT_H
#define ARD_RT_H

#include <math.h>
#include <stdatomic.h>
#include <stddef.h>
#include <stdint.h>

typedef struct ard_str {
  const uint8_t *ptr;
  int64_t len;
} ard_str;

// A list is a Go-style slice descriptor: copies share element storage.
typedef struct ard_list {
  void *ptr;
  int64_t len;
  int64_t cap;
} ard_list;

typedef uint64_t (*ard_hash_fn)(const void *key);
typedef uint8_t (*ard_eq_fn)(const void *a, const void *b);
typedef uint8_t (*ard_less_fn)(void *env, const void *a, const void *b);

// ---- process ----
void ard_rt_init(void *stack_base);
// ard_rt_set_args gives the runtime the arguments the program was started
// with, which must stay as they are.
void ard_rt_set_args(int argc, char **argv);
void ard_rt_add_roots(void *start, size_t size);

// A program built to run tests has ard_rt_run_tests called in place of its
// main function. A test returns whether it passed, and leaves what it has
// to say for itself in *message if it did not.
//
// The tests are run in order from the one whose number ARD_TEST_FIRST
// gives, or from the first. What becomes of each is added to the
// file ARD_TEST_RESULTS names: "start <n>" before a test, and after it
// "pass <n> <nanoseconds>" or "fail <n> <nanoseconds> <length>" with the
// message on the lines that follow. A test that panics ends the program,
// which leaves its "start" as the last line. With ARD_TEST_FAIL_FAST set
// the run ends after the first test that does not pass.
typedef int (*ard_test_fn)(ard_str *message);
void ard_rt_run_tests(const ard_test_fn *tests, int64_t count);
// ard_exit ends the program. The main fiber may be running on any thread
// when it finishes, so it ends the program this way, not by returning.
_Noreturn void ard_exit(int code);
_Noreturn void ard_panic(ard_str message);
_Noreturn void ard_panic_cstr(const char *message);

// ---- memory ----
// ard_alloc returns zeroed, collector-managed memory. Pointers into the
// middle of an allocation keep it alive.
void *ard_alloc(size_t size);
// ard_alloc_leaf does the same for data that holds no pointers. The
// collector never looks inside a leaf, which makes large ones cheap to keep.
void *ard_alloc_leaf(size_t size);
// ard_free releases one object by the address ard_alloc returned. It is for
// programs built without the collector.
void ard_free(void *p);
// ard_env_free releases a closure's environment. The environment's first
// word is either NULL, or a function that frees what the closure captured
// and then the environment itself.
void ard_env_free(void *env);
void ard_gc_collect(void);
// ard_poll is raised when a running fiber is wanted to stop: by the
// collector, which needs every fiber to, and for a fiber that has run a
// long while with others waiting for its thread. Generated code reads it at
// the end of each pass of a loop, through ARD_POLL, so a fiber that loops
// without allocating or waiting still stops for a collection and still
// gives way. ARD_POLL_COLLECT is for the loops of functions the compiler
// writes itself, which the runtime calls where a fiber must stay on its
// thread: there a fiber stops for the collector only.
extern _Atomic int ard_poll;
void ard_safepoint(void);
void ard_safepoint_collect(void);
#define ARD_POLL() \
  (__builtin_expect(atomic_load_explicit(&ard_poll, memory_order_relaxed), 0) ? ard_safepoint() : (void)0)
#define ARD_POLL_COLLECT() \
  (__builtin_expect(atomic_load_explicit(&ard_poll, memory_order_relaxed), 0) ? ard_safepoint_collect() : (void)0)
int64_t ard_gc_live_bytes(void);
int64_t ard_gc_cycles(void);

// ---- integers ----
int64_t ard_int_div(int64_t a, int64_t b);
int64_t ard_int_mod(int64_t a, int64_t b);

// ---- conversions between number types ----
// Whether a value fits an integer type of the given width.
uint8_t ard_int_fits(int64_t v, int64_t bits, uint8_t is_signed);
uint8_t ard_uint_fits(uint64_t v, int64_t bits, uint8_t is_signed);
// A float fits an integer type when it is a whole number in range.
uint8_t ard_float_fits(double v, int64_t bits, uint8_t is_signed);
uint8_t ard_float_fits_f32(double v);
// Whether a value is a Unicode scalar value.
uint8_t ard_int_is_rune(int64_t v);
uint8_t ard_uint_is_rune(uint64_t v);
uint8_t ard_float_is_rune(double v);
// A float as an integer of the given width, stopping at the ends of its
// range, with 0 for a value that is not a number.
int64_t ard_float_to_int(double v, int64_t bits);
uint64_t ard_float_to_uint(double v, int64_t bits);

// ---- strings ----
ard_str ard_str_concat(ard_str a, ard_str b);
// ard_str_dup returns a string with bytes of its own, and ard_str_free
// releases one. Both are for programs built without the collector, where
// every string value owns its bytes. A string literal's bytes are part of
// the program and are never freed.
ard_str ard_str_dup(ard_str s);
void ard_str_free(ard_str s);
uint8_t ard_str_eq(ard_str a, ard_str b);
int64_t ard_str_cmp(ard_str a, ard_str b);
uint64_t ard_str_hash(ard_str s);
ard_str ard_str_from_int(int64_t v);
ard_str ard_str_from_uint(uint64_t v);
ard_str ard_str_from_float(double v);       // Ard to_str: two decimals
ard_str ard_str_from_float_short(double v); // shortest round-trip form
// The same for a Float32, passed widened.
ard_str ard_str_from_float32_short(double v);
ard_str ard_str_from_bool(uint8_t v);
ard_str ard_str_from_rune(int32_t r);
ard_str ard_str_from_byte(uint8_t b);
uint8_t ard_str_contains(ard_str s, ard_str sub);
uint8_t ard_str_starts_with(ard_str s, ard_str prefix);
uint8_t ard_str_ends_with(ard_str s, ard_str suffix);
ard_str ard_str_replace(ard_str s, ard_str old, ard_str with, int64_t limit);
ard_str ard_str_trim(ard_str s);
ard_str ard_str_trim_start(ard_str s);
ard_str ard_str_trim_end(ard_str s);
ard_str ard_str_trim_prefix(ard_str s, ard_str prefix);
ard_str ard_str_trim_suffix(ard_str s, ard_str suffix);
int64_t ard_str_index_of(ard_str s, ard_str sub);
int64_t ard_str_last_index_of(ard_str s, ard_str sub);
ard_str ard_str_repeat(ard_str s, int64_t count);
ard_list ard_str_split(ard_str s, ard_str sep);
ard_str ard_str_join(ard_list parts, ard_str sep);
ard_str ard_str_to_lower(ard_str s);
ard_str ard_str_to_upper(ard_str s);
void ard_list_write(ard_list *list, ard_str text);
ard_str ard_str_pad(ard_str s, int64_t width, ard_str fill, uint8_t after);
uint8_t ard_num_parse_int(ard_str s, int64_t base, int64_t bits, uint8_t is_signed, int64_t *out);
uint8_t ard_num_parse_float(ard_str s, uint8_t single, double *out);
ard_str ard_num_format_int(int64_t value, int64_t base, uint8_t is_signed);
ard_str ard_num_format_float(double value, int64_t digits);
ard_str ard_str_slice(ard_str s, int64_t start, int64_t end);
// ard_str_at reads the rune at a rune index; it returns 0 when out of range
// and otherwise 1 with the rune in *out.
uint8_t ard_str_at(ard_str s, int64_t index, int32_t *out);
ard_list ard_str_bytes(ard_str s);
ard_list ard_str_runes(ard_str s);
ard_str ard_str_from_bytes(ard_list bytes);
ard_str ard_str_from_runes(ard_list runes);
uint8_t ard_str_to_int(ard_str s, int64_t *out);
uint8_t ard_str_to_float(ard_str s, double *out);

// ---- lists ----
// A leaf argument is 1 when the element type holds no pointers, so the
// storage can be allocated as a leaf. It must be the same for every call on
// one list.
ard_list ard_list_make(int64_t len, int64_t cap, size_t elem_size, uint8_t leaf);
ard_list ard_list_from(const void *items, int64_t len, size_t elem_size, uint8_t leaf);
void ard_map_set_all(void *map, const void *keys, const void *values, int64_t count);
// ard_list_push appends one element in place, growing storage as Go does.
void ard_list_push(ard_list *list, const void *elem, size_t elem_size, uint8_t leaf);
void ard_list_grow(ard_list *list, size_t elem_size, uint8_t leaf);
ard_list ard_list_make_cap(int64_t len, int64_t cap, size_t elem_size, uint8_t leaf);
void ard_list_truncate(ard_list *list, int64_t to, size_t elem_size, uint8_t leaf);
void ard_list_reserve(ard_list *list, int64_t count, size_t elem_size, uint8_t leaf);
void ard_list_append(ard_list *list, ard_list items, int64_t start, int64_t end, size_t elem_size, uint8_t leaf);
void ard_list_prepend(ard_list *list, const void *elem, size_t elem_size, uint8_t leaf);
ard_list ard_list_copy(ard_list list, size_t elem_size, uint8_t leaf);
void ard_list_swap(ard_list list, int64_t i, int64_t j, size_t elem_size);
void ard_list_sort(ard_list list, size_t elem_size, uint8_t leaf, ard_less_fn less, void *env);
_Noreturn void ard_index_panic(int64_t index, int64_t len);

// ---- maps ----
// Maps keep insertion order. A NULL map reads as empty. leaf is 1 when
// neither the key type nor the value type holds pointers.
void *ard_map_new(size_t key_size, size_t value_size, uint8_t leaf, ard_hash_fn hash, ard_eq_fn eq);
int64_t ard_map_len(void *map);
// ard_map_copy returns a map with the same entries in the same order. Keys
// and values are copied as plain bytes.
void *ard_map_copy(void *map);
// ard_map_free releases a map's storage, not the keys and values in it.
void ard_map_free(void *map);
void *ard_map_get(void *map, const void *key); // value slot or NULL
void *ard_map_key(void *map, const void *key); // the entry's own key slot, or NULL
void ard_map_set(void *map, const void *key, const void *value);
uint8_t ard_map_delete(void *map, const void *key);
// ard_map_next advances *cursor to the next live entry. It returns 0 at the
// end, otherwise 1 with the entry's key and value slots.
uint8_t ard_map_next(void *map, int64_t *cursor, void **key, void **value);

// ---- fibers and channels ----
// Fibers run in parallel on as many threads as the machine has processors,
// or as ARD_THREADS in the environment says. A fiber gives up its thread
// only when it blocks on a channel or finishes.
typedef struct ard_select_arm {
  void *chan;
  void *value;  // receive: where the value is stored; send: the value to send
  uint8_t kind; // 0 = receive, 1 = send
  uint8_t ok;   // receive: 0 when the channel was closed and drained
} ard_select_arm;

void ard_async_start(void *fn, void *env); // fn is uint8_t (*)(void *env)
// ard_sleep parks the calling fiber for at least the given time. Its thread
// runs other fibers meanwhile.
void ard_sleep(int64_t nanoseconds);
void ard_test_virtual_time(void);
// Nanoseconds on a clock that only moves forward, and nanoseconds since the
// start of 1970 in UTC by the system's clock.
int64_t ard_clock_monotonic(void);
int64_t ard_clock_wall(void);
// n bytes from the system's source of randomness, for keys and nonces.
ard_list ard_random(int64_t n);
// The machine's zone at a time given in seconds since 1970: the seconds it
// is east of UTC, and its short name.
int64_t ard_clock_local_offset(int64_t unix_seconds);
ard_str ard_clock_local_zone(int64_t unix_seconds);
void *ard_chan_new(int64_t capacity, size_t elem_size, uint8_t leaf);
// A program that frees its values counts the handles to each channel.
// ard_chan_retain adds one and returns the channel; ard_chan_release takes
// one away, and with the last one frees the channel, after calling drop, when
// it is given, on each value still waiting to be received.
void *ard_chan_retain(void *chan);
void ard_chan_release(void *chan, void (*drop)(void *));
void ard_chan_send(void *chan, const void *value);
uint8_t ard_chan_recv(void *chan, void *out);
void ard_chan_close(void *chan);
// ard_select performs the first ready arm, or blocks until one is ready. It
// returns the arm's index, or -1 when no arm is ready and has_default is set.
int64_t ard_select(ard_select_arm *arms, int64_t count, uint8_t has_default);

// ---- sockets ----
// A socket is named by a handle, which is greater than 0. A call that waits
// parks its fiber; its thread runs other fibers meanwhile. Where a handle
// or 0 is returned, a failure is a number less than 0 that
// ard_io_error_text describes.
//
// An address is "host:port", with an IPv6 host in brackets. Without a host,
// ard_net_listen listens on every address of the machine and ard_net_dial
// connects to the machine itself.
int64_t ard_net_listen(ard_str address);
// A call that takes a timeout waits no longer than that many nanoseconds
// in all before it fails, and for as long as it takes with one below 0.
int64_t ard_net_dial(ard_str address, int64_t timeout);
int64_t ard_net_accept(int64_t handle, int64_t timeout);
// ard_net_read returns a list of up to max bytes as soon as any have
// arrived, and an empty list once the other end has finished sending. An
// empty list is also returned on failure, so ard_io_status is read after
// each call: it is 0 or the failure of the calling fiber's last read.
ard_list ard_net_read(int64_t handle, int64_t max, int64_t timeout);
int64_t ard_io_status(void);
// ard_net_write returns once every byte of the list is written, or with
// the failure.
int64_t ard_net_write(int64_t handle, ard_list data, int64_t timeout);
// ard_net_close ends the socket. Calls waiting on it fail, as do calls made
// with the handle afterwards.
int64_t ard_net_close(int64_t handle);
// A listener and a connection at a path: a socket that is a file, for
// programs on one machine. The file is removed when the listener closes.
int64_t ard_net_listen_unix(ard_str path);
int64_t ard_net_dial_unix(ard_str path, int64_t timeout);
// A socket for datagrams over UDP. ard_net_receive returns one datagram,
// cut to max bytes, and like ard_net_read leaves how it went for
// ard_io_status. ard_net_sender is the address the calling fiber's last
// datagram came from.
int64_t ard_net_bind_udp(ard_str address);
int64_t ard_net_send_to(int64_t handle, ard_list data, ard_str address, int64_t timeout);
ard_list ard_net_receive(int64_t handle, int64_t max, int64_t timeout);
ard_str ard_net_sender(void);
// The address a socket is bound to, and the one it is connected to. Empty
// when there is none. A socket at a path gives the path.
ard_str ard_net_address(int64_t handle);
ard_str ard_net_peer(int64_t handle);
ard_str ard_io_error_text(int64_t status);

// ---- files ----
// A file is named by its path. A call returns when it is done; where that
// would hold up other fibers it is made on a spare thread. A call that
// gives back a status gives 0 or a number less than 0 that
// ard_io_error_text describes. One that gives back something else leaves
// its status for ard_io_status.
ard_list ard_fs_read(ard_str path); // the bytes of the file
// ard_fs_read_text fails for a file that is not text in UTF-8.
ard_str ard_fs_read_text(ard_str path);
// The file is made if it is not there. It is emptied first unless append
// is set.
int64_t ard_fs_write(ard_str path, ard_list data, int64_t append);
int64_t ard_fs_write_text(ard_str path, ard_str text, int64_t append);
// 0 for nothing there, 1 for a file, 2 for a directory, 3 for anything else.
int64_t ard_fs_kind(ard_str path);
ard_list ard_fs_info(ard_str path, int64_t follow);
ard_str ard_fs_read_link(ard_str path);
// ard_fs_remove removes a file or an empty directory, and
// ard_fs_remove_all whatever is there with all it holds.
int64_t ard_fs_remove(ard_str path);
int64_t ard_fs_remove_all(ard_str path);
int64_t ard_fs_rename(ard_str from, ard_str to);
int64_t ard_fs_copy(ard_str from, ard_str to);
// ard_fs_make_dirs makes a directory and the ones above it that are missing.
int64_t ard_fs_make_dirs(ard_str path);
// The names in a directory in order, a directory's with "/" after it.
ard_list ard_fs_list(ard_str path);
// An open file is named by a handle, which is greater than 0. mode is 0
// to read, 1 to read and write a file that is made or emptied, and 2 to
// add to the end of one that is made if missing.
int64_t ard_fs_open(ard_str path, int64_t mode);
// ard_fs_file_read returns up to max bytes from where the file is at, and
// an empty list at its end or on failure, with the status left for
// ard_io_status.
ard_list ard_fs_file_read(int64_t handle, int64_t max);
int64_t ard_fs_file_write(int64_t handle, ard_list data);
int64_t ard_fs_file_write_text(int64_t handle, ard_str text);
// Where the next read or write happens, counted in bytes from the start.
int64_t ard_fs_file_seek(int64_t handle, int64_t to);
int64_t ard_fs_file_position(int64_t handle);
int64_t ard_fs_file_size(int64_t handle);
ard_list ard_fs_file_info(int64_t handle);
// Calls made with the handle afterwards fail.
int64_t ard_fs_file_close(int64_t handle);
ard_str ard_fs_file_read_line(int64_t handle);
int64_t ard_fs_file_buffer(int64_t handle);
int64_t ard_fs_file_flush(int64_t handle);
int64_t ard_io_buffer_output(void);
int64_t ard_io_flush(void);
// ard_fs_set_mode sets the permission bits of a file, and
// ard_fs_set_modified the time what it holds was last changed, in
// nanoseconds since 1970. Both follow a link.
int64_t ard_fs_set_mode(ard_str path, int64_t mode);
int64_t ard_fs_set_modified(ard_str path, int64_t unix_nanos);
// ard_fs_link makes a symbolic link at `path` that holds `target`, or with
// `hard` set gives the file at `target` the second name `path`.
int64_t ard_fs_link(ard_str target, ard_str path, int64_t hard);
// Where files that need not last are put.
ard_str ard_fs_temp_dir(void);
// ard_fs_make_temp makes a new file, or a directory, whose name starts
// with `prefix`, in `dir` or in ard_fs_temp_dir when that is empty, and
// returns its path.
ard_str ard_fs_make_temp(ard_str dir, ard_str prefix, int64_t directory);
ard_str ard_fs_cwd(void);
// The path from the root, with no ".", ".." or repeated "/" in it.
ard_str ard_fs_abs(ard_str path);

// ---- the program's own input and output ----
// stream is 1 for the output and 2 for the error output. Each returns 0 or
// a failure.
int64_t ard_io_write(int64_t stream, ard_str text, int64_t newline);
int64_t ard_io_write_bytes(int64_t stream, ard_list data);
// ard_io_read_line returns the next line of the input without its line
// ending, and ard_io_read up to max bytes of it. ard_io_status is 1
// after a read_line that found the input at its end; ard_io_read returns
// an empty list there.
ard_str ard_io_read_line(void);
ard_list ard_io_read(int64_t max);
// Whether the bytes of a list from one place up to another are text in
// UTF-8.
int64_t ard_io_is_text(ard_list data, int64_t from, int64_t to);

// ---- arguments, environment and signals ----
ard_str ard_env_program(void);
ard_list ard_env_args(void); // without the program's own name
// ard_io_status is 1 after an ard_env_get of a variable that is not set.
ard_str ard_env_get(ard_str name);
// The name of a user and of a group, by number. ard_io_status is 1 after
// one that found none.
ard_str ard_env_user_name(int64_t id);
ard_str ard_env_group_name(int64_t id);
_Noreturn void ard_process_exit(int64_t code);
// ard_process_watch has a signal reported to the program instead of doing
// what it would have done, and ard_process_next_signal waits for one that
// is watched and returns its number.
int64_t ard_process_watch(int64_t number);
int64_t ard_process_next_signal(void);
// ard_process_run runs a program, found as a shell finds it, to its end
// and returns the status it ended with or a failure to run it. What it
// wrote is then had from ard_process_run_output, 0 for its output and 1
// for its error output, until ard_process_run_done lets go of it.
int64_t ard_process_run(ard_str program, ard_list arguments);
ard_list ard_process_run_output(int64_t which);
void ard_process_run_done(void);
// A program that is started is named by a handle until it is waited for.
// ard_process_started gives the handles of the files that are its input
// (0), output (1) and error output (2), to the fiber that started it.
int64_t ard_process_start(ard_str program, ard_list arguments);
int64_t ard_process_started(int64_t which);
int64_t ard_process_wait(int64_t handle);
int64_t ard_process_signal(int64_t handle, int64_t number);

// ---- embedded files ----
// The files a program embeds are part of it. A set of them is a table of
// entries in order of path, and a filesystem is a set looked at from one
// of its directories. Nothing here is allocated: a filesystem can be
// copied and dropped freely, and the names it hands out are the program's
// own bytes.
typedef struct ard_embed_entry {
  ard_str path; // from the root of the set, with / between the parts
  const uint8_t *data;
  int64_t size;
} ard_embed_entry;

typedef struct ard_embed_fs {
  const ard_embed_entry *entries;
  int64_t count;
  ard_str dir; // empty for the root of the set
} ard_embed_fs;

// What a directory holds, as `embed::DirEntry` is laid out.
typedef struct ard_embed_dirent {
  ard_str name;
  uint8_t is_dir;
} ard_embed_dirent;

// Each of these returns 1 and fills what it was given, or returns 0 and
// puts what went wrong in *problem, worded as Go words it.
// ard_embed_read gives a file's bytes where the program keeps them. With
// text set it also requires them to be UTF-8.
uint8_t ard_embed_read(const ard_embed_fs *fs, ard_str path, uint8_t text, ard_str *out, ard_str *problem);
uint8_t ard_embed_stat(const ard_embed_fs *fs, ard_str path, ard_str *name, uint8_t *is_dir, int64_t *size, ard_str *problem);
uint8_t ard_embed_sub(const ard_embed_fs *fs, ard_str path, ard_embed_fs *out, ard_str *problem);
// ard_embed_read_dir gives a list of ard_embed_dirent in order of name.
uint8_t ard_embed_read_dir(const ard_embed_fs *fs, ard_str path, ard_list *out, ard_str *problem);

// ---- I/O ----
void ard_write(int fd, ard_str s);

// ---- TLS and crypto (rt/mbedtls, built in with as much of Mbed TLS as a
// program calls for) ----
int64_t ard_tls_new(ard_str host, ard_list protocols, ard_list ciphers, int64_t versions);
int64_t ard_tls_root(int64_t handle, ard_list der);
int64_t ard_tls_feed(int64_t handle, ard_list data);
ard_list ard_tls_output(int64_t handle);
int64_t ard_tls_handshake(int64_t handle);
ard_list ard_tls_read(int64_t handle, int64_t max);
int64_t ard_tls_read_status(int64_t handle);
int64_t ard_tls_write(int64_t handle, ard_list data);
int64_t ard_tls_close(int64_t handle);
int64_t ard_tls_free(int64_t handle);
ard_str ard_tls_error(int64_t handle);
ard_str ard_tls_protocol(int64_t handle);
int64_t ard_tls_cipher(int64_t handle);
ard_str ard_tls_version(int64_t handle);
ard_list ard_aead_seal(int64_t cipher, ard_list key, ard_list nonce, ard_list message, ard_list extra);
ard_list ard_aead_open(int64_t cipher, ard_list key, ard_list nonce, ard_list sealed, ard_list extra);
ard_list ard_sha2_start(int64_t hash);
ard_list ard_sha2_write(int64_t hash, ard_list state, ard_list data);
ard_list ard_sha2_sum(int64_t hash, ard_list state);
ard_list ard_sha2_digest(int64_t hash, ard_list data);
ard_list ard_hmac_sum(int64_t hash, ard_list key, ard_list message);
int64_t ard_ct_equal(ard_list a, ard_list b);
ard_list ard_hkdf_extract(int64_t hash, ard_list salt, ard_list secret);
ard_list ard_hkdf_expand(int64_t hash, ard_list key, ard_list info, int64_t size);
ard_list ard_x25519_public(ard_list key);
ard_list ard_x25519_shared(ard_list key, ard_list theirs);
int64_t ard_ecdsa_verify(int64_t curve, ard_list public, ard_list digest, ard_list signature);
int64_t ard_rsa_verify(int64_t pss, int64_t hash, ard_list modulus, ard_list exponent, ard_list digest,
                       ard_list signature);
ard_str ard_x509_verify(ard_list shown, ard_list roots, ard_str host, int64_t now);

// ---- C imports (ADR 0136) ----
// ard_c_call makes a call into a program's C, which the C file made for
// each `use c:` import runs as call(frame), on a copy of the frame of size
// bytes. The calling fiber keeps its worker for the call, and the worker
// counts as stopped meanwhile, so the collector runs without waiting for C
// to return. C is handed nothing the collector manages but what the
// fiber's own stack keeps alive.
void ard_c_call(void (*call)(void *), void *frame, size_t size);
// ard_export_call runs body(frame) for C, which called the function the
// program exports as name (ADR 0137): on the fiber whose call into C called
// back, or on a fiber started for a thread C made, which waits for it.
void ard_export_call(void (*body)(void *), void *frame, const char *name);
// ard_rt_use_c is called before ard_rt_init by a program that imports C,
// which holds its main fiber on the process's first thread. exports is set
// when C may call the program back.
void ard_rt_use_c(uint8_t exports);
// c::list copies count elements of elem_size bytes from the C array at p
// into a new list. It panics on a negative count, on more elements than
// memory holds, and on NULL with a count other than zero.
ard_list ard_c_list(uint64_t p, int64_t count, size_t elem_size, uint8_t leaf);
// A c::Handle (ADR 0137) is an address that stands for a value, which
// value lives in a box the collector keeps alive until the handle is
// deleted. The address is reserved and never used for anything else, so a
// handle that was deleted stays invalid. type names the value's type.
// ard_c_handle_value returns the box, and it and ard_c_handle_delete panic
// on a handle that is not live or holds a value of another type. In a
// program without the collector the handle owns its value, which drop
// frees, and ard_c_handle_value lends it, with lend set, until
// ard_c_handle_return: a handle deleted meanwhile frees its value when the
// last lend is given back.
uint64_t ard_c_handle_new(void *box, ard_str type, void (*drop)(void *));
void *ard_c_handle_value(uint64_t handle, ard_str type, uint8_t lend);
void ard_c_handle_return(uint64_t handle);
void ard_c_handle_delete(uint64_t handle, ard_str type);
// c::free, and c::string, which is 0 for NULL and otherwise copies the
// NUL-terminated string at p, or len bytes of it when has_len is set, into
// *out.
void ard_c_free(uint64_t p);
uint8_t ard_c_string(uint64_t p, int64_t len, uint8_t has_len, ard_str *out);

#endif
