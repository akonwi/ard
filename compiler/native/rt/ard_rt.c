// Ard native runtime. See ard_rt.h for the ABI.
#define _XOPEN_SOURCE 700
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#include "ard_rt.h"

#include <alloca.h>
#include <errno.h>
#include <math.h>
#include <setjmp.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

// ---------------------------------------------------------------------------
// Process
// ---------------------------------------------------------------------------

void ard_write(int fd, ard_str s) {
  const uint8_t *p = s.ptr;
  int64_t left = s.len;
  while (left > 0) {
    ssize_t n = write(fd, p, (size_t)left);
    if (n < 0) {
      if (errno == EINTR) continue;
      return;
    }
    p += n;
    left -= n;
  }
}

_Noreturn void ard_panic(ard_str message) {
  static const char prefix[] = "panic: ";
  ard_write(2, (ard_str){(const uint8_t *)prefix, sizeof(prefix) - 1});
  ard_write(2, message);
  ard_write(2, (ard_str){(const uint8_t *)"\n", 1});
  exit(2);
}

_Noreturn void ard_panic_cstr(const char *message) {
  ard_panic((ard_str){(const uint8_t *)message, (int64_t)strlen(message)});
}

_Noreturn void ard_index_panic(int64_t index, int64_t len) {
  char buf[96];
  snprintf(buf, sizeof buf, "index out of range [%lld] with length %lld", (long long)index, (long long)len);
  ard_panic_cstr(buf);
}

// ---------------------------------------------------------------------------
// Garbage collector
//
// A non-moving, conservative mark-sweep collector. The heap is carved into
// 64 KiB-aligned blocks. A small block holds objects of one size class; a
// large object owns one or more whole blocks. Any word on the stack, in a
// registered root range, or inside a live object that points anywhere into an
// allocation keeps that allocation alive, so interior pointers (a field
// address, a slice of a list) need no bookkeeping in generated code.
// ---------------------------------------------------------------------------

#define BLOCK_SHIFT 16
#define BLOCK_SIZE ((size_t)1 << BLOCK_SHIFT)
#define BLOCK_MASK (BLOCK_SIZE - 1)
#define GRANULE 16
#define SMALL_MAX 2048
#define NUM_CLASSES 24

typedef struct block {
  uint32_t magic;
  uint16_t kind;        // 0 = small, 1 = large head
  uint16_t leaf;        // 1 when the objects hold no pointers and are never scanned
  size_t obj_size;      // small: slot size; large: payload size
  size_t num_objs;      // small: slot count
  size_t span;          // large: number of 64 KiB units
  struct block *next;   // small: next block of this class with free slots chain
  void *free_list;      // small: free slots
  uint8_t *mark;        // small: one byte per slot; large: one byte
  uint8_t *alloc;       // small: one byte per slot, 1 when allocated
  size_t live;          // small: allocated slot count
  uint8_t listed;       // small: reachable from its class's list of blocks to allocate from
  uint8_t *data;
} block;

#define BLOCK_MAGIC 0xA4D0B10Cu

static const size_t class_sizes[NUM_CLASSES] = {
    16, 32, 48, 64, 80, 96, 112, 128, 160, 192, 224, 256,
    320, 384, 448, 512, 640, 768, 896, 1024, 1280, 1536, 1792, 2048};

// Indexed by whether the block holds leaf objects, then by size class.
static block *class_blocks[2][NUM_CLASSES];

// Open-addressed table from block-unit address to its owning block header.
static uintptr_t *unit_keys;
static block **unit_vals;
static size_t unit_cap, unit_count;

static block **all_blocks;
static size_t all_count, all_cap;

static uintptr_t heap_lo = UINTPTR_MAX, heap_hi;
static void *stack_base;

typedef struct root_range {
  void *start;
  size_t size;
} root_range;
static root_range *roots;
static size_t roots_count, roots_cap;

// The collector runs once the program has allocated as much again as was
// live after the last collection, so the heap peaks near twice the live data.
// This is the rule Go uses by default, including the 4 MiB floor.
#define GC_MIN_THRESHOLD ((size_t)4 << 20)
static size_t bytes_since_gc, gc_threshold = GC_MIN_THRESHOLD, live_bytes;
// live_objects counts the objects allocated and not yet freed or swept.
static int64_t live_objects;
static int64_t gc_cycles;

static void **mark_stack;
static size_t mark_top, mark_cap;

static void *xmalloc(size_t n) {
  void *p = malloc(n);
  if (!p) ard_panic_cstr("out of memory");
  return p;
}

static void *xcalloc(size_t n, size_t size) {
  void *p = calloc(n, size);
  if (!p) ard_panic_cstr("out of memory");
  return p;
}

static size_t unit_slot(uintptr_t key, size_t cap) {
  return (size_t)((key >> BLOCK_SHIFT) * 0x9E3779B97F4A7C15ull) & (cap - 1);
}

static void unit_insert_raw(uintptr_t *keys, block **vals, size_t cap, uintptr_t key, block *b) {
  size_t i = unit_slot(key, cap);
  while (keys[i]) i = (i + 1) & (cap - 1);
  keys[i] = key;
  vals[i] = b;
}

static void unit_insert(uintptr_t key, block *b) {
  if ((unit_count + 1) * 2 > unit_cap) {
    size_t cap = unit_cap ? unit_cap * 2 : 1024;
    uintptr_t *keys = xcalloc(cap, sizeof *keys);
    block **vals = xcalloc(cap, sizeof *vals);
    for (size_t i = 0; i < unit_cap; i++)
      if (unit_keys[i]) unit_insert_raw(keys, vals, cap, unit_keys[i], unit_vals[i]);
    free(unit_keys);
    free(unit_vals);
    unit_keys = keys;
    unit_vals = vals;
    unit_cap = cap;
  }
  unit_insert_raw(unit_keys, unit_vals, unit_cap, key, b);
  unit_count++;
}

static void unit_remove(uintptr_t key) {
  size_t i = unit_slot(key, unit_cap);
  while (unit_keys[i] != key) {
    if (!unit_keys[i]) return;
    i = (i + 1) & (unit_cap - 1);
  }
  unit_keys[i] = 0;
  unit_count--;
  // Re-insert the rest of the probe run so lookups still find it.
  for (i = (i + 1) & (unit_cap - 1); unit_keys[i]; i = (i + 1) & (unit_cap - 1)) {
    uintptr_t k = unit_keys[i];
    block *v = unit_vals[i];
    unit_keys[i] = 0;
    unit_insert_raw(unit_keys, unit_vals, unit_cap, k, v);
  }
}

static block *unit_lookup(uintptr_t addr) {
  if (!unit_cap) return NULL;
  uintptr_t key = addr & ~(uintptr_t)BLOCK_MASK;
  size_t i = unit_slot(key, unit_cap);
  while (unit_keys[i]) {
    if (unit_keys[i] == key) return unit_vals[i];
    i = (i + 1) & (unit_cap - 1);
  }
  return NULL;
}

static void *block_memory(size_t units) {
  void *mem = NULL;
  if (posix_memalign(&mem, BLOCK_SIZE, units * BLOCK_SIZE) != 0 || !mem) ard_panic_cstr("out of memory");
  uintptr_t lo = (uintptr_t)mem, hi = lo + units * BLOCK_SIZE;
  if (lo < heap_lo) heap_lo = lo;
  if (hi > heap_hi) heap_hi = hi;
  return mem;
}

static void track_block(block *b) {
  if (all_count == all_cap) {
    all_cap = all_cap ? all_cap * 2 : 256;
    all_blocks = realloc(all_blocks, all_cap * sizeof *all_blocks);
    if (!all_blocks) ard_panic_cstr("out of memory");
  }
  all_blocks[all_count++] = b;
}

static block *new_small_block(int cls, int leaf) {
  size_t size = class_sizes[cls];
  block *b = xcalloc(1, sizeof *b);
  b->magic = BLOCK_MAGIC;
  b->kind = 0;
  b->leaf = (uint16_t)leaf;
  b->obj_size = size;
  b->num_objs = BLOCK_SIZE / size;
  b->data = block_memory(1);
  b->mark = xcalloc(b->num_objs, 1);
  b->alloc = xcalloc(b->num_objs, 1);
  for (size_t i = b->num_objs; i-- > 0;) {
    void **slot = (void **)(b->data + i * size);
    *slot = b->free_list;
    b->free_list = slot;
  }
  unit_insert((uintptr_t)b->data, b);
  track_block(b);
  return b;
}

static int size_class(size_t size) {
  for (int i = 0; i < NUM_CLASSES; i++)
    if (size <= class_sizes[i]) return i;
  return -1;
}

// A program built with ARD_NO_COLLECTOR never collects: its project turned
// the collector off, so nothing it allocates is reclaimed by tracing.
static void gc_maybe_collect(size_t size) {
#ifndef ARD_NO_COLLECTOR
  bytes_since_gc += size;
  if (bytes_since_gc >= gc_threshold) ard_gc_collect();
#else
  (void)size;
#endif
}

// allocate returns memory for one object. A leaf object holds no pointers and
// is never scanned. Memory is cleared unless raw is set, which only a leaf
// may ask for: the collector reads every word of everything else.
static void *allocate(size_t size, int leaf, int raw) {
  if (size == 0) size = 1;
  gc_maybe_collect(size);
  if (size <= SMALL_MAX) {
    int cls = size_class(size);
    block *b = class_blocks[leaf][cls];
    while (b && !b->free_list) {
      b->listed = 0;
      class_blocks[leaf][cls] = b = b->next;
    }
    if (!b) {
      b = new_small_block(cls, leaf);
      b->next = NULL;
      b->listed = 1;
      class_blocks[leaf][cls] = b;
    }
    void **slot = b->free_list;
    b->free_list = *slot;
    size_t index = (size_t)((uint8_t *)slot - b->data) / b->obj_size;
    b->alloc[index] = 1;
    b->live++;
    live_objects++;
    if (!raw) memset(slot, 0, b->obj_size);
    return slot;
  }
  size_t units = (size + BLOCK_MASK) >> BLOCK_SHIFT;
  block *b = xcalloc(1, sizeof *b);
  b->magic = BLOCK_MAGIC;
  b->kind = 1;
  b->leaf = (uint16_t)leaf;
  b->obj_size = size;
  b->span = units;
  b->data = block_memory(units);
  b->mark = xcalloc(1, 1);
  if (!raw) memset(b->data, 0, units * BLOCK_SIZE);
  for (size_t i = 0; i < units; i++) unit_insert((uintptr_t)b->data + i * BLOCK_SIZE, b);
  track_block(b);
  live_objects++;
  return b->data;
}

// ard_free releases one object, given the address ard_alloc returned for it.
// Only a program that manages its own memory calls it; freeing an object
// twice, or one that was never allocated, is a fault in the compiler and
// stops the program.
void ard_free(void *p) {
  if (!p) return;
  block *b = unit_lookup((uintptr_t)p);
  if (!b) ard_panic_cstr("internal error: freed memory that was not allocated");
  if (b->kind == 1) {
    if (p != (void *)b->data) ard_panic_cstr("internal error: freed the middle of an object");
    for (size_t i = 0; i < all_count; i++) {
      if (all_blocks[i] == b) {
        all_blocks[i] = all_blocks[--all_count];
        break;
      }
    }
    for (size_t u = 0; u < b->span; u++) unit_remove((uintptr_t)b->data + u * BLOCK_SIZE);
    free(b->data);
    free(b->mark);
    free(b);
    live_objects--;
    return;
  }
  size_t offset = (size_t)((uint8_t *)p - b->data);
  size_t index = offset / b->obj_size;
  if (offset % b->obj_size != 0) ard_panic_cstr("internal error: freed the middle of an object");
  if (!b->alloc[index]) ard_panic_cstr("internal error: freed an object twice");
  b->alloc[index] = 0;
  b->live--;
  live_objects--;
#ifdef ARD_POISON_FREED
  // Debug builds overwrite freed memory, so a read of it gives values that
  // are plainly wrong instead of the ones that happened to be left there.
  memset(p, 0xDD, b->obj_size);
#endif
  void **slot = p;
  *slot = b->free_list;
  b->free_list = slot;
  if (!b->listed) {
    // The block was full, so allocation had stopped looking at it.
    int cls = size_class(b->obj_size);
    b->next = class_blocks[b->leaf][cls];
    b->listed = 1;
    class_blocks[b->leaf][cls] = b;
  }
}

void ard_env_free(void *env) {
  if (!env) return;
  void (*drop)(void *) = *(void (**)(void *))env;
  if (drop) drop(env);
  else ard_free(env);
}

// release frees storage that a collection has replaced. A collected program
// leaves it to the collector, because another copy of the collection may
// still use it.
static void release(void *p) {
#ifdef ARD_NO_COLLECTOR
  ard_free(p);
#else
  (void)p;
#endif
}

void *ard_alloc(size_t size) { return allocate(size, 0, 0); }
void *ard_alloc_leaf(size_t size) { return allocate(size, 1, 0); }

// alloc_bytes returns uncleared leaf memory for a caller that writes all of
// it, such as the bytes of a new string.
static void *alloc_bytes(size_t size) { return allocate(size, 1, 1); }

// alloc_elems returns cleared storage for count elements.
static void *alloc_elems(size_t count, size_t elem_size, uint8_t leaf) {
  return allocate(count * elem_size, leaf != 0, 0);
}

static void mark_push(void *start, size_t size) {
  if (mark_top + 2 > mark_cap) {
    mark_cap = mark_cap ? mark_cap * 2 : 4096;
    mark_stack = realloc(mark_stack, mark_cap * sizeof *mark_stack);
    if (!mark_stack) ard_panic_cstr("out of memory");
  }
  mark_stack[mark_top++] = start;
  mark_stack[mark_top++] = (void *)size;
}

static void mark_word(uintptr_t word) {
  if (word < heap_lo || word >= heap_hi) return;
  block *b = unit_lookup(word);
  if (!b) return;
  if (b->kind == 1) {
    if (b->mark[0]) return;
    b->mark[0] = 1;
    if (!b->leaf) mark_push(b->data, b->obj_size);
    return;
  }
  size_t index = (size_t)(word - (uintptr_t)b->data) / b->obj_size;
  if (index >= b->num_objs || !b->alloc[index] || b->mark[index]) return;
  b->mark[index] = 1;
  if (!b->leaf) mark_push(b->data + index * b->obj_size, b->obj_size);
}

static void mark_range(void *start, size_t size) {
  uintptr_t p = ((uintptr_t)start + sizeof(void *) - 1) & ~(uintptr_t)(sizeof(void *) - 1);
  uintptr_t end = (uintptr_t)start + size;
  for (; p + sizeof(void *) <= end; p += sizeof(void *)) mark_word(*(uintptr_t *)p);
}

static void mark_drain(void) {
  while (mark_top) {
    size_t size = (size_t)mark_stack[--mark_top];
    void *start = mark_stack[--mark_top];
    mark_range(start, size);
  }
}

// Scanning reads stack words the compiler never initialized; that is the
// point, so sanitizers must leave it alone.
__attribute__((noinline))
#if defined(__clang__) || defined(__GNUC__)
__attribute__((no_sanitize("address")))
#endif
static void mark_stack_roots(void) {
  volatile uintptr_t marker = 0;
  uintptr_t top = (uintptr_t)&marker;
  uintptr_t base = (uintptr_t)stack_base;
  if (top < base) mark_range((void *)top, base - top);
  else mark_range((void *)base, top - base);
}

static void sweep(void) {
  size_t live = 0, kept = 0;
  memset(class_blocks, 0, sizeof class_blocks);
  for (size_t i = 0; i < all_count; i++) {
    block *b = all_blocks[i];
    if (b->kind == 1) {
      if (b->mark[0]) {
        b->mark[0] = 0;
        live += b->obj_size;
        all_blocks[kept++] = b;
        continue;
      }
      for (size_t u = 0; u < b->span; u++) unit_remove((uintptr_t)b->data + u * BLOCK_SIZE);
      free(b->data);
      free(b->mark);
      free(b);
      live_objects--;
      continue;
    }
    b->free_list = NULL;
    b->live = 0;
    for (size_t s = b->num_objs; s-- > 0;) {
      if (b->alloc[s] && b->mark[s]) {
        b->mark[s] = 0;
        b->live++;
        continue;
      }
      if (b->alloc[s]) live_objects--;
      b->alloc[s] = 0;
      void **slot = (void **)(b->data + s * b->obj_size);
      *slot = b->free_list;
      b->free_list = slot;
    }
    if (b->live == 0) {
      unit_remove((uintptr_t)b->data);
      free(b->data);
      free(b->mark);
      free(b->alloc);
      free(b);
      continue;
    }
    live += b->live * b->obj_size;
    int cls = size_class(b->obj_size);
    b->next = class_blocks[b->leaf][cls];
    b->listed = 1;
    class_blocks[b->leaf][cls] = b;
    all_blocks[kept++] = b;
  }
  all_count = kept;
  live_bytes = live;
}

static void mark_fibers(void);

void ard_gc_collect(void) {
  // setjmp spills callee-saved registers into a buffer on this frame so the
  // stack scan sees pointers that live only in registers.
  jmp_buf registers;
  setjmp(registers);
  mark_range(&registers, sizeof registers);
  mark_stack_roots();
  for (size_t i = 0; i < roots_count; i++) mark_range(roots[i].start, roots[i].size);
  mark_fibers();
  mark_drain();
  sweep();
  gc_cycles++;
  bytes_since_gc = 0;
  gc_threshold = live_bytes < GC_MIN_THRESHOLD ? GC_MIN_THRESHOLD : live_bytes;
}

int64_t ard_gc_live_bytes(void) { return (int64_t)live_bytes; }
int64_t ard_gc_cycles(void) { return gc_cycles; }

static void fibers_init(void *base);

// With ARD_GC_TRACE set in the environment, a program reports how many
// collections it ran when it exits.
static void gc_report(void) {
  fprintf(stderr, "ard: %lld collections, %lld objects live\n", (long long)gc_cycles, (long long)live_objects);
}

void ard_rt_init(void *base) {
  stack_base = base;
  fibers_init(base);
  if (getenv("ARD_GC_TRACE")) atexit(gc_report);
}

void ard_rt_add_roots(void *start, size_t size) {
  if (roots_count == roots_cap) {
    roots_cap = roots_cap ? roots_cap * 2 : 8;
    roots = realloc(roots, roots_cap * sizeof *roots);
    if (!roots) ard_panic_cstr("out of memory");
  }
  roots[roots_count++] = (root_range){start, size};
}

// ---------------------------------------------------------------------------
// Integers
// ---------------------------------------------------------------------------

int64_t ard_int_div(int64_t a, int64_t b) {
  if (b == 0) ard_panic_cstr("integer divide by zero");
  if (b == -1) return (int64_t)(0 - (uint64_t)a);
  return a / b;
}

int64_t ard_int_mod(int64_t a, int64_t b) {
  if (b == 0) ard_panic_cstr("integer divide by zero");
  if (b == -1) return 0;
  return a % b;
}

// ---------------------------------------------------------------------------
// Strings
// ---------------------------------------------------------------------------

static ard_str str_new(const void *data, int64_t len) {
  if (len == 0) return (ard_str){(const uint8_t *)"", 0};
  uint8_t *p = alloc_bytes((size_t)len);
  memcpy(p, data, (size_t)len);
  return (ard_str){p, len};
}

static ard_str str_cstr(const char *s) { return str_new(s, (int64_t)strlen(s)); }

// own_bytes makes sure a string that a runtime function is about to return
// does not share bytes with one of its arguments. A collected program lets
// the two share; one that frees its values needs each to own its bytes.
static ard_str own_bytes(ard_str s) {
#ifdef ARD_NO_COLLECTOR
  return s.len > 0 ? str_new(s.ptr, s.len) : (ard_str){(const uint8_t *)"", 0};
#else
  return s;
#endif
}

ard_str ard_str_dup(ard_str s) { return s.len > 0 ? str_new(s.ptr, s.len) : s; }

void ard_str_free(ard_str s) {
  // Only bytes from the allocator are freed: a literal's are in the program.
  if (s.ptr && unit_lookup((uintptr_t)s.ptr)) ard_free((void *)s.ptr);
}

ard_str ard_str_concat(ard_str a, ard_str b) {
  if (a.len == 0) return own_bytes(b);
  if (b.len == 0) return own_bytes(a);
  uint8_t *p = alloc_bytes((size_t)(a.len + b.len));
  memcpy(p, a.ptr, (size_t)a.len);
  memcpy(p + a.len, b.ptr, (size_t)b.len);
  return (ard_str){p, a.len + b.len};
}

uint8_t ard_str_eq(ard_str a, ard_str b) {
  return a.len == b.len && (a.len == 0 || memcmp(a.ptr, b.ptr, (size_t)a.len) == 0);
}

int64_t ard_str_cmp(ard_str a, ard_str b) {
  int64_t n = a.len < b.len ? a.len : b.len;
  int c = n ? memcmp(a.ptr, b.ptr, (size_t)n) : 0;
  if (c != 0) return c < 0 ? -1 : 1;
  return a.len < b.len ? -1 : a.len > b.len ? 1 : 0;
}

uint64_t ard_str_hash(ard_str s) {
  uint64_t h = 0xcbf29ce484222325ull;
  for (int64_t i = 0; i < s.len; i++) {
    h ^= s.ptr[i];
    h *= 0x100000001b3ull;
  }
  return h;
}

// Decimal digits are written by hand: integers are formatted far more often
// than anything else, and printf costs several times the conversion itself.
static ard_str str_from_digits(uint64_t magnitude, int negative) {
  char buf[24];
  char *end = buf + sizeof buf, *p = end;
  do {
    *--p = (char)('0' + magnitude % 10);
    magnitude /= 10;
  } while (magnitude);
  if (negative) *--p = '-';
  size_t len = (size_t)(end - p);
  uint8_t *out = alloc_bytes(len);
  memcpy(out, p, len);
  return (ard_str){out, (int64_t)len};
}

ard_str ard_str_from_int(int64_t v) {
  // Negating in unsigned arithmetic keeps the smallest integer in range.
  return str_from_digits(v < 0 ? 0 - (uint64_t)v : (uint64_t)v, v < 0);
}

ard_str ard_str_from_uint(uint64_t v) { return str_from_digits(v, 0); }

ard_str ard_str_from_float(double v) {
  char buf[400];
  if (isnan(v)) return str_cstr("NaN");
  if (isinf(v)) return str_cstr(v < 0 ? "-Inf" : "+Inf");
  snprintf(buf, sizeof buf, "%.2f", v);
  return str_cstr(buf);
}

ard_str ard_str_from_float_short(double v) {
  char buf[64];
  if (isnan(v)) return str_cstr("NaN");
  if (isinf(v)) return str_cstr(v < 0 ? "-Inf" : "+Inf");
  int precision = 1;
  for (; precision < 17; precision++) {
    snprintf(buf, sizeof buf, "%.*e", precision - 1, v);
    if (strtod(buf, NULL) == v) break;
  }
  snprintf(buf, sizeof buf, "%.*e", precision - 1, v);
  char *e = strchr(buf, 'e');
  int exponent = atoi(e + 1);
  if (exponent < -4 || exponent >= 21) {
    // Go spells the exponent with at least two digits, as C does.
    return str_cstr(buf);
  }
  int decimals = precision - 1 - exponent;
  if (decimals < 0) decimals = 0;
  snprintf(buf, sizeof buf, "%.*f", decimals, v);
  return str_cstr(buf);
}

ard_str ard_str_from_bool(uint8_t v) { return v ? str_cstr("true") : str_cstr("false"); }

static int utf8_encode(int32_t r, uint8_t out[4]) {
  if (r < 0 || r > 0x10FFFF || (r >= 0xD800 && r <= 0xDFFF)) r = 0xFFFD;
  if (r < 0x80) {
    out[0] = (uint8_t)r;
    return 1;
  }
  if (r < 0x800) {
    out[0] = (uint8_t)(0xC0 | (r >> 6));
    out[1] = (uint8_t)(0x80 | (r & 0x3F));
    return 2;
  }
  if (r < 0x10000) {
    out[0] = (uint8_t)(0xE0 | (r >> 12));
    out[1] = (uint8_t)(0x80 | ((r >> 6) & 0x3F));
    out[2] = (uint8_t)(0x80 | (r & 0x3F));
    return 3;
  }
  out[0] = (uint8_t)(0xF0 | (r >> 18));
  out[1] = (uint8_t)(0x80 | ((r >> 12) & 0x3F));
  out[2] = (uint8_t)(0x80 | ((r >> 6) & 0x3F));
  out[3] = (uint8_t)(0x80 | (r & 0x3F));
  return 4;
}

// utf8_decode reads one rune and reports its width; malformed input decodes
// as U+FFFD of width 1, as Go's range-over-string does.
static int32_t utf8_decode(const uint8_t *p, int64_t len, int *width) {
  uint8_t c = p[0];
  *width = 1;
  if (c < 0x80) return c;
  int need;
  int32_t r, min;
  if ((c & 0xE0) == 0xC0) { need = 1; r = c & 0x1F; min = 0x80; }
  else if ((c & 0xF0) == 0xE0) { need = 2; r = c & 0x0F; min = 0x800; }
  else if ((c & 0xF8) == 0xF0) { need = 3; r = c & 0x07; min = 0x10000; }
  else return 0xFFFD;
  if (len <= need) return 0xFFFD;
  for (int i = 1; i <= need; i++) {
    if ((p[i] & 0xC0) != 0x80) return 0xFFFD;
    r = (r << 6) | (p[i] & 0x3F);
  }
  if (r < min || r > 0x10FFFF || (r >= 0xD800 && r <= 0xDFFF)) return 0xFFFD;
  *width = need + 1;
  return r;
}

ard_str ard_str_from_rune(int32_t r) {
  uint8_t buf[4];
  int n = utf8_encode(r, buf);
  return str_new(buf, n);
}

ard_str ard_str_from_byte(uint8_t b) {
  // Matches Go's string(rune(b)): bytes above 0x7F become two-byte runes.
  return ard_str_from_rune((int32_t)b);
}

static int64_t str_index(ard_str s, ard_str sub, int64_t from) {
  if (sub.len == 0) return from <= s.len ? from : -1;
  for (int64_t i = from; i + sub.len <= s.len; i++)
    if (s.ptr[i] == sub.ptr[0] && memcmp(s.ptr + i, sub.ptr, (size_t)sub.len) == 0) return i;
  return -1;
}

uint8_t ard_str_contains(ard_str s, ard_str sub) { return str_index(s, sub, 0) >= 0; }

uint8_t ard_str_starts_with(ard_str s, ard_str prefix) {
  return s.len >= prefix.len && (prefix.len == 0 || memcmp(s.ptr, prefix.ptr, (size_t)prefix.len) == 0);
}

uint8_t ard_str_ends_with(ard_str s, ard_str suffix) {
  return s.len >= suffix.len &&
         (suffix.len == 0 || memcmp(s.ptr + s.len - suffix.len, suffix.ptr, (size_t)suffix.len) == 0);
}

ard_str ard_str_replace(ard_str s, ard_str old, ard_str with, int64_t limit) {
  if (limit == 0 || old.len == 0) return own_bytes(s);
  int64_t count = 0;
  for (int64_t i = 0; (i = str_index(s, old, i)) >= 0; i += old.len) {
    count++;
    if (limit > 0 && count == limit) break;
  }
  if (count == 0) return own_bytes(s);
  int64_t len = s.len + count * (with.len - old.len);
  if (len == 0) return (ard_str){(const uint8_t *)"", 0};
  uint8_t *out = alloc_bytes((size_t)len), *w = out;
  int64_t pos = 0;
  for (int64_t n = 0; n < count; n++) {
    int64_t at = str_index(s, old, pos);
    memcpy(w, s.ptr + pos, (size_t)(at - pos));
    w += at - pos;
    memcpy(w, with.ptr, (size_t)with.len);
    w += with.len;
    pos = at + old.len;
  }
  memcpy(w, s.ptr + pos, (size_t)(s.len - pos));
  return (ard_str){out, len};
}

static int is_space_rune(int32_t r) {
  switch (r) {
  case '\t': case '\n': case '\v': case '\f': case '\r': case ' ':
  case 0x85: case 0xA0: case 0x1680: case 0x2028: case 0x2029:
  case 0x202F: case 0x205F: case 0x3000:
    return 1;
  }
  return r >= 0x2000 && r <= 0x200A;
}

ard_str ard_str_trim(ard_str s) {
  int64_t start = 0, end = s.len;
  while (start < end) {
    int width;
    int32_t r = utf8_decode(s.ptr + start, end - start, &width);
    if (!is_space_rune(r)) break;
    start += width;
  }
  while (end > start) {
    int64_t at = end - 1;
    while (at > start && (s.ptr[at] & 0xC0) == 0x80 && end - at < 4) at--;
    int width;
    int32_t r = utf8_decode(s.ptr + at, end - at, &width);
    if (at + width != end || !is_space_rune(r)) break;
    end = at;
  }
  return own_bytes((ard_str){s.ptr + start, end - start});
}

ard_str ard_str_slice(ard_str s, int64_t start, int64_t end) {
  return own_bytes((ard_str){s.ptr + start, end - start});
}

uint8_t ard_str_at(ard_str s, int64_t index, int32_t *out) {
  if (index < 0) return 0;
  int64_t pos = 0;
  for (int64_t i = 0; pos < s.len; i++) {
    int width;
    int32_t r = utf8_decode(s.ptr + pos, s.len - pos, &width);
    if (i == index) {
      *out = r;
      return 1;
    }
    pos += width;
  }
  return 0;
}

ard_list ard_str_bytes(ard_str s) {
  ard_list out = ard_list_make(s.len, s.len, 1, 1);
  if (s.len) memcpy(out.ptr, s.ptr, (size_t)s.len);
  return out;
}

ard_list ard_str_runes(ard_str s) {
  ard_list out = ard_list_make(0, s.len, sizeof(int32_t), 1);
  int32_t *runes = out.ptr;
  for (int64_t pos = 0; pos < s.len;) {
    int width;
    runes[out.len++] = utf8_decode(s.ptr + pos, s.len - pos, &width);
    pos += width;
  }
  return out;
}

ard_str ard_str_from_bytes(ard_list bytes) { return str_new(bytes.ptr, bytes.len); }

ard_str ard_str_from_runes(ard_list runes) {
  if (runes.len == 0) return (ard_str){(const uint8_t *)"", 0};
  uint8_t *out = alloc_bytes((size_t)runes.len * 4);
  int64_t len = 0;
  const int32_t *r = runes.ptr;
  for (int64_t i = 0; i < runes.len; i++) len += utf8_encode(r[i], out + len);
  return (ard_str){out, len};
}

uint8_t ard_str_to_int(ard_str s, int64_t *out) {
  if (s.len == 0 || s.len > 63) return 0;
  char buf[64];
  memcpy(buf, s.ptr, (size_t)s.len);
  buf[s.len] = 0;
  const char *p = buf;
  if (*p == '+' || *p == '-') p++;
  if (!*p) return 0;
  for (const char *q = p; *q; q++)
    if (*q < '0' || *q > '9') return 0;
  errno = 0;
  long long v = strtoll(buf, NULL, 10);
  if (errno == ERANGE) return 0;
  *out = v;
  return 1;
}

uint8_t ard_str_to_float(ard_str s, double *out) {
  if (s.len == 0 || s.len > 255) return 0;
  char buf[256];
  memcpy(buf, s.ptr, (size_t)s.len);
  buf[s.len] = 0;
  if (buf[0] == ' ' || buf[0] == '\t' || buf[0] == '\n') return 0;
  char *end;
  double v = strtod(buf, &end);
  if (end == buf || *end) return 0;
  *out = v;
  return 1;
}

// ---------------------------------------------------------------------------
// Lists
// ---------------------------------------------------------------------------

ard_list ard_list_make(int64_t len, int64_t cap, size_t elem_size, uint8_t leaf) {
  if (len < 0) ard_panic_cstr("list size must not be negative");
  if (cap < len) cap = len;
  ard_list out = {NULL, len, cap};
  if (cap > 0) out.ptr = alloc_elems((size_t)cap, elem_size, leaf);
  return out;
}

static void list_grow(ard_list *list, int64_t need, size_t elem_size, uint8_t leaf) {
  // Go's growth rule: double small slices, grow large ones by about 1.25x.
  int64_t cap = list->cap;
  if (need > cap * 2) cap = need;
  else if (cap < 256) cap = cap * 2;
  else
    while (cap < need) cap += (cap + 3 * 256) / 4;
  if (cap < 4) cap = 4;
  void *grown = alloc_elems((size_t)cap, elem_size, leaf);
  if (list->len) memcpy(grown, list->ptr, (size_t)list->len * elem_size);
  list->ptr = grown;
  list->cap = cap;
}

// A list operation that replaces the storage copies the new element in
// before releasing the old storage, because the element may live in it.

void ard_list_push(ard_list *list, const void *elem, size_t elem_size, uint8_t leaf) {
  void *replaced = NULL;
  if (list->len == list->cap) {
    replaced = list->ptr;
    list_grow(list, list->len + 1, elem_size, leaf);
  }
  memcpy((uint8_t *)list->ptr + (size_t)list->len * elem_size, elem, elem_size);
  list->len++;
  release(replaced);
}

void ard_list_prepend(ard_list *list, const void *elem, size_t elem_size, uint8_t leaf) {
  int64_t cap = list->len + 1;
  uint8_t *grown = alloc_elems((size_t)cap, elem_size, leaf);
  memcpy(grown, elem, elem_size);
  if (list->len) memcpy(grown + elem_size, list->ptr, (size_t)list->len * elem_size);
  void *replaced = list->ptr;
  list->ptr = grown;
  list->len = cap;
  list->cap = cap;
  release(replaced);
}

ard_list ard_list_copy(ard_list list, size_t elem_size, uint8_t leaf) {
  ard_list out = ard_list_make(list.len, list.len, elem_size, leaf);
  if (list.len) memcpy(out.ptr, list.ptr, (size_t)list.len * elem_size);
  return out;
}

void ard_list_swap(ard_list list, int64_t i, int64_t j, size_t elem_size) {
  if (i < 0 || i >= list.len) ard_index_panic(i, list.len);
  if (j < 0 || j >= list.len) ard_index_panic(j, list.len);
  if (i == j) return;
  uint8_t *a = (uint8_t *)list.ptr + (size_t)i * elem_size;
  uint8_t *b = (uint8_t *)list.ptr + (size_t)j * elem_size;
  for (size_t k = 0; k < elem_size; k++) {
    uint8_t t = a[k];
    a[k] = b[k];
    b[k] = t;
  }
}

// A stable merge sort: Ard's list sort keeps equal elements in order.
static void merge_sort(uint8_t *items, uint8_t *scratch, int64_t n, size_t size, ard_less_fn less, void *env) {
  if (n < 2) return;
  int64_t mid = n / 2;
  merge_sort(items, scratch, mid, size, less, env);
  merge_sort(items + (size_t)mid * size, scratch, n - mid, size, less, env);
  memcpy(scratch, items, (size_t)mid * size);
  int64_t i = 0, j = mid, k = 0;
  while (i < mid && j < n) {
    if (less(env, items + (size_t)j * size, scratch + (size_t)i * size))
      memmove(items + (size_t)k++ * size, items + (size_t)j++ * size, size);
    else
      memcpy(items + (size_t)k++ * size, scratch + (size_t)i++ * size, size);
  }
  while (i < mid) memcpy(items + (size_t)k++ * size, scratch + (size_t)i++ * size, size);
}

void ard_list_sort(ard_list list, size_t elem_size, uint8_t leaf, ard_less_fn less, void *env) {
  if (list.len < 2) return;
  // The scratch buffer is collector-managed so elements stay reachable while
  // the comparison callback allocates.
  uint8_t *scratch = alloc_elems((size_t)(list.len / 2 + 1), elem_size, leaf);
  merge_sort(list.ptr, scratch, list.len, elem_size, less, env);
}

// ---------------------------------------------------------------------------
// Maps
//
// An insertion-ordered hash map: entries live in a dense array in insertion
// order, and an open-addressed index table maps hashes to entry positions.
// ---------------------------------------------------------------------------

typedef struct ard_map {
  size_t key_size, value_size, entry_size;
  uint8_t leaf; // neither keys nor values hold pointers
  ard_hash_fn hash;
  ard_eq_fn eq;
  uint8_t *entries;  // [state:8 bytes][key][value] per entry, 8-aligned
  int64_t used;      // entries appended, including deleted ones
  int64_t live;
  int64_t entry_cap;
  int32_t *index;    // entry position + 1, 0 = empty, -1 = tombstone
  int64_t index_cap; // power of two
} ard_map;

#define MAP_HEADER 8

static size_t align8(size_t n) { return (n + 7) & ~(size_t)7; }

static uint8_t *map_entry(ard_map *m, int64_t i) { return m->entries + (size_t)i * m->entry_size; }
static uint8_t *entry_key(uint8_t *e) { return e + MAP_HEADER; }
static uint8_t *entry_value(ard_map *m, uint8_t *e) { return e + MAP_HEADER + align8(m->key_size); }

void *ard_map_new(size_t key_size, size_t value_size, uint8_t leaf, ard_hash_fn hash, ard_eq_fn eq) {
  ard_map *m = ard_alloc(sizeof *m);
  m->key_size = key_size;
  m->value_size = value_size;
  m->entry_size = MAP_HEADER + align8(key_size) + align8(value_size);
  m->leaf = leaf;
  m->hash = hash;
  m->eq = eq;
  return m;
}

int64_t ard_map_len(void *map) { return map ? ((ard_map *)map)->live : 0; }

// ard_map_free releases a map's own storage. The keys and values it holds are
// the caller's to free first.
void ard_map_free(void *map) {
  ard_map *m = map;
  if (!m) return;
  ard_free(m->entries);
  ard_free(m->index);
  ard_free(m);
}

void *ard_map_copy(void *map) {
  ard_map *from = map;
  if (!from) return NULL;
  ard_map *m = ard_alloc(sizeof *m);
  *m = *from;
  if (from->entry_cap > 0) {
    m->entries = alloc_elems((size_t)from->entry_cap, from->entry_size, from->leaf);
    memcpy(m->entries, from->entries, (size_t)from->used * from->entry_size);
  }
  if (from->index_cap > 0) {
    m->index = alloc_elems((size_t)from->index_cap, sizeof *m->index, 1);
    memcpy(m->index, from->index, (size_t)from->index_cap * sizeof *m->index);
  }
  return m;
}

static void map_index_insert(ard_map *m, uint64_t hash, int64_t position) {
  uint64_t mask = (uint64_t)m->index_cap - 1;
  uint64_t i = hash & mask;
  while (m->index[i] > 0) i = (i + 1) & mask;
  m->index[i] = (int32_t)(position + 1);
}

static void map_rebuild(ard_map *m, int64_t entry_cap) {
  // Compact deleted entries away, preserving insertion order.
  uint8_t *entries = alloc_elems((size_t)entry_cap, m->entry_size, m->leaf);
  int64_t used = 0;
  for (int64_t i = 0; i < m->used; i++) {
    uint8_t *e = map_entry(m, i);
    if (!e[0]) continue;
    memcpy(entries + (size_t)used * m->entry_size, e, m->entry_size);
    used++;
  }
  int64_t index_cap = 8;
  while (index_cap < entry_cap * 2) index_cap *= 2;
  release(m->entries);
  release(m->index);
  m->entries = entries;
  m->used = used;
  m->entry_cap = entry_cap;
  m->index = alloc_elems((size_t)index_cap, sizeof *m->index, 1);
  m->index_cap = index_cap;
  for (int64_t i = 0; i < used; i++) map_index_insert(m, m->hash(entry_key(map_entry(m, i))), i);
}

static int64_t map_find(ard_map *m, const void *key, uint64_t hash, uint64_t *slot) {
  if (!m->index_cap) return -1;
  uint64_t mask = (uint64_t)m->index_cap - 1;
  for (uint64_t i = hash & mask;; i = (i + 1) & mask) {
    int32_t at = m->index[i];
    if (at == 0) return -1;
    if (at < 0) continue;
    uint8_t *e = map_entry(m, at - 1);
    if (m->eq(entry_key(e), key)) {
      if (slot) *slot = i;
      return at - 1;
    }
  }
}

void *ard_map_key(void *map, const void *key) {
  ard_map *m = map;
  if (!m || !m->live) return NULL;
  int64_t at = map_find(m, key, m->hash(key), NULL);
  return at < 0 ? NULL : entry_key(map_entry(m, at));
}

void *ard_map_get(void *map, const void *key) {
  ard_map *m = map;
  if (!m || !m->live) return NULL;
  int64_t at = map_find(m, key, m->hash(key), NULL);
  return at < 0 ? NULL : entry_value(m, map_entry(m, at));
}

void ard_map_set(void *map, const void *key, const void *value) {
  ard_map *m = map;
  if (!m) ard_panic_cstr("assignment to entry in nil map");
  uint64_t hash = m->hash(key);
  int64_t at = map_find(m, key, hash, NULL);
  if (at >= 0) {
    memcpy(entry_value(m, map_entry(m, at)), value, m->value_size);
    return;
  }
  if (m->used == m->entry_cap) {
    int64_t cap = m->live * 2;
    if (cap < 8) cap = 8;
    // key and value may point into the old entries; they stay valid because
    // this frame still references the old array through m until reassigned,
    // and the copies below happen before any further allocation.
    uint8_t *old = m->entries;
    map_rebuild(m, cap);
    (void)old;
  }
  uint8_t *e = map_entry(m, m->used);
  e[0] = 1;
  memcpy(entry_key(e), key, m->key_size);
  memcpy(entry_value(m, e), value, m->value_size);
  map_index_insert(m, hash, m->used);
  m->used++;
  m->live++;
}

uint8_t ard_map_delete(void *map, const void *key) {
  ard_map *m = map;
  if (!m || !m->live) return 0;
  uint64_t slot;
  int64_t at = map_find(m, key, m->hash(key), &slot);
  if (at < 0) return 0;
  uint8_t *e = map_entry(m, at);
  memset(e, 0, m->entry_size);
  m->index[slot] = -1;
  m->live--;
  return 1;
}

uint8_t ard_map_next(void *map, int64_t *cursor, void **key, void **value) {
  ard_map *m = map;
  if (!m) return 0;
  while (*cursor < m->used) {
    uint8_t *e = map_entry(m, (*cursor)++);
    if (!e[0]) continue;
    *key = entry_key(e);
    *value = entry_value(m, e);
    return 1;
  }
  return 0;
}

// ---------------------------------------------------------------------------
// Fibers and channels
//
// Every fiber has its own stack and runs until it blocks on a channel or
// returns. The scheduler is a FIFO run queue on one OS thread, so fibers
// never run in parallel and need no locks. A fiber that never blocks is
// never preempted.
// ---------------------------------------------------------------------------

#define FIBER_STACK ((size_t)1 << 20)
#define FIBER_GUARD ((size_t)1 << 16)

typedef struct fiber {
  // Lowest usable address. NULL for the main fiber and for a fiber that has
  // not run yet.
  uint8_t *stack;
  void *stack_base; // highest address of the stack
  void *saved_sp;   // stack pointer while switched out; see ard_switch
  void *fn, *env;
  struct fiber *next;                 // run queue link
  struct fiber *all_prev, *all_next;  // list of live fibers, for the collector
} fiber;

// ard_switch saves the callee-saved registers on the running stack, stores
// the resulting stack pointer in *save, then resumes the stack at load. The
// registers are saved on the stack rather than in the fiber so that the
// collector finds any heap pointer they hold when it scans a parked fiber.
//
// The switch is written by hand because makecontext and swapcontext cost far
// more than a fiber can afford: they make a system call per switch to save
// the signal mask, and on macOS makecontext clears the whole stack, which
// touches every page of it.
void ard_switch(void **save, void *load) __asm__("ard_switch");

// fiber_frame lays out the saved registers of a fiber that has not run yet,
// so that the first switch to it returns into entry with an aligned stack.
static void *fiber_frame(void *stack_top, void (*entry)(void));

#if defined(__aarch64__)
// x19-x28, the frame pointer, the link register and d8-d15.
#define SWITCH_FRAME 160
__asm__(
    ".text\n"
    ".p2align 2\n"
    "ard_switch:\n"
    "  sub sp, sp, #160\n"
    "  stp x19, x20, [sp, #0]\n"
    "  stp x21, x22, [sp, #16]\n"
    "  stp x23, x24, [sp, #32]\n"
    "  stp x25, x26, [sp, #48]\n"
    "  stp x27, x28, [sp, #64]\n"
    "  stp x29, x30, [sp, #80]\n"
    "  stp d8, d9, [sp, #96]\n"
    "  stp d10, d11, [sp, #112]\n"
    "  stp d12, d13, [sp, #128]\n"
    "  stp d14, d15, [sp, #144]\n"
    "  mov x9, sp\n"
    "  str x9, [x0]\n"
    "  mov sp, x1\n"
    "  ldp x19, x20, [sp, #0]\n"
    "  ldp x21, x22, [sp, #16]\n"
    "  ldp x23, x24, [sp, #32]\n"
    "  ldp x25, x26, [sp, #48]\n"
    "  ldp x27, x28, [sp, #64]\n"
    "  ldp x29, x30, [sp, #80]\n"
    "  ldp d8, d9, [sp, #96]\n"
    "  ldp d10, d11, [sp, #112]\n"
    "  ldp d12, d13, [sp, #128]\n"
    "  ldp d14, d15, [sp, #144]\n"
    "  add sp, sp, #160\n"
    "  ret\n");

static void *fiber_frame(void *stack_top, void (*entry)(void)) {
  uintptr_t *frame = (uintptr_t *)((uint8_t *)stack_top - SWITCH_FRAME);
  memset(frame, 0, SWITCH_FRAME);
  frame[11] = (uintptr_t)entry; // the link register slot
  return frame;
}
#elif defined(__x86_64__) && !defined(_WIN32)
// rbp, rbx and r12-r15, below the return address.
__asm__(
    ".text\n"
    ".p2align 4\n"
    "ard_switch:\n"
    "  pushq %rbp\n"
    "  pushq %rbx\n"
    "  pushq %r12\n"
    "  pushq %r13\n"
    "  pushq %r14\n"
    "  pushq %r15\n"
    "  movq %rsp, (%rdi)\n"
    "  movq %rsi, %rsp\n"
    "  popq %r15\n"
    "  popq %r14\n"
    "  popq %r13\n"
    "  popq %r12\n"
    "  popq %rbx\n"
    "  popq %rbp\n"
    "  retq\n");

static void *fiber_frame(void *stack_top, void (*entry)(void)) {
  // Six registers, the address ard_switch returns to, then a null return
  // address for entry, which leaves the stack where a call would.
  uintptr_t *frame = (uintptr_t *)stack_top - 8;
  memset(frame, 0, 8 * sizeof *frame);
  frame[6] = (uintptr_t)entry;
  return frame;
}
#else
#error "the Ard native runtime has no fiber switch for this architecture"
#endif

typedef struct wait_state {
  uint8_t done;
  uint8_t ok;
  int64_t which;
} wait_state;

// A waiter lives on its fiber's stack while the fiber is parked.
typedef struct waiter {
  fiber *f;
  void *slot;
  int64_t index;
  wait_state *state;
  struct waiter *next;
} waiter;

typedef struct ard_chan {
  size_t elem_size;
  int64_t cap, len, head;
  uint8_t *buffer;
  uint8_t closed;
  // handles counts the values that refer to the channel, in a program that
  // frees its values. A collected program never reads it.
  int64_t handles;
  waiter *recvq, *recvq_tail;
  waiter *sendq, *sendq_tail;
} ard_chan;

static fiber main_fiber;
static fiber *current = &main_fiber;
static fiber *run_head, *run_tail;
static fiber *all_fibers;
static fiber *zombie;

static void link_fiber(fiber *f) {
  f->all_prev = NULL;
  f->all_next = all_fibers;
  if (all_fibers) all_fibers->all_prev = f;
  all_fibers = f;
}

static void unlink_fiber(fiber *f) {
  if (f->all_prev) f->all_prev->all_next = f->all_next;
  else all_fibers = f->all_next;
  if (f->all_next) f->all_next->all_prev = f->all_prev;
}

static void fibers_init(void *base) {
  main_fiber.stack_base = base;
  link_fiber(&main_fiber);
}

static void mark_fibers(void) {
  for (fiber *f = all_fibers; f; f = f->all_next) {
    mark_word((uintptr_t)f->env);
    if (f == current) continue; // its stack is the one being scanned
    // Everything a parked fiber holds, saved registers included, lies
    // between its saved stack pointer and the top of its stack.
    uintptr_t low = (uintptr_t)f->saved_sp;
    uintptr_t high = (uintptr_t)f->stack_base;
    if (low < high) mark_range((void *)low, high - low);
  }
}

static void ready(fiber *f) {
  f->next = NULL;
  if (run_tail) run_tail->next = f;
  else run_head = f;
  run_tail = f;
}

// Stacks of finished fibers are kept for the next fibers to start, because
// mapping a stack costs far more than everything else a short fiber does.
// The pool is bounded so a burst of fibers does not hold its memory forever.
#define STACK_POOL 1024
static uint8_t *stack_pool[STACK_POOL];
static size_t stack_pool_count;

// stack_acquire returns the lowest usable address of a fiber stack.
static uint8_t *stack_acquire(void) {
  if (stack_pool_count > 0) return stack_pool[--stack_pool_count];
  uint8_t *region = mmap(NULL, FIBER_STACK + FIBER_GUARD, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
  if (region == MAP_FAILED) ard_panic_cstr("out of memory");
  // The guard sits below the stack, so an overflow faults instead of
  // corrupting whatever is mapped there.
  mprotect(region, FIBER_GUARD, PROT_NONE);
  return region + FIBER_GUARD;
}

static void stack_release(uint8_t *stack) {
  if (stack_pool_count < STACK_POOL) {
    stack_pool[stack_pool_count++] = stack;
    return;
  }
  munmap(stack - FIBER_GUARD, FIBER_STACK + FIBER_GUARD);
}

static void reap(void) {
  if (!zombie) return;
  stack_release(zombie->stack);
  free(zombie);
  zombie = NULL;
}

static void fiber_entry(void);

static void switch_to(fiber *next) {
  fiber *prev = current;
  if (!next->stack_base) {
    // A fiber gets its stack when it first runs, not when it is started, so
    // fibers that are started together and finish quickly share a few stacks.
    next->stack = stack_acquire();
    next->stack_base = next->stack + FIBER_STACK;
    next->saved_sp = fiber_frame(next->stack_base, fiber_entry);
  }
  current = next;
  stack_base = next->stack_base;
  ard_switch(&prev->saved_sp, next->saved_sp);
  reap();
}

// park suspends the current fiber until another fiber makes it ready.
static void park(void) {
  fiber *next = run_head;
  if (!next) ard_panic_cstr("all fibers are asleep - deadlock!");
  run_head = next->next;
  if (!run_head) run_tail = NULL;
  switch_to(next);
}

static void fiber_entry(void) {
  reap();
  fiber *f = current;
  ((uint8_t (*)(void *))f->fn)(f->env);
#ifdef ARD_NO_COLLECTOR
  // The fiber owned the closure it ran.
  ard_env_free(f->env);
#endif
  // The stack is still in use here, so it is freed once another fiber runs.
  unlink_fiber(f);
  zombie = f;
  park();
  abort(); // a finished fiber is never resumed
}

void ard_async_start(void *fn, void *env) {
  fiber *f = calloc(1, sizeof *f);
  if (!f) ard_panic_cstr("out of memory");
  f->fn = fn;
  f->env = env;
  link_fiber(f);
  ready(f);
}

void *ard_chan_new(int64_t capacity, size_t elem_size, uint8_t leaf) {
  if (capacity < 0) ard_panic_cstr("channel capacity must not be negative");
  ard_chan *c = ard_alloc(sizeof *c);
  c->elem_size = elem_size ? elem_size : 1;
  c->cap = capacity;
  c->handles = 1;
  if (capacity > 0) c->buffer = alloc_elems((size_t)capacity, c->elem_size, leaf);
  return c;
}

void *ard_chan_retain(void *chan) {
  if (chan) ((ard_chan *)chan)->handles++;
  return chan;
}

void ard_chan_release(void *chan, void (*drop)(void *)) {
  ard_chan *c = chan;
  if (!c || --c->handles > 0) return;
  // A fiber waiting on the channel holds a handle to it, so nothing waits
  // here. What is left is whatever was sent and never received.
  for (int64_t i = 0; drop && i < c->len; i++) {
    drop(c->buffer + (size_t)((c->head + i) % c->cap) * c->elem_size);
  }
  if (c->buffer) ard_free(c->buffer);
  ard_free(c);
}

static void enqueue(waiter **head, waiter **tail, waiter *w) {
  w->next = NULL;
  if (*tail) (*tail)->next = w;
  else *head = w;
  *tail = w;
}

// dequeue removes the first waiter whose fiber is still waiting.
static waiter *dequeue(waiter **head, waiter **tail) {
  while (*head) {
    waiter *w = *head;
    *head = w->next;
    if (!*head) *tail = NULL;
    if (!w->state->done) return w;
  }
  return NULL;
}

static void unlink_waiter(waiter **head, waiter **tail, waiter *w) {
  waiter *prev = NULL;
  for (waiter *at = *head; at; prev = at, at = at->next) {
    if (at != w) continue;
    if (prev) prev->next = at->next;
    else *head = at->next;
    if (*tail == at) *tail = prev;
    return;
  }
}

static void complete(waiter *w, uint8_t ok) {
  w->state->done = 1;
  w->state->ok = ok;
  w->state->which = w->index;
  ready(w->f);
}

static void buffer_push(ard_chan *c, const void *value) {
  int64_t at = (c->head + c->len) % c->cap;
  memcpy(c->buffer + (size_t)at * c->elem_size, value, c->elem_size);
  c->len++;
}

static void buffer_pop(ard_chan *c, void *out) {
  uint8_t *slot = c->buffer + (size_t)c->head * c->elem_size;
  memcpy(out, slot, c->elem_size);
  memset(slot, 0, c->elem_size);
  c->head = (c->head + 1) % c->cap;
  c->len--;
}

// try_send sends without blocking and reports whether it did.
static int try_send(ard_chan *c, const void *value) {
  if (c->closed) ard_panic_cstr("send on closed channel");
  waiter *w = dequeue(&c->recvq, &c->recvq_tail);
  if (w) {
    memcpy(w->slot, value, c->elem_size);
    complete(w, 1);
    return 1;
  }
  if (c->len < c->cap) {
    buffer_push(c, value);
    return 1;
  }
  return 0;
}

// try_recv receives without blocking. It returns 0 when it would block,
// 1 for a value, and 2 when the channel is closed and drained.
static int try_recv(ard_chan *c, void *out) {
  if (c->len > 0) {
    buffer_pop(c, out);
    waiter *w = dequeue(&c->sendq, &c->sendq_tail);
    if (w) {
      buffer_push(c, w->slot);
      complete(w, 1);
    }
    return 1;
  }
  waiter *w = dequeue(&c->sendq, &c->sendq_tail);
  if (w) {
    memcpy(out, w->slot, c->elem_size);
    complete(w, 1);
    return 1;
  }
  if (c->closed) {
    memset(out, 0, c->elem_size);
    return 2;
  }
  return 0;
}

static _Noreturn void block_forever(void) {
  for (;;) park();
}

void ard_chan_send(void *chan, const void *value) {
  ard_chan *c = chan;
  if (!c) block_forever();
  if (try_send(c, value)) return;
  wait_state state = {0};
  waiter w = {current, (void *)value, 0, &state, NULL};
  enqueue(&c->sendq, &c->sendq_tail, &w);
  park();
  if (!state.ok) ard_panic_cstr("send on closed channel");
}

uint8_t ard_chan_recv(void *chan, void *out) {
  ard_chan *c = chan;
  if (!c) block_forever();
  int got = try_recv(c, out);
  if (got) return got == 1;
  wait_state state = {0};
  waiter w = {current, out, 0, &state, NULL};
  enqueue(&c->recvq, &c->recvq_tail, &w);
  park();
  return state.ok;
}

void ard_chan_close(void *chan) {
  ard_chan *c = chan;
  if (!c) ard_panic_cstr("close of nil channel");
  if (c->closed) ard_panic_cstr("close of closed channel");
  c->closed = 1;
  waiter *w;
  while ((w = dequeue(&c->recvq, &c->recvq_tail))) {
    memset(w->slot, 0, c->elem_size);
    complete(w, 0);
  }
  while ((w = dequeue(&c->sendq, &c->sendq_tail))) complete(w, 0);
}

int64_t ard_select(ard_select_arm *arms, int64_t count, uint8_t has_default) {
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    if (arms[i].kind == 1) {
      if (try_send(c, arms[i].value)) return i;
      continue;
    }
    int got = try_recv(c, arms[i].value);
    if (got) {
      arms[i].ok = got == 1;
      return i;
    }
  }
  if (has_default) return -1;

  wait_state state = {0};
  waiter *waiters = alloca((size_t)(count ? count : 1) * sizeof *waiters);
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    waiters[i] = (waiter){current, arms[i].value, i, &state, NULL};
    if (arms[i].kind == 1) enqueue(&c->sendq, &c->sendq_tail, &waiters[i]);
    else enqueue(&c->recvq, &c->recvq_tail, &waiters[i]);
  }
  park();
  // The waiters are about to go out of scope; take them off every queue.
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    if (arms[i].kind == 1) unlink_waiter(&c->sendq, &c->sendq_tail, &waiters[i]);
    else unlink_waiter(&c->recvq, &c->recvq_tail, &waiters[i]);
  }
  if (arms[state.which].kind == 1 && !state.ok) ard_panic_cstr("send on closed channel");
  arms[state.which].ok = state.ok;
  return state.which;
}
