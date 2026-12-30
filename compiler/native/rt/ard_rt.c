// Ard native runtime. See ard_rt.h for the ABI.
#define _XOPEN_SOURCE 700
#define _DARWIN_C_SOURCE
#define _DEFAULT_SOURCE
#include "ard_rt.h"
#include "ard_case.h"

#ifdef _WIN32
_Noreturn void ard_panic_cstr(const char *message);
#include "ard_win.h"
#else
#include <alloca.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <ftw.h>
#include <limits.h>
#include <math.h>
#include <grp.h>
#include <netdb.h>
#include <pwd.h>
#include <netinet/in.h>
#include <netinet/tcp.h>
#include <poll.h>
#include <pthread.h>
#include <sched.h>
#include <setjmp.h>
#include <signal.h>
#include <spawn.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <sys/mman.h>
#include <sys/random.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <sys/stat.h>
#include <sys/uio.h>
#include <sys/wait.h>
#include <unistd.h>
// Memory from posix_memalign is given back like any other.
#define aligned_free(memory) free(memory)
#endif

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
// Workers
//
// A program runs its fibers on several OS threads. Each thread is a worker:
// it owns a queue of fibers that are ready to run, a cache of heap blocks to
// allocate from, and the state the collector needs to stop it. A fiber may
// run on a different worker every time it is resumed, so nothing may keep a
// worker pointer across a switch; self() is asked again instead.
// ---------------------------------------------------------------------------

#define SMALL_MAX 2048
#define NUM_CLASSES 24
#define STACK_POOL 256
#define MAX_WORKERS 256
#define RUN_RING 256

typedef struct spinlock {
  _Atomic uint8_t held;
} spinlock;

static inline void cpu_relax(void) {
#if defined(__x86_64__)
  __builtin_ia32_pause();
#elif defined(__aarch64__)
  __asm__ volatile("yield");
#endif
}

// A spinlock guards a few instructions, so a waiter is better off spinning
// than sleeping. It yields the processor once the holder has plainly been
// descheduled.
static void spin_lock(spinlock *l) {
  // Each failed try waits twice as long as the last, so that many waiters
  // do not keep pulling the lock's cache line away from its holder.
  for (int tries = 0, wait = 1;; tries++) {
    if (!atomic_load_explicit(&l->held, memory_order_relaxed) &&
        !atomic_exchange_explicit(&l->held, 1, memory_order_acquire))
      return;
    if (tries < 64) {
      for (int i = 0; i < wait; i++) cpu_relax();
      if (wait < 64) wait *= 2;
    } else {
      sched_yield();
    }
  }
}

static void spin_unlock(spinlock *l) { atomic_store_explicit(&l->held, 0, memory_order_release); }

typedef struct block block;
struct child_run;
typedef struct worker worker;

typedef struct fiber {
  // Lowest usable address. NULL for the main fiber and for a fiber that has
  // not run yet.
  uint8_t *stack;
  void *stack_base; // highest address of the stack
  void *saved_sp;   // stack pointer while switched out; see ard_switch
  void *fn, *env;
  struct fiber *next;                // run queue link
  struct fiber *all_prev, *all_next; // its home worker's list of fibers
  worker *home;                      // the worker whose list holds the fiber
  struct fiber *dead_next;           // its home worker's list of finished fibers
  uint8_t finished;                  // the fiber has returned; its stack is gone
  uint8_t running;                   // set by the collector while it scans
  int64_t io_status;                 // how the fiber's last call that returns a value ended
  uint8_t io_from[28], io_from_size; // where the datagram the fiber last received came from
  struct child_run *last_run;        // the program the fiber last ran, until it has taken its output
  int64_t started[3];                // the pipes of the program the fiber last started
  // C (ADR 0137). bound is the worker the fiber may only run on while it
  // is set. c_depth counts the calls into C the fiber is in, and callback
  // names the function exported to C it runs for the innermost of them.
  // foreign marks a fiber started for a thread C made, whose env is that
  // thread's.
  worker *bound;
  int32_t c_depth;
  uint8_t foreign;
  const char *callback;
} fiber;

struct worker {
  int id;
  pthread_t thread;
  // The fiber running on this thread, or NULL while the thread is in its
  // scheduler.
  fiber *current;
  // The scheduler's stack pointer while a fiber runs.
  void *sched_sp;
  // Work that the context a switch arrives in does for the one that left:
  // the fiber that left is only safe to resume once its stack is no longer
  // in use, so what would let another worker resume it waits until then.
  void (*after)(void *);
  void *after_arg;
  // The stack of a fiber that finished on this worker, given back once it
  // is no longer in use, and somewhere for the switch away from it to save
  // a stack pointer nothing will read.
  uint8_t *zombie_stack;
  void *discarded_sp;

  // The fibers ready to run here: a ring that this worker adds to at the
  // tail and everyone takes from at the head, so a worker looking for work
  // never holds up the one it takes from. This is the queue Go's scheduler
  // uses. A ring that is full spills half of itself into the shared queue.
  _Atomic uint32_t run_head, run_tail;
  _Atomic(fiber *) run_ring[RUN_RING];
  // tick counts the switches this worker has made. A worker looking for
  // work reads it to tell a busy worker that will run its own queue soon
  // from one whose queue is going nowhere.
  _Atomic uint64_t tick;
  // The tick last read from each other worker, and when it was first read.
  uint64_t *seen_tick;
  uint64_t *seen_at;

  // The fibers this worker started. Only this worker's thread changes the
  // list, so it needs no lock; the collector reads it with the world
  // stopped. A fiber that finishes on another worker is put on dead, and
  // this worker takes it off the list when it next comes by.
  fiber *fibers;
  _Atomic(fiber *) dead;

  // Stacks of finished fibers are kept for the next fibers to start, because
  // mapping a stack costs far more than everything else a short fiber does.
  // The pool is bounded so a burst of fibers does not hold its memory
  // forever.
  uint8_t *stack_pool[STACK_POOL];
  size_t stack_pool_count;

  // Blocks this worker allocates from, indexed by whether the block holds
  // leaf objects, then by size class. No other worker touches them.
  block *classes[2][NUM_CLASSES];
  // Blocks of this worker's in which another worker freed an object.
  _Atomic(block *) revive;
  size_t alloc_bytes; // allocated since this worker last told the collector
  // Objects this worker allocated, less the ones it freed. Only the sum
  // over all workers means anything.
  _Atomic int64_t objects;

  // safe is set while the collector may run: the thread is in its
  // scheduler, or waiting at a safepoint with safe_sp marking how far down
  // its fiber's stack is in use.
  _Atomic int safe;
  void *safe_sp;
  // Set by the monitor to have the fiber running here give way at the end
  // of its next pass of a loop.
  _Atomic int give_way;

  // Where a read from a socket lands before it is copied into a string.
  uint8_t *io_buffer;
  size_t io_buffer_size;

  // C (ADR 0137). c_fiber_sp is how far down the running fiber's stack is
  // in use at its innermost call into C, and c_direct whether that call
  // runs on the fiber's own stack. c_next is where on this thread's stack a
  // call into C made from a callback starts, below the C that called back,
  // or NULL. resume is a fiber bound here that was made ready, and own_wake
  // wakes the thread for it. blocked_in names the callback whose fiber
  // holds this thread while it waits. in_c is set while a fiber is in C
  // here, and not back in a callback.
  void *c_fiber_sp;
  void *c_next;
  uint8_t c_direct;
  _Atomic uint8_t in_c;
  fiber *resume;
  pthread_cond_t own_wake;
  _Atomic(const char *) blocked_in;
} __attribute__((aligned(128)));

static worker *workers;
// nworkers is how many workers there are room for, and nwanted how many
// the program starts with. A program that imports C starts more when every
// one is in C (ADR 0137); any other has room for only those it wants.
static int nworkers = 1, nwanted = 1;

static _Thread_local worker *tls_worker;

// self returns the worker of the calling thread. It is not inlined so that a
// caller cannot hold on to a thread-local address across a switch that
// resumes it on another thread.
__attribute__((noinline)) static worker *self(void) {
  __asm__ volatile("");
  return tls_worker;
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
//
// A small block belongs to one worker at a time, which allocates from it
// without a lock. Everything shared between workers (the table of blocks,
// the pool of blocks with room, large objects) is guarded by heap_lock. A
// collection stops every other worker first, so marking and sweeping run
// alone; see "Stopping the world" below.
// ---------------------------------------------------------------------------

#define BLOCK_SHIFT 16
#define BLOCK_SIZE ((size_t)1 << BLOCK_SHIFT)
#define BLOCK_MASK (BLOCK_SIZE - 1)
#define GRANULE 16

struct block {
  uint32_t magic;
  uint16_t kind;        // 0 = small, 1 = large head
  uint16_t leaf;        // 1 when the objects hold no pointers and are never scanned
  size_t obj_size;      // small: slot size; large: payload size
  size_t num_objs;      // small: slot count
  size_t span;          // large: number of 64 KiB units
  struct block *next;   // small: next block in its owner's list, or in the pool
  void *free_list;      // small: free slots
  uint8_t *mark;        // small: one byte per slot; large: one byte
  _Atomic uint8_t *alloc; // small: one byte per slot, 1 when allocated
  size_t live;          // small: allocated slot count, as its owner knows it
  uint8_t listed;       // small: in its owner's list of blocks to allocate from, or in the pool
  uint8_t *data;
  // The worker that allocates from the block. NULL for a block in the pool.
  _Atomic(worker *) owner;
  // Slots freed by workers other than the owner, which takes them back when
  // it runs out of its own.
  _Atomic(void *) remote;
  // Set while the block is on its owner's revive list.
  _Atomic uint8_t revive_pending;
  struct block *revive_next;
};

#define BLOCK_MAGIC 0xA4D0B10Cu

static const size_t class_sizes[NUM_CLASSES] = {
    16, 32, 48, 64, 80, 96, 112, 128, 160, 192, 224, 256,
    320, 384, 448, 512, 640, 768, 896, 1024, 1280, 1536, 1792, 2048};

static pthread_mutex_t heap_lock = PTHREAD_MUTEX_INITIALIZER;

// Blocks with free slots that no worker owns: what a collection leaves
// behind. Guarded by heap_lock.
static block *pool[2][NUM_CLASSES];

// Open-addressed table from block-unit address to its owning block header.
// It is written under heap_lock. A program that frees its own memory reads
// it on every free, from any worker, so reads take no lock: a reader checks
// unit_seq before and after, and looks again if a writer got in between.
// A table that has been outgrown is kept, because a reader may still be
// looking through it.
typedef struct unit_table {
  _Atomic uintptr_t *keys;
  _Atomic(block *) *vals;
  size_t cap;
} unit_table;
static _Atomic(unit_table *) units;
static size_t unit_count;
static _Atomic uint64_t unit_seq;

static block **all_blocks;
static size_t all_count, all_cap;

static uintptr_t heap_lo = UINTPTR_MAX, heap_hi;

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
// A worker adds what it allocated to the shared count this many bytes at a
// time, so that allocating does not write to memory every worker reads.
#define ALLOC_FLUSH ((size_t)32 << 10)
static _Atomic size_t bytes_since_gc, gc_threshold = GC_MIN_THRESHOLD;

// With ARD_GC_STRESS set to a number in the environment, a program
// collects at every that-many allocations, and what a collection frees is
// overwritten. A test of the collector asks for it: something freed while
// it was still in use is then read as plainly wrong, on every run, and not
// as whatever happened to be left there on one run in a few.
static long gc_stress;
static _Atomic long gc_stress_count;
static size_t live_bytes;
static int64_t gc_cycles;

static void **mark_stack;
static size_t mark_top, mark_cap;

static void *xmalloc(size_t n) {
  void *p = malloc(n);
  if (!p) ard_panic_cstr("out of memory");
  return p;
}

static char *xstrdup(const char *text) {
  size_t size = strlen(text) + 1;
  return memcpy(xmalloc(size), text, size);
}

static void *xcalloc(size_t n, size_t size) {
  void *p = calloc(n, size);
  if (!p) ard_panic_cstr("out of memory");
  return p;
}

static size_t unit_slot(uintptr_t key, size_t cap) {
  return (size_t)((key >> BLOCK_SHIFT) * 0x9E3779B97F4A7C15ull) & (cap - 1);
}

static void unit_insert_raw(unit_table *t, uintptr_t key, block *b) {
  size_t i = unit_slot(key, t->cap);
  while (atomic_load_explicit(&t->keys[i], memory_order_relaxed)) i = (i + 1) & (t->cap - 1);
  atomic_store_explicit(&t->vals[i], b, memory_order_relaxed);
  atomic_store_explicit(&t->keys[i], key, memory_order_relaxed);
}

// The writers below run under heap_lock, or while the world is stopped.
static void unit_write_begin(void) { atomic_fetch_add(&unit_seq, 1); }
static void unit_write_end(void) { atomic_fetch_add(&unit_seq, 1); }

static void unit_insert(uintptr_t key, block *b) {
  unit_table *t = atomic_load(&units);
  if (!t || (unit_count + 1) * 2 > t->cap) {
    unit_table *grown = xmalloc(sizeof *grown);
    grown->cap = t ? t->cap * 2 : 1024;
    grown->keys = xcalloc(grown->cap, sizeof *grown->keys);
    grown->vals = xcalloc(grown->cap, sizeof *grown->vals);
    for (size_t i = 0; t && i < t->cap; i++) {
      uintptr_t k = atomic_load_explicit(&t->keys[i], memory_order_relaxed);
      if (k) unit_insert_raw(grown, k, atomic_load_explicit(&t->vals[i], memory_order_relaxed));
    }
    atomic_store(&units, grown);
    t = grown;
  }
  unit_insert_raw(t, key, b);
  unit_count++;
}

static void unit_remove(uintptr_t key) {
  unit_table *t = atomic_load(&units);
  size_t mask = t->cap - 1;
  size_t i = unit_slot(key, t->cap);
  for (;;) {
    uintptr_t k = atomic_load_explicit(&t->keys[i], memory_order_relaxed);
    if (k == key) break;
    if (!k) return;
    i = (i + 1) & mask;
  }
  atomic_store_explicit(&t->keys[i], 0, memory_order_relaxed);
  unit_count--;
  // Re-insert the rest of the probe run so lookups still find it.
  for (i = (i + 1) & mask;; i = (i + 1) & mask) {
    uintptr_t k = atomic_load_explicit(&t->keys[i], memory_order_relaxed);
    if (!k) break;
    block *v = atomic_load_explicit(&t->vals[i], memory_order_relaxed);
    atomic_store_explicit(&t->keys[i], 0, memory_order_relaxed);
    unit_insert_raw(t, k, v);
  }
}

static block *unit_probe(uintptr_t key) {
  unit_table *t = atomic_load_explicit(&units, memory_order_acquire);
  if (!t) return NULL;
  size_t mask = t->cap - 1;
  // A writer can leave a probe run without its end for a moment; the bound
  // keeps a reader that sees that from going round forever.
  for (size_t i = unit_slot(key, t->cap), n = 0; n < t->cap; i = (i + 1) & mask, n++) {
    uintptr_t k = atomic_load_explicit(&t->keys[i], memory_order_relaxed);
    if (!k) return NULL;
    if (k == key) return atomic_load_explicit(&t->vals[i], memory_order_relaxed);
  }
  return NULL;
}

static block *unit_lookup(uintptr_t addr) {
  uintptr_t key = addr & ~(uintptr_t)BLOCK_MASK;
  for (;;) {
    uint64_t before = atomic_load(&unit_seq);
    if (before & 1) {
      cpu_relax();
      continue;
    }
    block *b = unit_probe(key);
    if (atomic_load(&unit_seq) == before) return b;
  }
}

static void *block_memory(size_t units_wanted) {
  void *mem = NULL;
  if (posix_memalign(&mem, BLOCK_SIZE, units_wanted * BLOCK_SIZE) != 0 || !mem) ard_panic_cstr("out of memory");
  uintptr_t lo = (uintptr_t)mem, hi = lo + units_wanted * BLOCK_SIZE;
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

// new_small_block is called with heap_lock held.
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
  unit_write_begin();
  unit_insert((uintptr_t)b->data, b);
  unit_write_end();
  track_block(b);
  return b;
}

static int size_class(size_t size) {
  for (int i = 0; i < NUM_CLASSES; i++)
    if (size <= class_sizes[i]) return i;
  return -1;
}

static void list_block(worker *w, block *b) {
  int cls = size_class(b->obj_size);
  b->next = w->classes[b->leaf][cls];
  b->listed = 1;
  w->classes[b->leaf][cls] = b;
}

// take_remote moves the slots other workers freed in b onto its free list,
// and reports whether there were any. Only b's owner calls it.
static int take_remote(block *b) {
  if (!atomic_load_explicit(&b->remote, memory_order_relaxed)) return 0;
  void **slot = atomic_exchange(&b->remote, NULL);
  while (slot) {
    void **next = *slot;
    *slot = b->free_list;
    b->free_list = slot;
    b->live--;
    slot = next;
  }
  return 1;
}

// refill finds a block with room for w to allocate from in a size class.
static block *refill(worker *w, int leaf, int cls) {
  // First the blocks of its own that other workers freed objects in.
  block *revived = atomic_exchange(&w->revive, NULL);
  while (revived) {
    block *next = revived->revive_next;
    // Cleared before the slots are taken, so a free that comes after this
    // puts the block back on the list.
    atomic_store(&revived->revive_pending, 0);
    take_remote(revived);
    if (!revived->listed && revived->free_list) list_block(w, revived);
    revived = next;
  }
  block *b = w->classes[leaf][cls];
  if (b) return b;

  // Then blocks no worker owns, a few at a time so that workers neither
  // meet at the lock for every block nor hoard the pool. Failing that, a
  // new block.
  pthread_mutex_lock(&heap_lock);
  size_t slots = 0;
  for (int taken = 0; pool[leaf][cls] && taken < 8 && slots < 256; taken++) {
    b = pool[leaf][cls];
    pool[leaf][cls] = b->next;
    slots += b->num_objs - b->live;
    atomic_store(&b->owner, w);
    b->next = w->classes[leaf][cls];
    w->classes[leaf][cls] = b;
  }
  if (!w->classes[leaf][cls]) {
    b = new_small_block(cls, leaf);
    atomic_store(&b->owner, w);
    b->listed = 1;
    w->classes[leaf][cls] = b;
  }
  pthread_mutex_unlock(&heap_lock);
  return w->classes[leaf][cls];
}

_Atomic int ard_poll;
// What ard_poll is raised for.
#define POLL_COLLECT 1
#define POLL_GIVE_WAY 2

// A program built with ARD_NO_COLLECTOR never collects: its project turned
// the collector off, so nothing it allocates is reclaimed by tracing.
static void gc_maybe_collect(worker *w, size_t size) {
#ifndef ARD_NO_COLLECTOR
  if (atomic_load_explicit(&ard_poll, memory_order_relaxed)) ard_safepoint_collect();
  if (gc_stress && ++gc_stress_count % gc_stress == 0) ard_gc_collect();
  w->alloc_bytes += size;
  if (w->alloc_bytes < ALLOC_FLUSH) return;
  size_t total = atomic_fetch_add(&bytes_since_gc, w->alloc_bytes) + w->alloc_bytes;
  w->alloc_bytes = 0;
  if (total >= atomic_load(&gc_threshold)) ard_gc_collect();
#else
  (void)w;
  (void)size;
#endif
}

static void count_object(worker *w, int64_t by) {
  // Only w writes the count, so it needs no atomic add.
  atomic_store_explicit(&w->objects, atomic_load_explicit(&w->objects, memory_order_relaxed) + by, memory_order_relaxed);
}

// allocate returns memory for one object. A leaf object holds no pointers and
// is never scanned. Memory is cleared unless raw is set, which only a leaf
// may ask for: the collector reads every word of everything else.
static void *allocate(size_t size, int leaf, int raw) {
  if (size == 0) size = 1;
  // Nothing here switches fibers, so the thread's worker is read directly.
  worker *w = tls_worker;
  gc_maybe_collect(w, size);
  count_object(w, 1);
  if (size <= SMALL_MAX) {
    int cls = size_class(size);
    block *b = w->classes[leaf][cls];
    for (;;) {
      while (b && !b->free_list && !take_remote(b)) {
        b->listed = 0;
        w->classes[leaf][cls] = b = b->next;
      }
      if (b) break;
      b = refill(w, leaf, cls);
    }
    void **slot = b->free_list;
    b->free_list = *slot;
    size_t index = (size_t)((uint8_t *)slot - b->data) / b->obj_size;
    atomic_store_explicit(&b->alloc[index], 1, memory_order_relaxed);
    b->live++;
    if (!raw) memset(slot, 0, b->obj_size);
    return slot;
  }
  size_t span = (size + BLOCK_MASK) >> BLOCK_SHIFT;
  block *b = xcalloc(1, sizeof *b);
  b->magic = BLOCK_MAGIC;
  b->kind = 1;
  b->leaf = (uint16_t)leaf;
  b->obj_size = size;
  b->span = span;
  b->mark = xcalloc(1, 1);
  pthread_mutex_lock(&heap_lock);
  b->data = block_memory(span);
  unit_write_begin();
  for (size_t i = 0; i < span; i++) unit_insert((uintptr_t)b->data + i * BLOCK_SIZE, b);
  unit_write_end();
  track_block(b);
  pthread_mutex_unlock(&heap_lock);
  // No collection can start before this fiber reaches a safepoint, so the
  // object is cleared in time, and without holding up other workers.
  if (!raw) memset(b->data, 0, span * BLOCK_SIZE);
  return b->data;
}

// ard_free releases one object, given the address ard_alloc returned for it.
// Only a program that manages its own memory calls it; freeing an object
// twice, or one that was never allocated, is a fault in the compiler and
// stops the program.
static void free_in(block *b, void *p);

void ard_free(void *p) {
  if (!p) return;
  block *b = unit_lookup((uintptr_t)p);
  if (!b) ard_panic_cstr("internal error: freed memory that was not allocated");
  free_in(b, p);
}

// free_in releases the object at p, in the block b that holds it.
static void free_in(block *b, void *p) {
  worker *w = tls_worker;
  if (b->kind == 1) {
    if (p != (void *)b->data) ard_panic_cstr("internal error: freed the middle of an object");
    pthread_mutex_lock(&heap_lock);
    for (size_t i = 0; i < all_count; i++) {
      if (all_blocks[i] == b) {
        all_blocks[i] = all_blocks[--all_count];
        break;
      }
    }
    unit_write_begin();
    for (size_t u = 0; u < b->span; u++) unit_remove((uintptr_t)b->data + u * BLOCK_SIZE);
    unit_write_end();
    pthread_mutex_unlock(&heap_lock);
    aligned_free(b->data);
    free(b->mark);
    free(b);
    count_object(w, -1);
    return;
  }
  size_t offset = (size_t)((uint8_t *)p - b->data);
  size_t index = offset / b->obj_size;
  if (offset % b->obj_size != 0) ard_panic_cstr("internal error: freed the middle of an object");
  if (!atomic_exchange(&b->alloc[index], 0)) ard_panic_cstr("internal error: freed an object twice");
  count_object(w, -1);
#ifdef ARD_POISON_FREED
  // Debug builds overwrite freed memory, so a read of it gives values that
  // are plainly wrong instead of the ones that happened to be left there.
  memset(p, 0xDD, b->obj_size);
#endif
  void **slot = p;
  worker *owner = atomic_load_explicit(&b->owner, memory_order_relaxed);
  if (owner == w) {
    b->live--;
    *slot = b->free_list;
    b->free_list = slot;
    // A full block is one allocation had stopped looking at.
    if (!b->listed) list_block(w, b);
    return;
  }
  // The block is another worker's to allocate from. The slot is left where
  // its owner will find it, and the owner is told the block has room.
  void *head = atomic_load_explicit(&b->remote, memory_order_relaxed);
  do {
    *slot = head;
  } while (!atomic_compare_exchange_weak(&b->remote, &head, slot));
  if (!owner || atomic_exchange(&b->revive_pending, 1)) return;
  block *first = atomic_load_explicit(&owner->revive, memory_order_relaxed);
  do {
    b->revive_next = first;
  } while (!atomic_compare_exchange_weak(&owner->revive, &first, b));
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
  block *b = unit_probe(word & ~(uintptr_t)BLOCK_MASK);
  if (!b) return;
  if (b->kind == 1) {
    if (b->mark[0]) return;
    b->mark[0] = 1;
    if (!b->leaf) mark_push(b->data, b->obj_size);
    return;
  }
  size_t index = (size_t)(word - (uintptr_t)b->data) / b->obj_size;
  if (index >= b->num_objs || !atomic_load_explicit(&b->alloc[index], memory_order_relaxed) || b->mark[index]) return;
  b->mark[index] = 1;
  if (!b->leaf) mark_push(b->data + index * b->obj_size, b->obj_size);
}

// Scanning reads stack words the compiler never initialized; that is the
// point, so sanitizers must leave it alone.
#if defined(__clang__) || defined(__GNUC__)
__attribute__((no_sanitize("address")))
#endif
static void mark_range(void *start, size_t size) {
  uintptr_t p = ((uintptr_t)start + sizeof(void *) - 1) & ~(uintptr_t)(sizeof(void *) - 1);
  uintptr_t end = (uintptr_t)start + size;
  for (; p + sizeof(void *) <= end; p += sizeof(void *)) mark_word(*(uintptr_t *)p);
}

// mark_between marks from a stretch of a stack, or of registers saved on
// one. A word there is looked at wherever it starts, not only where a
// pointer would be aligned. An optimizing compiler keeps the parts of a
// structure where it likes, and what follows a field of one byte, as a
// list follows the flag of a result, it keeps as bytes that begin after
// that field: the pointer among them then lies at an odd address, and is
// the only one there is to what it points at.
#if defined(__clang__) || defined(__GNUC__)
__attribute__((no_sanitize("address")))
#endif
static void mark_between(void *low, void *high) {
  uint8_t *p = low, *end = high;
  for (; p + sizeof(uintptr_t) <= end; p++) {
    uintptr_t word;
    memcpy(&word, p, sizeof word);
    mark_word(word);
  }
}

static void mark_drain(void) {
  while (mark_top) {
    size_t size = (size_t)mark_stack[--mark_top];
    void *start = mark_stack[--mark_top];
    mark_range(start, size);
  }
}

// sweep frees what was not marked. Every small block that is left with room
// goes to the pool, and no worker owns a block afterwards: the world is
// stopped, so the workers' lists can be taken from them.
static void sweep(void) {
  size_t live = 0, kept = 0;
  int64_t freed = 0;
  memset(pool, 0, sizeof pool);
  for (int i = 0; i < nworkers; i++) {
    memset(workers[i].classes, 0, sizeof workers[i].classes);
    atomic_store(&workers[i].revive, NULL);
  }
  unit_write_begin();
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
      if (gc_stress) memset(b->data, 0xDD, b->span * BLOCK_SIZE);
      aligned_free(b->data);
      free(b->mark);
      free(b);
      freed++;
      continue;
    }
    b->free_list = NULL;
    b->live = 0;
    b->listed = 0;
    atomic_store(&b->owner, NULL);
    atomic_store(&b->remote, NULL);
    atomic_store(&b->revive_pending, 0);
    for (size_t s = b->num_objs; s-- > 0;) {
      uint8_t allocated = atomic_load_explicit(&b->alloc[s], memory_order_relaxed);
      if (allocated && b->mark[s]) {
        b->mark[s] = 0;
        b->live++;
        continue;
      }
      if (allocated) freed++;
      atomic_store_explicit(&b->alloc[s], 0, memory_order_relaxed);
      void **slot = (void **)(b->data + s * b->obj_size);
      if (allocated && gc_stress) memset(slot, 0xDD, b->obj_size);
      *slot = b->free_list;
      b->free_list = slot;
    }
    if (b->live == 0) {
      unit_remove((uintptr_t)b->data);
      aligned_free(b->data);
      free(b->mark);
      free(b->alloc);
      free(b);
      continue;
    }
    live += b->live * b->obj_size;
    if (b->free_list) {
      int cls = size_class(b->obj_size);
      b->next = pool[b->leaf][cls];
      b->listed = 1;
      pool[b->leaf][cls] = b;
    }
    all_blocks[kept++] = b;
  }
  unit_write_end();
  all_count = kept;
  live_bytes = live;
  count_object(self(), -freed);
}

// ---------------------------------------------------------------------------
// Stopping the world
//
// The collector reads every stack and every object, so nothing else may run
// while it does. It raises ard_poll and waits until every other worker is
// safe. A worker is safe while it is in its scheduler, which touches no
// object, and while it waits at a safepoint. A running fiber reaches a
// safepoint when it allocates and at the end of every pass of a loop, where
// generated code reads ard_poll; that read is all a loop pays when no
// collection is wanted.
//
// A worker becomes unsafe again by clearing its flag and then reading
// ard_poll; the collector raises ard_poll and then reads the flag. Whichever
// order the two run in, one of them sees the other.
// ---------------------------------------------------------------------------

static pthread_mutex_t gc_lock = PTHREAD_MUTEX_INITIALIZER;

// spill_registers puts the registers a pointer may live in into a buffer on
// the caller's frame, where the collector looks. It is _setjmp because
// setjmp also saves the signal mask on some systems, which costs two calls
// into the system each time. Windows has no mask to save, and its _setjmp
// wants to be told where the frame is.
#ifdef _WIN32
#define spill_registers(buffer) ((void)setjmp(buffer))
#else
#define spill_registers(buffer) ((void)_setjmp(buffer))
#endif

// leave_safe returns once no collection is running, with the worker marked
// as running.
static void leave_safe(worker *w) {
  for (;;) {
    atomic_store(&w->safe, 0);
    if (!(atomic_load(&ard_poll) & POLL_COLLECT)) return;
    atomic_store(&w->safe, 1);
    // The collector holds the lock for as long as it runs.
    pthread_mutex_lock(&gc_lock);
    pthread_mutex_unlock(&gc_lock);
  }
}

__attribute__((noinline)) static void wait_at_safepoint(void) {
  worker *w = self();
  volatile uintptr_t marker = 0;
  w->safe_sp = (void *)&marker;
  atomic_store(&w->safe, 1);
  pthread_mutex_lock(&gc_lock);
  pthread_mutex_unlock(&gc_lock);
  leave_safe(w);
}

// spill_and_wait puts the registers a pointer may live in onto the stack,
// where the collector looks, before the fiber waits.
__attribute__((noinline)) static void spill_and_wait(void) {
  jmp_buf registers;
  spill_registers(registers);
  __builtin_unwind_init();
  wait_at_safepoint();
  // Keeps the buffer alive across the call, and the call from becoming a
  // jump that would discard this frame.
  __asm__ volatile("" : : "r"(&registers) : "memory");
}

void ard_safepoint_collect(void) {
  if (atomic_load(&ard_poll) & POLL_COLLECT) spill_and_wait();
}

static void give_way(void);

void ard_safepoint(void) {
  int poll = atomic_load(&ard_poll);
  if (poll & POLL_COLLECT) spill_and_wait();
  if (poll & POLL_GIVE_WAY) give_way();
}

// mark_stacks marks from every fiber's stack but the collector's own. A
// fiber that is switched out holds everything, saved registers included,
// between its saved stack pointer and the top of its stack. One that was
// running when its worker stopped holds it above the point where it waits.
static void mark_stacks(worker *collector) {
  for (int i = 0; i < nworkers; i++) {
    worker *w = &workers[i];
    fiber *f = w->current;
    if (!f) continue;
    f->running = 1;
    mark_word((uintptr_t)f->env);
    if (w != collector) mark_between(w->safe_sp, f->stack_base);
  }
  for (int i = 0; i < nworkers; i++) {
    for (fiber *f = workers[i].fibers; f; f = f->all_next) {
      // A finished fiber has given its stack back and has no more use for
      // what it ran.
      if (f->finished) continue;
      mark_word((uintptr_t)f->env);
      // One that has yet to run has no stack.
      if (!f->running && f->saved_sp) mark_between(f->saved_sp, f->stack_base);
    }
  }
  for (int i = 0; i < nworkers; i++) {
    if (workers[i].current) workers[i].current->running = 0;
  }
}

static void mark_handles(void);

__attribute__((noinline))
#if defined(__clang__) || defined(__GNUC__)
__attribute__((no_sanitize("address")))
#endif
static void collect(worker *w) {
  // setjmp spills callee-saved registers into a buffer on this frame so the
  // stack scan sees pointers that live only in registers.
  jmp_buf registers;
  spill_registers(registers);
  __builtin_unwind_init();
  volatile uintptr_t marker = 0;
  mark_between((void *)&marker, w->current->stack_base);
  mark_between(&registers, (uint8_t *)&registers + sizeof registers);
  for (size_t i = 0; i < roots_count; i++) mark_range(roots[i].start, roots[i].size);
  mark_handles();
  mark_stacks(w);
  mark_drain();
  sweep();
  gc_cycles++;
  atomic_store(&bytes_since_gc, 0);
  atomic_store(&gc_threshold, live_bytes < GC_MIN_THRESHOLD ? GC_MIN_THRESHOLD : live_bytes);
}

void ard_gc_collect(void) {
  worker *w = self();
  if (pthread_mutex_trylock(&gc_lock) != 0) {
    // Another worker is collecting. This one waits for it like any other,
    // and has no need to collect again straight after.
    spill_and_wait();
    return;
  }
  atomic_fetch_or(&ard_poll, POLL_COLLECT);
  for (int i = 0; i < nworkers; i++) {
    worker *other = &workers[i];
    if (other == w) continue;
    for (int spins = 0; !atomic_load(&other->safe); spins++) {
      if (spins < 1024) cpu_relax();
      else sched_yield();
    }
  }
  collect(w);
  atomic_fetch_and(&ard_poll, ~POLL_COLLECT);
  pthread_mutex_unlock(&gc_lock);
}

int64_t ard_gc_live_bytes(void) { return (int64_t)live_bytes; }
int64_t ard_gc_cycles(void) { return gc_cycles; }

static void workers_init(void *base);
static void wait_for_quiet(void);
static void sched_report(void);

#ifdef ARD_COUNT_STRINGS
// A build for measuring counts the strings a program copies and frees, and
// with ARD_GC_TRACE set reports them as it exits: a test of what the
// compiler copies counts the copies, and not the time they take.
static _Atomic int64_t strings_copied, strings_copied_bytes, strings_freed, strings_freed_bytes;
#define COUNT_STRING(counter) atomic_fetch_add_explicit(&(counter), 1, memory_order_relaxed)
#else
#define COUNT_STRING(counter) ((void)0)
#endif

// With ARD_GC_TRACE set in the environment, a program reports how many
// collections it ran when it exits.
static void gc_report(void) {
  // A fiber that was still finishing when the program ended has not freed
  // everything yet, so it is given a moment first.
  wait_for_quiet();
  int64_t objects = 0;
  for (int i = 0; i < nworkers; i++) objects += atomic_load(&workers[i].objects);
  fprintf(stderr, "ard: %lld collections, %lld objects live\n", (long long)gc_cycles, (long long)objects);
#ifdef ARD_COUNT_STRINGS
  fprintf(stderr, "ard: %lld strings copied (%lld with bytes), %lld freed (%lld with bytes)\n",
          (long long)strings_copied, (long long)strings_copied_bytes, (long long)strings_freed,
          (long long)strings_freed_bytes);
#endif
}

static _Atomic int virtual_time;
static int virtual_always;

void ard_rt_init(void *base) {
#ifdef _WIN32
  win_streams();
  // Asked for here and not with the first socket, because a name is
  // looked up before any socket is made.
  win_sockets_start();
#endif
  virtual_always = getenv("ARD_VIRTUAL_TIME") != NULL;
  atomic_store(&virtual_time, virtual_always);
  workers_init(base);
  if (getenv("ARD_GC_TRACE")) atexit(gc_report);
  if (getenv("ARD_SCHED_TRACE")) atexit(sched_report);
  const char *stress = getenv("ARD_GC_STRESS");
  if (stress) gc_stress = atol(stress);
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
// Conversions between number types
//
// A checked conversion asks first whether the value fits. Range bounds are
// exact powers of two, so a float is compared with them and converted only
// once it is known to be in range: C leaves the rest undefined.
// ---------------------------------------------------------------------------

uint8_t ard_int_fits(int64_t v, int64_t bits, uint8_t is_signed) {
  if (!is_signed) return v >= 0 && (bits >= 63 || v <= (INT64_C(1) << bits) - 1);
  if (bits >= 64) return 1;
  int64_t limit = INT64_C(1) << (bits - 1);
  return v >= -limit && v < limit;
}

uint8_t ard_uint_fits(uint64_t v, int64_t bits, uint8_t is_signed) {
  if (is_signed) bits--;
  return bits >= 64 || v <= (UINT64_C(1) << bits) - 1;
}

uint8_t ard_float_fits(double v, int64_t bits, uint8_t is_signed) {
  double limit = ldexp(1, (int)(is_signed ? bits - 1 : bits));
  return v >= (is_signed ? -limit : 0) && v < limit && v == trunc(v);
}

// A finite value that is too large for a Float32 does not fit; one that is
// already infinite, or not a number, is kept as it is.
uint8_t ard_float_fits_f32(double v) { return !isinf((float)v) || isinf(v); }

// A rune is a Unicode scalar value: a code point that is not a surrogate.
uint8_t ard_int_is_rune(int64_t v) { return v >= 0 && v <= 0x10FFFF && (v < 0xD800 || v > 0xDFFF); }
uint8_t ard_uint_is_rune(uint64_t v) { return v <= 0x10FFFF && ard_int_is_rune((int64_t)v); }
uint8_t ard_float_is_rune(double v) {
  return v >= 0 && v <= 0x10FFFF && v == trunc(v) && ard_int_is_rune((int64_t)v);
}

// A forced conversion of a float to an integer stops at the ends of the
// integer's range, and gives 0 for a value that is not a number.
int64_t ard_float_to_int(double v, int64_t bits) {
  double limit = ldexp(1, (int)bits - 1);
  if (isnan(v)) return 0;
  if (v <= -limit) return bits >= 64 ? INT64_MIN : -(INT64_C(1) << (bits - 1));
  if (v >= limit) return bits >= 64 ? INT64_MAX : (INT64_C(1) << (bits - 1)) - 1;
  return (int64_t)v;
}

uint64_t ard_float_to_uint(double v, int64_t bits) {
  if (isnan(v) || v <= 0) return 0;
  if (v >= ldexp(1, (int)bits)) return bits >= 64 ? UINT64_MAX : (UINT64_C(1) << bits) - 1;
  return (uint64_t)v;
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

ard_str ard_str_dup(ard_str s) {
  COUNT_STRING(strings_copied);
  if (s.len == 0) return s;
  COUNT_STRING(strings_copied_bytes);
  return str_new(s.ptr, s.len);
}

void ard_str_free(ard_str s) {
  COUNT_STRING(strings_freed);
  // An empty string never has bytes from the allocator: str_new and every
  // other maker of a string give back the literal "" for one. Most of the
  // strings a program drops are empty, and this spares each the lookup.
  if (s.len == 0) return;
  COUNT_STRING(strings_freed_bytes);
  // Only bytes from the allocator are freed: a literal's are in the program.
  block *b = s.ptr ? unit_lookup((uintptr_t)s.ptr) : NULL;
  if (b) free_in(b, (void *)s.ptr);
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

// short_float writes v with the fewest digits that read back as the same
// value. For a Float32 that is the fewest that read back as the same
// Float32, which is fewer than its value as a Float64 needs.
static ard_str short_float(double v, int single) {
  char buf[64];
  if (isnan(v)) return str_cstr("NaN");
  if (isinf(v)) return str_cstr(v < 0 ? "-Inf" : "+Inf");
  char digits[32];
  int count = 0, exponent = 0, negative = signbit(v) != 0;
  double a = fabs(v);
  if (!single && a >= 1e-4 && a < 1e15) {
    // Most numbers a program writes are a few decimal digits. For one of
    // those there is a power of ten that makes it a whole number below
    // 2^50, and both that product and the division back are exact enough
    // to say so without converting to text: the product is within a
    // quarter of the whole number, and a whole number below 2^53 over a
    // power of ten up to 10^22 divides to the nearest float, which is what
    // reading the digits gives. The least such power gives the fewest
    // digits.
    static const double tens[] = {1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10,
                                  1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19};
    for (int k = 0; k < 20; k++) {
      double scaled = a * tens[k];
      if (scaled >= 1125899906842624.0) break;
      int64_t whole = llround(scaled);
      if ((double)whole / tens[k] != a) continue;
      char text[24];
      int length = snprintf(text, sizeof text, "%lld", (long long)whole);
      exponent = length - 1 - k;
      while (length > 1 && text[length - 1] == '0') length--;
      memcpy(digits, text, (size_t)length);
      count = length;
      break;
    }
  }
  if (count == 0) {
    // If some number of digits reads back the same, so does every greater
    // number, so the fewest is found by halving: five tries, not seventeen.
    int low = 1, precision = single ? 9 : 17;
    while (low < precision) {
      int mid = (low + precision) / 2;
      snprintf(buf, sizeof buf, "%.*e", mid - 1, v);
      if (single ? strtof(buf, NULL) == (float)v : strtod(buf, NULL) == v) precision = mid;
      else low = mid + 1;
    }
    snprintf(buf, sizeof buf, "%.*e", precision - 1, v);
    char *e = strchr(buf, 'e');
    exponent = atoi(e + 1);
    if (exponent < -4 || exponent >= 21) {
      // Go spells the exponent with at least two digits, as C does.
      return str_cstr(buf);
    }
    for (char *c = buf; c < e; c++)
      if (*c >= '0' && *c <= '9') digits[count++] = *c;
  }
  // Written out from the digits found, so that a large number ends in
  // zeros, as Go writes it, and not in the digits of the nearest float.
  char out[64];
  int at = 0;
  if (negative) out[at++] = '-';
  if (exponent < 0) {
    out[at++] = '0';
    out[at++] = '.';
    for (int i = -1; i > exponent; i--) out[at++] = '0';
    for (int i = 0; i < count; i++) out[at++] = digits[i];
  } else {
    for (int i = 0; i <= exponent; i++) out[at++] = i < count ? digits[i] : '0';
    if (count > exponent + 1) {
      out[at++] = '.';
      for (int i = exponent + 1; i < count; i++) out[at++] = digits[i];
    }
  }
  out[at] = 0;
  return str_cstr(out);
}

ard_str ard_str_from_float_short(double v) { return short_float(v, 0); }
ard_str ard_str_from_float32_short(double v) { return short_float(v, 1); }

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

// space_start and space_end are how many bytes of white space a string
// begins and ends with.
static int64_t space_start(ard_str s) {
  int64_t start = 0;
  while (start < s.len) {
    int width;
    int32_t r = utf8_decode(s.ptr + start, s.len - start, &width);
    if (!is_space_rune(r)) break;
    start += width;
  }
  return start;
}

static int64_t space_end(ard_str s, int64_t start) {
  int64_t end = s.len;
  while (end > start) {
    int64_t at = end - 1;
    while (at > start && (s.ptr[at] & 0xC0) == 0x80 && end - at < 4) at--;
    int width;
    int32_t r = utf8_decode(s.ptr + at, end - at, &width);
    if (at + width != end || !is_space_rune(r)) break;
    end = at;
  }
  return end;
}

ard_str ard_str_trim_start(ard_str s) {
  int64_t start = space_start(s);
  return own_bytes((ard_str){s.ptr + start, s.len - start});
}

ard_str ard_str_trim_end(ard_str s) { return own_bytes((ard_str){s.ptr, space_end(s, 0)}); }

ard_str ard_str_trim_prefix(ard_str s, ard_str prefix) {
  if (!ard_str_starts_with(s, prefix)) return own_bytes(s);
  return own_bytes((ard_str){s.ptr + prefix.len, s.len - prefix.len});
}

ard_str ard_str_trim_suffix(ard_str s, ard_str suffix) {
  if (!ard_str_ends_with(s, suffix)) return own_bytes(s);
  return own_bytes((ard_str){s.ptr, s.len - suffix.len});
}

// Where a string is first found in another, counted in bytes, or -1.
int64_t ard_str_index_of(ard_str s, ard_str sub) { return str_index(s, sub, 0); }

// Where a string is last found in another, counted in bytes, or -1.
int64_t ard_str_last_index_of(ard_str s, ard_str sub) {
  for (int64_t i = s.len - sub.len; i >= 0; i--)
    if (sub.len == 0 || memcmp(s.ptr + i, sub.ptr, (size_t)sub.len) == 0) return i;
  return -1;
}

ard_str ard_str_repeat(ard_str s, int64_t count) {
  if (count < 0) ard_panic_cstr("a string cannot be repeated a negative number of times");
  if (count == 0 || s.len == 0) return (ard_str){(const uint8_t *)"", 0};
  if (s.len > INT64_MAX / count) ard_panic_cstr("a string repeated that many times is too long");
  int64_t len = s.len * count;
  uint8_t *out = alloc_bytes((size_t)len + 1);
  for (int64_t i = 0; i < count; i++) memcpy(out + i * s.len, s.ptr, (size_t)s.len);
  out[len] = 0;
  return (ard_str){out, len};
}

// ard_str_split cuts a string at each place a separator is found, keeping
// the pieces that are empty. With an empty separator the pieces are the
// string's characters. Each piece has bytes of its own in a program that
// frees its values, and shares the string's otherwise.
ard_list ard_str_split(ard_str s, ard_str sep) {
  int64_t count = 0;
  if (sep.len == 0) {
    for (int64_t pos = 0; pos < s.len; count++) {
      int width;
      utf8_decode(s.ptr + pos, s.len - pos, &width);
      pos += width;
    }
    ard_list out = ard_list_make(count, count, sizeof(ard_str), 0);
    ard_str *pieces = out.ptr;
    int64_t pos = 0;
    for (int64_t i = 0; i < count; i++) {
      int width;
      utf8_decode(s.ptr + pos, s.len - pos, &width);
      pieces[i] = own_bytes((ard_str){s.ptr + pos, width});
      pos += width;
    }
    return out;
  }
  count = 1;
  for (int64_t at = str_index(s, sep, 0); at >= 0; at = str_index(s, sep, at + sep.len)) count++;
  ard_list out = ard_list_make(count, count, sizeof(ard_str), 0);
  ard_str *pieces = out.ptr;
  int64_t from = 0;
  for (int64_t i = 0; i < count; i++) {
    int64_t at = i + 1 < count ? str_index(s, sep, from) : s.len;
    pieces[i] = own_bytes((ard_str){s.ptr + from, at - from});
    from = at + sep.len;
  }
  return out;
}

// ard_str_join is the strings of a list with a separator between each and
// the next.
ard_str ard_str_join(ard_list parts, ard_str sep) {
  const ard_str *items = parts.ptr;
  int64_t len = 0;
  for (int64_t i = 0; i < parts.len; i++) len += items[i].len + (i > 0 ? sep.len : 0);
  if (len == 0) return (ard_str){(const uint8_t *)"", 0};
  uint8_t *out = alloc_bytes((size_t)len + 1), *w = out;
  for (int64_t i = 0; i < parts.len; i++) {
    if (i > 0 && sep.len > 0) {
      memcpy(w, sep.ptr, (size_t)sep.len);
      w += sep.len;
    }
    if (items[i].len > 0) memcpy(w, items[i].ptr, (size_t)items[i].len);
    w += items[i].len;
  }
  out[len] = 0;
  return (ard_str){out, len};
}

// to_case maps a rune to its upper (0) or lower (1) case, by the table Go
// uses, so that a string changes case the same way on every target.
static int32_t to_case(int which, int32_t r) {
  if (r < 0x80) {
    if (which == 0 && r >= 'a' && r <= 'z') return r - 32;
    if (which == 1 && r >= 'A' && r <= 'Z') return r + 32;
    return r;
  }
  size_t lo = 0, hi = sizeof case_ranges / sizeof case_ranges[0];
  while (lo < hi) {
    size_t m = (lo + hi) / 2;
    const case_range *range = &case_ranges[m];
    if (range->lo <= r && r <= range->hi) {
      int32_t delta = which == 0 ? range->upper : range->lower;
      // A range of pairs runs upper, lower, upper, lower from an upper.
      if (delta == CASE_PAIRS) return range->lo + (((r - range->lo) & ~1) | which);
      return r + delta;
    }
    if (r < range->lo) hi = m;
    else lo = m + 1;
  }
  return r;
}

static ard_str str_to_case(ard_str s, int which) {
  if (s.len == 0) return (ard_str){(const uint8_t *)"", 0};
  // A rune and its other case can differ in width, by a byte or two.
  uint8_t *out = alloc_bytes((size_t)s.len * 3 + 1);
  int64_t len = 0;
  for (int64_t pos = 0; pos < s.len;) {
    int width;
    int32_t r = utf8_decode(s.ptr + pos, s.len - pos, &width);
    int32_t mapped = to_case(which, r);
    if (mapped == r) {
      // Copied as it is, so that bytes that are not UTF-8 stay what they were.
      memcpy(out + len, s.ptr + pos, (size_t)width);
      len += width;
    } else {
      len += utf8_encode(mapped, out + len);
    }
    pos += width;
  }
  out[len] = 0;
  return (ard_str){out, len};
}

ard_str ard_str_to_lower(ard_str s) { return str_to_case(s, 1); }
ard_str ard_str_to_upper(ard_str s) { return str_to_case(s, 0); }

// ard_str_pad makes a string at least `width` characters long by putting
// `fill` before it, or after it. The fill is repeated, and cut short where
// it would go past the width.
ard_str ard_str_pad(ard_str s, int64_t width, ard_str fill, uint8_t after) {
  int64_t have = 0;
  for (int64_t pos = 0; pos < s.len; have++) {
    int w;
    utf8_decode(s.ptr + pos, s.len - pos, &w);
    pos += w;
  }
  int64_t missing = width - have;
  if (missing <= 0 || fill.len == 0) return own_bytes(s);
  // How many bytes the missing characters take, going round the fill.
  int64_t extra = 0, pos = 0;
  for (int64_t i = 0; i < missing; i++) {
    int w;
    utf8_decode(fill.ptr + pos, fill.len - pos, &w);
    extra += w;
    pos += w;
    if (pos >= fill.len) pos = 0;
  }
  int64_t len = s.len + extra;
  uint8_t *out = alloc_bytes((size_t)len + 1), *w = out;
  if (after) {
    memcpy(w, s.ptr, (size_t)s.len);
    w += s.len;
  }
  pos = 0;
  for (int64_t i = 0; i < missing; i++) {
    int width_of;
    utf8_decode(fill.ptr + pos, fill.len - pos, &width_of);
    memcpy(w, fill.ptr + pos, (size_t)width_of);
    w += width_of;
    pos += width_of;
    if (pos >= fill.len) pos = 0;
  }
  if (!after) memcpy(w, s.ptr, (size_t)s.len);
  out[len] = 0;
  return (ard_str){out, len};
}

// ard_num_parse_int reads an integer written in a base from 2 to 36 into
// *out, and reports whether the text was one that fits in `bits` bits. A
// signed number may begin with a sign. Nothing else may surround the digits.
uint8_t ard_num_parse_int(ard_str s, int64_t base, int64_t bits, uint8_t is_signed, int64_t *out) {
  if (base < 2 || base > 36 || s.len == 0) return 0;
  int64_t pos = 0;
  int negative = 0;
  if (is_signed && (s.ptr[0] == '-' || s.ptr[0] == '+')) {
    negative = s.ptr[0] == '-';
    pos = 1;
  }
  if (pos == s.len) return 0;
  uint64_t value = 0;
  for (; pos < s.len; pos++) {
    uint8_t c = s.ptr[pos];
    int digit;
    if (c >= '0' && c <= '9') digit = c - '0';
    else if (c >= 'a' && c <= 'z') digit = c - 'a' + 10;
    else if (c >= 'A' && c <= 'Z') digit = c - 'A' + 10;
    else return 0;
    if (digit >= base) return 0;
    if (value > (UINT64_MAX - (uint64_t)digit) / (uint64_t)base) return 0;
    value = value * (uint64_t)base + (uint64_t)digit;
  }
  if (!is_signed) {
    if (bits < 64 && value >> bits) return 0;
    *out = (int64_t)value;
    return 1;
  }
  // The smallest value has no positive of its own, so it is one further
  // from zero than the largest.
  uint64_t most = ((uint64_t)1 << (bits - 1)) - (negative ? 0 : 1);
  if (value > most) return 0;
  *out = negative ? (int64_t)(0 - value) : (int64_t)value;
  return 1;
}

// ard_num_parse_float reads a number written in decimal, with or without
// an exponent, into *out, and reports whether the text was one that the
// type can hold.
uint8_t ard_num_parse_float(ard_str s, uint8_t single, double *out) {
  if (s.len == 0 || s.len > 4096) return 0;
  // What the C library would also read, and the other targets do not: a
  // number after white space, one in hexadecimal, and a NaN with a note.
  for (int64_t i = 0; i < s.len; i++) {
    uint8_t c = s.ptr[i];
    if (c == 0 || c == '_' || c == 'x' || c == 'X' || c == 'p' || c == 'P' || c == '(') return 0;
    if (c == ' ' || (c >= '\t' && c <= '\r')) return 0;
  }
  char buf[4097];
  memcpy(buf, s.ptr, (size_t)s.len);
  buf[s.len] = 0;
  char *end;
  double value = strtod(buf, &end);
  if (end != buf + s.len) return 0;
  uint8_t first = (uint8_t)buf[buf[0] == '+' || buf[0] == '-'];
  int named = first == 'i' || first == 'I' || first == 'n' || first == 'N';
  if (single) value = (double)(float)value;
  // Infinity that was not asked for by name is a number too large.
  if (isinf(value) && !named) return 0;
  *out = value;
  return 1;
}

// ard_num_format_int writes an integer in a base from 2 to 36.
ard_str ard_num_format_int(int64_t value, int64_t base, uint8_t is_signed) {
  if (base < 2 || base > 36) ard_panic_cstr("a number is written in a base from 2 to 36");
  char buf[66];
  int at = sizeof buf;
  int negative = is_signed && value < 0;
  uint64_t rest = negative ? 0 - (uint64_t)value : (uint64_t)value;
  do {
    int digit = (int)(rest % (uint64_t)base);
    buf[--at] = (char)(digit < 10 ? '0' + digit : 'a' + digit - 10);
    rest /= (uint64_t)base;
  } while (rest);
  if (negative) buf[--at] = '-';
  return str_new(buf + at, (int64_t)sizeof buf - at);
}

// ard_num_format_float writes a number with a set count of digits after
// the point.
ard_str ard_num_format_float(double value, int64_t digits) {
  if (digits < 0) ard_panic_cstr("a number cannot be written with fewer than no digits after the point");
  if (isnan(value)) return str_cstr("NaN");
  if (isinf(value)) return str_cstr(value < 0 ? "-Inf" : "+Inf");
  if (digits > 1000) digits = 1000;
  int len = snprintf(NULL, 0, "%.*f", (int)digits, value);
  uint8_t *out = alloc_bytes((size_t)len + 1);
  snprintf((char *)out, (size_t)len + 1, "%.*f", (int)digits, value);
  return (ard_str){out, len};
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

// ard_list_from makes a list of the items at `items`, which the program
// holds as data: a list written out with nothing but constants in it.
ard_list ard_list_from(const void *items, int64_t len, size_t elem_size, uint8_t leaf) {
  ard_list out = ard_list_make(len, len, elem_size, leaf);
  if (len > 0) memcpy(out.ptr, items, (size_t)len * elem_size);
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

// ard_list_grow makes room for one more element in a list that is full.
// Generated code stores the element itself once there is room.
void ard_list_grow(ard_list *list, size_t elem_size, uint8_t leaf) {
  void *replaced = list->ptr;
  list_grow(list, list->len + 1, elem_size, leaf);
  release(replaced);
}

// ard_list_make_cap makes a list of len zeroed elements with room for cap,
// refusing a capacity below the size as Go's make does.
ard_list ard_list_make_cap(int64_t len, int64_t cap, size_t elem_size, uint8_t leaf) {
  if (len < 0) ard_panic_cstr("list size must not be negative");
  if (cap < len) ard_panic_cstr("list capacity must not be less than its size");
  return ard_list_make(len, cap, elem_size, leaf);
}

// ard_list_truncate shortens a list to at most `to` items and keeps its
// storage. A size below zero is zero, and one at or past the end changes
// nothing. What the items past it referred to is no longer referred to from
// there.
void ard_list_truncate(ard_list *list, int64_t to, size_t elem_size, uint8_t leaf) {
  if (to < 0) to = 0;
  if (to >= list->len) return;
  if (!leaf) memset((uint8_t *)list->ptr + (size_t)to * elem_size, 0, (size_t)(list->len - to) * elem_size);
  list->len = to;
}

// ard_list_write adds the bytes of a string to a list of bytes.
void ard_list_write(ard_list *list, ard_str text) {
  if (text.len == 0) return;
  void *replaced = NULL;
  if (list->len + text.len > list->cap) {
    replaced = list->ptr;
    list_grow(list, list->len + text.len, 1, 1);
  }
  // Copied before the old storage goes, in case the text is in it.
  memcpy((uint8_t *)list->ptr + list->len, text.ptr, (size_t)text.len);
  list->len += text.len;
  if (replaced) release(replaced);
}

// ard_list_reserve makes room for at least count more items, and no more
// than that unless the list would have grown as far anyway.
void ard_list_reserve(ard_list *list, int64_t count, size_t elem_size, uint8_t leaf) {
  if (count <= 0 || list->len + count <= list->cap) return;
  void *replaced = list->ptr;
  int64_t cap = list->len + count;
  void *grown = alloc_elems((size_t)cap, elem_size, leaf);
  if (list->len) memcpy(grown, list->ptr, (size_t)list->len * elem_size);
  list->ptr = grown;
  list->cap = cap;
  release(replaced);
}

// ard_list_append adds the items of another list from start up to end,
// with both brought in to that list. The other list may be the list itself.
void ard_list_append(ard_list *list, ard_list items, int64_t start, int64_t end, size_t elem_size, uint8_t leaf) {
  if (start < 0) start = 0;
  if (end > items.len) end = items.len;
  if (start >= end) return;
  int64_t count = end - start;
  void *replaced = NULL;
  if (list->len + count > list->cap) {
    replaced = list->ptr;
    list_grow(list, list->len + count, elem_size, leaf);
  }
  // The items are copied before the old storage is let go of, since they
  // may lie in it. They never overlap the room they are copied to.
  memcpy((uint8_t *)list->ptr + (size_t)list->len * elem_size, (const uint8_t *)items.ptr + (size_t)start * elem_size,
         (size_t)count * elem_size);
  list->len += count;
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
#ifdef ARD_NO_COLLECTOR
  // Every element is back in the list, so the buffer holds nothing.
  ard_free(scratch);
#endif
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

// ard_map_set_all sets `count` entries from two arrays the program holds as
// data, for a map written out with nothing but constants in it.
void ard_map_set_all(void *map, const void *keys, const void *values, int64_t count) {
  ard_map *m = map;
  const uint8_t *key = keys, *value = values;
  for (int64_t i = 0; i < count; i++) {
    ard_map_set(map, key + (size_t)i * m->key_size, value + (size_t)i * m->value_size);
  }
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
// Fibers
//
// Every fiber has its own stack and runs until it blocks on a channel or
// returns. Fibers run in parallel: each worker thread runs the fibers in its
// own queue, and a worker with nothing to do takes fibers from another's.
// A fiber that has kept its thread for long is made to give way to the
// others: see "Giving way".
// ---------------------------------------------------------------------------

#define FIBER_STACK ((size_t)1 << 20)
// The stack of a worker's thread, where C runs, in a program that imports C.
#define C_THREAD_STACK ((size_t)8 << 20)
// How many workers a program that imports C may start beyond those it
// wants, for fibers that wait while every worker is in C.
#define C_SPARE_WORKERS 64
#define FIBER_GUARD ((size_t)1 << 16)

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

// fiber_frame lays out the saved registers of a context that has not run
// yet, so that the first switch to it returns into entry with an aligned
// stack.
static void *fiber_frame(void *stack_top, void (*entry)(void));

#if defined(__aarch64__) && defined(_WIN32)
// x19-x28, the frame pointer, the link register and d8-d15, as on every
// other system, and then the bounds of the stack, which Windows keeps for
// each thread where x18 points: see the switch for x86-64 below.
#define SWITCH_FRAME 192
__asm__(
    ".text\n"
    ".p2align 2\n"
    "ard_switch:\n"
    "  sub sp, sp, #192\n"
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
    "  ldr x9, [x18, #0x08]\n"
    "  ldr x10, [x18, #0x10]\n"
    "  stp x9, x10, [sp, #160]\n"
    "  ldr x9, [x18, #0x1478]\n"
    "  str x9, [sp, #176]\n"
    "  mov x9, sp\n"
    "  str x9, [x0]\n"
    "  mov sp, x1\n"
    "  ldp x9, x10, [sp, #160]\n"
    "  str x9, [x18, #0x08]\n"
    "  str x10, [x18, #0x10]\n"
    "  ldr x9, [sp, #176]\n"
    "  str x9, [x18, #0x1478]\n"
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
    "  add sp, sp, #192\n"
    "  ret\n"
    // Where a fiber starts: its entry is called from nowhere. Returned to
    // straight from the switch, the entry would find itself to be its own
    // caller, and the system, walking back up the stack of a fiber that
    // has failed to find who is to be told, would never reach the top: a
    // program whose fiber ran out of stack went on for good.
    ".p2align 2\n"
    "ard_fiber_enter:\n"
    "  mov x30, #0\n"
    "  br x19\n");

void ard_fiber_enter(void) __asm__("ard_fiber_enter");

static void *fiber_frame(void *stack_top, void (*entry)(void)) {
  // Below the note the stack keeps at its top.
  uintptr_t *frame = (uintptr_t *)((uint8_t *)stack_top - WIN_STACK_NOTE - SWITCH_FRAME);
  memset(frame, 0, SWITCH_FRAME);
  frame[0] = (uintptr_t)entry;            // x19
  frame[11] = (uintptr_t)ard_fiber_enter; // the link register
  // The stack is said to start where the entry finds it, below the note.
  // Wine takes the top to have been reached there, and nowhere else.
  frame[20] = (uintptr_t)stack_top - WIN_STACK_NOTE;
  frame[21] = (uintptr_t)win_stack_limit(stack_top);
  frame[22] = (uintptr_t)stack_top - FIBER_STACK - FIBER_GUARD;
  return frame;
}
#elif defined(__aarch64__)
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
#elif defined(__x86_64__) && defined(_WIN32)
// Windows passes the two arguments in rcx and rdx, and has a function keep
// rdi, rsi and xmm6 to xmm15 as well as what every other system has it
// keep.
//
// It also keeps, for each thread, the bounds of the stack the thread is
// on: the highest address, how far down the stack is usable, and where the
// room set aside for it starts. It reads them to make more of the stack
// usable when the page below what is usable is touched, and to walk back
// up the stack when a program fails. A fiber has a stack of its own and
// may be resumed by another thread, so the bounds are saved with the
// registers and put back with them.
__asm__(
    ".text\n"
    ".p2align 4\n"
    "ard_switch:\n"
    "  pushq %rbp\n"
    "  pushq %rbx\n"
    "  pushq %rdi\n"
    "  pushq %rsi\n"
    "  pushq %r12\n"
    "  pushq %r13\n"
    "  pushq %r14\n"
    "  pushq %r15\n"
    "  pushq %gs:0x08\n"
    "  pushq %gs:0x10\n"
    "  pushq %gs:0x1478\n"
    "  subq $160, %rsp\n"
    "  movups %xmm6, 0(%rsp)\n"
    "  movups %xmm7, 16(%rsp)\n"
    "  movups %xmm8, 32(%rsp)\n"
    "  movups %xmm9, 48(%rsp)\n"
    "  movups %xmm10, 64(%rsp)\n"
    "  movups %xmm11, 80(%rsp)\n"
    "  movups %xmm12, 96(%rsp)\n"
    "  movups %xmm13, 112(%rsp)\n"
    "  movups %xmm14, 128(%rsp)\n"
    "  movups %xmm15, 144(%rsp)\n"
    "  movq %rsp, (%rcx)\n"
    "  movq %rdx, %rsp\n"
    "  movups 0(%rsp), %xmm6\n"
    "  movups 16(%rsp), %xmm7\n"
    "  movups 32(%rsp), %xmm8\n"
    "  movups 48(%rsp), %xmm9\n"
    "  movups 64(%rsp), %xmm10\n"
    "  movups 80(%rsp), %xmm11\n"
    "  movups 96(%rsp), %xmm12\n"
    "  movups 112(%rsp), %xmm13\n"
    "  movups 128(%rsp), %xmm14\n"
    "  movups 144(%rsp), %xmm15\n"
    "  addq $160, %rsp\n"
    "  popq %gs:0x1478\n"
    "  popq %gs:0x10\n"
    "  popq %gs:0x08\n"
    "  popq %r15\n"
    "  popq %r14\n"
    "  popq %r13\n"
    "  popq %r12\n"
    "  popq %rsi\n"
    "  popq %rdi\n"
    "  popq %rbx\n"
    "  popq %rbp\n"
    "  retq\n");

static void *fiber_frame(void *stack_top, void (*entry)(void)) {
  // From the lowest address: ten registers of 16 bytes, the three bounds
  // of the stack, eight registers, the address ard_switch returns to, a
  // null return address for entry, and the room a function is owed by its
  // caller for its first four arguments. Above it is the note the stack
  // keeps at its top.
  uintptr_t *frame = (uintptr_t *)((uint8_t *)stack_top - WIN_STACK_NOTE) - 37;
  memset(frame, 0, 37 * sizeof *frame);
  frame[20] = (uintptr_t)stack_top - FIBER_STACK - FIBER_GUARD;
  frame[21] = (uintptr_t)win_stack_limit(stack_top);
  frame[22] = (uintptr_t)stack_top;
  frame[31] = (uintptr_t)entry;
  return frame;
}
#else
#error "the Ard native runtime has no fiber switch for this architecture"
#endif

// ard_call_on calls fn(arg) on the stack whose top is sp, and stores in
// *saved how far down the calling stack is in use meanwhile. A fiber's call
// into C runs on its thread's own stack through it, and a callback from
// that C runs on the fiber's stack again (ADR 0137). Windows keeps the
// bounds of the stack a thread is on, and there C runs on the fiber's
// stack, as it did before.
#if !defined(_WIN32) && (defined(__aarch64__) || defined(__x86_64__))
#define ARD_C_STACK 1
void ard_call_on(void (*fn)(void *), void *arg, void *sp, void **saved) __asm__("ard_call_on");
#if defined(__aarch64__)
__asm__(
    ".text\n"
    ".p2align 2\n"
    "ard_call_on:\n"
    "  .cfi_startproc\n"
    "  stp x29, x30, [sp, #-16]!\n"
    "  .cfi_def_cfa_offset 16\n"
    "  .cfi_offset x30, -8\n"
    "  .cfi_offset x29, -16\n"
    "  mov x29, sp\n"
    "  .cfi_def_cfa x29, 16\n"
    "  mov x9, sp\n"
    "  str x9, [x3]\n"
    "  and x2, x2, #-16\n"
    "  mov sp, x2\n"
    "  mov x9, x0\n"
    "  mov x0, x1\n"
    "  blr x9\n"
    "  mov sp, x29\n"
    "  ldp x29, x30, [sp], #16\n"
    "  ret\n"
    "  .cfi_endproc\n");
#else
__asm__(
    ".text\n"
    ".p2align 4\n"
    "ard_call_on:\n"
    "  .cfi_startproc\n"
    "  pushq %rbp\n"
    "  .cfi_def_cfa_offset 16\n"
    "  .cfi_offset %rbp, -16\n"
    "  movq %rsp, %rbp\n"
    "  .cfi_def_cfa_register %rbp\n"
    "  movq %rsp, (%rcx)\n"
    "  andq $-16, %rdx\n"
    "  movq %rdx, %rsp\n"
    "  movq %rdi, %rax\n"
    "  movq %rsi, %rdi\n"
    "  callq *%rax\n"
    "  movq %rbp, %rsp\n"
    "  popq %rbp\n"
    "  .cfi_def_cfa %rsp, 8\n"
    "  retq\n"
    "  .cfi_endproc\n");
#endif
#endif

static fiber main_fiber;
static _Atomic int threads_started;
// The workers the main fiber has run on, as bits, for ARD_SCHED_TRACE.
static _Atomic uint64_t main_threads = 1;
// The number of workers whose threads exist, and how many of those are
// asleep with nothing to run.
static _Atomic int nstarted = 1, nidle, nspinning;
static pthread_mutex_t sched_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t sched_wake = PTHREAD_COND_INITIALIZER;
// The number of fibers waiting for a time to come. They are in no queue, but
// they will be, so a program that has any is not deadlocked.
static _Atomic int64_t sleeping;

// A program that imports C holds its main fiber on the process's first
// thread, worker 0, which runs nothing else, for the libraries that answer
// only there (ADR 0137). A fiber may also be bound to the worker it is on
// for a while: one that waits in a callback from C, whose C is on that
// worker's thread. A bound fiber made ready is handed to its worker, which
// waits for it, and never queued. Other programs bind nothing, and are
// scheduled as they were.
static int hold_main;
// c_exports is set when C may call the program at any time, from threads
// of its own, so a program that only waits may be waiting for C.
static int c_exports;
// Fibers bound now; bound fibers made ready and not yet resumed; workers
// held by a callback whose fiber waits; and whether worker 0 waits for the
// main fiber.
static _Atomic int nbound, nresume, nblocked, main_waiting;

void ard_rt_use_c(uint8_t exports) {
  hold_main = 1;
  c_exports = exports;
}

// waiting_workers counts the workers waiting for a fiber: idle, or held for
// one that is bound to them.
static int waiting_workers(void) {
  int n = atomic_load(&nidle);
  if (hold_main) n += atomic_load(&main_waiting) + atomic_load(&nblocked);
  return n;
}

// Virtual time, for testing a program that waits without waiting for it.
// A test asks for it with `testing::virtual_time()`, and has it until the
// test ends; ARD_VIRTUAL_TIME gives it to a whole program. While it is on,
// the clock is the real one plus `time_skew`,
// and when the whole program is waiting and only a timer could wake any of
// it, the skew grows by the time left until that timer: the wait is over at
// once, and the program sees the time it asked for go by.
//
// The program is waiting when no worker has a fiber to run, none is queued,
// and no call that was moved off the workers is still being made. `activity`
// counts fibers made ready, so that one woken while this was being found
// out is seen.
static _Atomic int virtual_time;
static _Atomic uint64_t time_skew;
static _Atomic uint64_t activity;
static _Atomic int64_t calls_out;

// bury takes the fibers that have finished off the list of the worker that
// started them. It runs on that worker's thread, in a fiber, so the
// collector is never reading the list at the same time.
static void bury(worker *w) {
  if (!atomic_load_explicit(&w->dead, memory_order_relaxed)) return;
  fiber *f = atomic_exchange(&w->dead, NULL);
  while (f) {
    fiber *next = f->dead_next;
    if (f->all_prev) f->all_prev->all_next = f->all_next;
    else w->fibers = f->all_next;
    if (f->all_next) f->all_next->all_prev = f->all_prev;
    free(f);
    f = next;
  }
}

static void link_fiber(worker *w, fiber *f) {
  bury(w);
  f->home = w;
  f->all_prev = NULL;
  f->all_next = w->fibers;
  if (w->fibers) w->fibers->all_prev = f;
  w->fibers = f;
}

// stack_acquire returns the lowest usable address of a fiber stack.
static uint8_t *stack_acquire(worker *w) {
  if (w->stack_pool_count > 0) return w->stack_pool[--w->stack_pool_count];
#ifdef _WIN32
  // The system counts every usable page against what the machine has, used
  // or not, so only the top of a stack is made usable to begin with. The
  // rest is made so as the stack reaches it, and the guard is never.
  uint8_t *region = win_stack_make(FIBER_STACK + FIBER_GUARD);
  if (!region) ard_panic_cstr("out of memory");
#else
  uint8_t *region = mmap(NULL, FIBER_STACK + FIBER_GUARD, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
  if (region == MAP_FAILED) ard_panic_cstr("out of memory");
  // The guard sits below the stack, so an overflow faults instead of
  // corrupting whatever is mapped there.
  mprotect(region, FIBER_GUARD, PROT_NONE);
#endif
  return region + FIBER_GUARD;
}

static void stack_release(worker *w, uint8_t *stack) {
  if (w->stack_pool_count < STACK_POOL) {
    w->stack_pool[w->stack_pool_count++] = stack;
    return;
  }
#ifdef _WIN32
  VirtualFree(stack - FIBER_GUARD, 0, MEM_RELEASE);
#else
  munmap(stack - FIBER_GUARD, FIBER_STACK + FIBER_GUARD);
#endif
}

// finish_switch runs in the context a switch arrives in, on behalf of the
// one that left.
static void finish_switch(void) {
  worker *w = self();
  if (w->after) {
    void (*after)(void *) = w->after;
    w->after = NULL;
    after(w->after_arg);
  }
  if (w->zombie_stack) {
    stack_release(w, w->zombie_stack);
    w->zombie_stack = NULL;
  }
}

// wake_one wakes a sleeping worker to look for work, unless one is looking
// already. The worker is counted as looking from this moment, not from when
// its thread gets going, so that the fibers made ready in between do not
// each wake another. wake_pending tells the woken worker it has been
// counted; it is guarded by sched_lock.
static int wake_pending;

static void wake_one(void) {
  if (atomic_load(&nidle) == 0) return;
  int looking = 0;
  if (!atomic_compare_exchange_strong(&nspinning, &looking, 1)) return;
  pthread_mutex_lock(&sched_lock);
  if (atomic_load(&nidle) == 0) {
    // Every worker woke up on its own in the meantime.
    atomic_fetch_sub(&nspinning, 1);
  } else {
    wake_pending++;
    pthread_cond_signal(&sched_wake);
  }
  pthread_mutex_unlock(&sched_lock);
}

// The shared queue takes what does not fit in a worker's ring. Workers take
// from it when their own ring is empty, and now and then when it is not, so
// that nothing waits in it forever.
static spinlock shared_lock;
static fiber *shared_head, *shared_tail;
static _Atomic int64_t shared_len;

// shared_put adds a chain of count fibers, linked through next.
static void deliver_bound(fiber *f);

static void shared_put(fiber *first, fiber *last, int64_t count) {
  if (atomic_load_explicit(&nbound, memory_order_relaxed)) {
    // A bound fiber goes to its worker instead.
    last->next = NULL;
    fiber *kept = NULL, *tail = NULL;
    count = 0;
    for (fiber *f = first, *next; f; f = next) {
      next = f->next;
      if (f->bound) {
        deliver_bound(f);
        continue;
      }
      f->next = NULL;
      if (tail) tail->next = f;
      else kept = f;
      tail = f;
      count++;
    }
    if (!kept) return;
    first = kept;
    last = tail;
  }
  if (atomic_load_explicit(&virtual_time, memory_order_relaxed)) atomic_fetch_add(&activity, 1);
  last->next = NULL;
  spin_lock(&shared_lock);
  if (shared_tail) shared_tail->next = first;
  else shared_head = first;
  shared_tail = last;
  atomic_fetch_add(&shared_len, count);
  spin_unlock(&shared_lock);
}

static uint32_t run_len(worker *w) {
  uint32_t head = atomic_load_explicit(&w->run_head, memory_order_acquire);
  uint32_t tail = atomic_load_explicit(&w->run_tail, memory_order_acquire);
  return tail - head;
}

static void run_put(worker *w, fiber *f) {
  for (;;) {
    uint32_t head = atomic_load_explicit(&w->run_head, memory_order_acquire);
    uint32_t tail = atomic_load_explicit(&w->run_tail, memory_order_relaxed);
    if (tail - head < RUN_RING) {
      atomic_store_explicit(&w->run_ring[tail % RUN_RING], f, memory_order_relaxed);
      atomic_store_explicit(&w->run_tail, tail + 1, memory_order_release);
      return;
    }
    // Full: the older half moves to the shared queue, along with f.
    uint32_t count = (tail - head) / 2;
    fiber *moved[RUN_RING / 2];
    for (uint32_t i = 0; i < count; i++) {
      moved[i] = atomic_load_explicit(&w->run_ring[(head + i) % RUN_RING], memory_order_relaxed);
    }
    // Another worker may have taken some of them in the meantime.
    if (!atomic_compare_exchange_strong(&w->run_head, &head, head + count)) continue;
    for (uint32_t i = 0; i + 1 < count; i++) moved[i]->next = moved[i + 1];
    moved[count - 1]->next = f;
    shared_put(moved[0], f, count + 1);
    return;
  }
}

static fiber *run_get(worker *w) {
  for (;;) {
    uint32_t head = atomic_load_explicit(&w->run_head, memory_order_acquire);
    uint32_t tail = atomic_load_explicit(&w->run_tail, memory_order_relaxed);
    if (tail == head) return NULL;
    fiber *f = atomic_load_explicit(&w->run_ring[head % RUN_RING], memory_order_relaxed);
    if (atomic_compare_exchange_strong(&w->run_head, &head, head + 1)) return f;
  }
}

// run_take moves half of victim's queue into w's, which is empty, and
// returns one of the fibers to run now.
static fiber *run_take(worker *w, worker *victim) {
  uint32_t mine = atomic_load_explicit(&w->run_tail, memory_order_relaxed);
  for (;;) {
    uint32_t head = atomic_load_explicit(&victim->run_head, memory_order_acquire);
    uint32_t tail = atomic_load_explicit(&victim->run_tail, memory_order_acquire);
    uint32_t count = tail - head;
    count -= count / 2;
    if (count == 0) return NULL;
    // The two reads were not taken together and can disagree.
    if (count > RUN_RING / 2) continue;
    for (uint32_t i = 0; i < count; i++) {
      fiber *f = atomic_load_explicit(&victim->run_ring[(head + i) % RUN_RING], memory_order_relaxed);
      atomic_store_explicit(&w->run_ring[(mine + i) % RUN_RING], f, memory_order_relaxed);
    }
    if (!atomic_compare_exchange_strong(&victim->run_head, &head, head + count)) continue;
    count--;
    fiber *f = atomic_load_explicit(&w->run_ring[(mine + count) % RUN_RING], memory_order_relaxed);
    if (count > 0) atomic_store_explicit(&w->run_tail, mine + count, memory_order_release);
    return f;
  }
}

// shared_take moves this worker's share of the shared queue into its ring,
// which is empty, and returns one of the fibers to run now.
static fiber *shared_take(worker *w) {
  if (atomic_load_explicit(&shared_len, memory_order_relaxed) == 0) return NULL;
  spin_lock(&shared_lock);
  int64_t len = atomic_load(&shared_len);
  int64_t count = len / atomic_load(&nstarted) + 1;
  if (count > len) count = len;
  if (count > RUN_RING / 2) count = RUN_RING / 2;
  fiber *first = shared_head;
  for (int64_t i = 0; i < count; i++) shared_head = shared_head->next;
  if (!shared_head) shared_tail = NULL;
  atomic_fetch_sub(&shared_len, count);
  spin_unlock(&shared_lock);
  if (!first) return NULL;
  fiber *rest = first->next;
  for (int64_t i = 1; i < count; i++) {
    fiber *next = rest->next;
    run_put(w, rest);
    rest = next;
  }
  return first;
}

// ready puts a parked fiber on the calling worker's queue. A sleeping worker
// is woken to take it unless one is already looking for work.
static void ready(fiber *f) {
  if (atomic_load_explicit(&nbound, memory_order_relaxed) && f->bound) {
    deliver_bound(f);
    return;
  }
  worker *w = self();
  if (hold_main && w == &workers[0]) {
    // Worker 0 runs only the main fiber.
    shared_put(f, f, 1);
    wake_one();
    return;
  }
  if (atomic_load_explicit(&virtual_time, memory_order_relaxed)) atomic_fetch_add(&activity, 1);
  run_put(w, f);
  wake_one();
}

// deliver_bound hands a bound fiber that was made ready to its worker.
static void deliver_bound(fiber *f) {
  if (atomic_load_explicit(&virtual_time, memory_order_relaxed)) atomic_fetch_add(&activity, 1);
  worker *w = f->bound;
  pthread_mutex_lock(&sched_lock);
  atomic_fetch_add(&nresume, 1);
  w->resume = f;
  pthread_cond_signal(&w->own_wake);
  pthread_mutex_unlock(&sched_lock);
}

static uint64_t now_ns(void) {
  struct timespec t;
  clock_gettime(CLOCK_MONOTONIC, &t);
  return (uint64_t)t.tv_sec * 1000000000u + (uint64_t)t.tv_nsec + atomic_load_explicit(&time_skew, memory_order_relaxed);
}

// How long a worker must have gone without switching before the only fiber
// in its queue is taken from it.
#define LONE_FIBER_NS 3000
// How long a worker looks for work before it sleeps. Waking a sleeping
// thread costs far more than this, and work that comes in bursts usually
// arrives sooner.
#define SPIN_NS 100000
// How long a worker sleeps while a fiber it may not take yet is queued.
#define NAP_NS 50000

// stealable reports whether a worker looking for work may take from victim's
// queue. A queue of one is left alone while its worker keeps switching: that
// worker is about to run the fiber itself, as when two fibers hand a value
// back and forth, and moving the fiber to another thread would only slow
// them down. Once the worker has gone a while without switching, the fiber
// is waiting behind one that is busy, and is taken.
static int stealable(worker *w, worker *victim, uint64_t now) {
  uint32_t len = run_len(victim);
  if (len == 0) return 0;
  if (len > 1) return 1;
  uint64_t tick = atomic_load(&victim->tick);
  if (w->seen_tick[victim->id] == tick) return now - w->seen_at[victim->id] >= LONE_FIBER_NS;
  w->seen_tick[victim->id] = tick;
  w->seen_at[victim->id] = now;
  return 0;
}

// steal takes half of another worker's queue, runs one fiber of it and
// keeps the rest.
static fiber *steal(worker *w, uint64_t now) {
  int started = atomic_load(&nstarted);
  for (int i = 1; i < started; i++) {
    worker *victim = &workers[(w->id + i) % started];
    if (!stealable(w, victim, now)) continue;
    fiber *f = run_take(w, victim);
    if (f) return f;
  }
  return NULL;
}

static int any_stealable(worker *w, uint64_t now) {
  int started = atomic_load(&nstarted);
  for (int i = 1; i < started; i++) {
    if (stealable(w, &workers[(w->id + i) % started], now)) return 1;
  }
  return 0;
}

static int any_queued(void) {
  if (atomic_load(&shared_len) > 0 || atomic_load(&nresume) > 0) return 1;
  int started = atomic_load(&nstarted);
  for (int i = 0; i < started; i++) {
    if (run_len(&workers[i]) > 0) return 1;
  }
  return 0;
}

// Set while the thread that has long-running fibers give way is asleep
// because nothing runs. See "Giving way".
static _Atomic int monitor_asleep;
static void monitor_kick(void);

// stop_looking ends a worker's turn at looking for work because it found
// some. If nobody else is looking, another worker is woken in case there is
// more than this one can run.
static void stop_looking(void) {
  if (atomic_fetch_sub(&nspinning, 1) == 1 && any_queued()) wake_one();
}

// check_stuck panics when a program that imports C can never go on: every
// worker waits, no fiber waits for a time to come or a call to end, and no
// ready fiber has a worker free to run it. A program that C may call from
// threads of its own may only be waiting for C, unless a callback holds
// every worker. sched_lock is held.
static void check_stuck(void) {
  int started = atomic_load(&nstarted);
  if (waiting_workers() != started || atomic_load(&sleeping) != 0 || atomic_load(&nresume) != 0) return;
  int blocked = atomic_load(&nblocked);
  int queued = any_queued();
  // Worker 0 runs only the main fiber. A worker that is idle may yet run a
  // callback from a thread C made, so callbacks that wait are a deadlock
  // only once they hold every other worker.
  if (blocked < started - 1) {
    if (!c_exports && !queued) ard_panic_cstr("all fibers are asleep - deadlock!");
    return;
  }
  if (blocked > 0) {
    const char *name = NULL;
    for (int i = 0; i < started && !name; i++) name = atomic_load(&workers[i].blocked_in);
    char message[512];
    snprintf(message, sizeof message,
             "all fibers are asleep - deadlock! The callback %s waits for another fiber, and no worker is free to "
             "run one: a callback from C that waits needs another worker free to wake it",
             name ? name : "from C");
    ard_panic_cstr(message);
  }
}

// find_work returns the next fiber for w to run. With none in its own queue
// it looks through the other workers' for a while, since work usually turns
// up sooner than a sleeping thread can be woken, and then sleeps until a
// fiber is made ready.
//
// Workers that look for work slow down the ones that have some, whose
// queues they keep reading. So only about half as many look as are busy,
// and the rest sleep. This is the limit Go's scheduler uses.
static fiber *find_work(worker *w) {
  fiber *f;
  if ((f = run_get(w)) || (f = shared_take(w))) return f;
  int looking = 0;
  for (;;) {
    if (!looking && 2 * atomic_load(&nspinning) < atomic_load(&nstarted) - atomic_load(&nidle)) {
      looking = 1;
      atomic_fetch_add(&nspinning, 1);
    }
    if (looking) {
      uint64_t now = now_ns(), until = now + SPIN_NS;
      // The pause between looks grows, so that a worker that has looked
      // for a while reads the others' queues less often.
      for (int pause = 16; now < until; now = now_ns()) {
        if ((f = run_get(w)) || (f = shared_take(w)) || (f = steal(w, now))) {
          stop_looking();
          return f;
        }
        for (int i = 0; i < pause; i++) cpu_relax();
        if (pause < 2048) pause *= 2;
      }
      looking = 0;
      atomic_fetch_sub(&nspinning, 1);
    }

    pthread_mutex_lock(&sched_lock);
    atomic_fetch_add(&nidle, 1);
    // Looked at again now that this worker counts as asleep: a fiber made
    // ready before the count went up woke nobody.
    uint64_t now = now_ns();
    int found = run_len(w) > 0 || atomic_load(&shared_len) > 0 || any_stealable(w, now);
    if (!found && hold_main) check_stuck();
    if (!found && atomic_load(&nidle) == atomic_load(&nstarted)) {
      // Nothing is running, so no fiber can be made ready any more.
      // The count of sleeping fibers is read before the queues: a fiber
      // that wakes is queued before it stops counting as asleep, so one
      // that is missing from the count is in a queue by now.
      int64_t asleep = atomic_load(&sleeping);
      if (any_queued()) found = 1;
      else if (asleep == 0) ard_panic_cstr("all fibers are asleep - deadlock!");
    }
    if (!found && any_queued()) {
      // A fiber is queued that may not be taken yet. If its worker stays
      // busy nothing will wake this one for it, so the sleep is a short one.
      struct timespec nap;
      clock_gettime(CLOCK_REALTIME, &nap);
      nap.tv_nsec += NAP_NS;
      if (nap.tv_nsec >= 1000000000) {
        nap.tv_nsec -= 1000000000;
        nap.tv_sec++;
      }
      pthread_cond_timedwait(&sched_wake, &sched_lock, &nap);
    } else if (!found) {
      pthread_cond_wait(&sched_wake, &sched_lock);
    }
    atomic_fetch_sub(&nidle, 1);
    if (atomic_load_explicit(&monitor_asleep, memory_order_relaxed)) monitor_kick();
    if (wake_pending > 0) {
      // Woken to look for work, and already counted as looking.
      wake_pending--;
      looking = 1;
    } else if (found) {
      looking = 1;
      atomic_fetch_add(&nspinning, 1);
    }
    pthread_mutex_unlock(&sched_lock);
    if ((f = run_get(w)) || (f = shared_take(w)) || (f = steal(w, now_ns()))) {
      if (looking) stop_looking();
      return f;
    }
  }
}

static void fiber_entry(void);

// enter gets a fiber ready to be switched to on w.
static void enter(worker *w, fiber *next) {
  // A fiber started for a thread C made joins the list of the worker that
  // first runs it.
  if (!next->home) link_fiber(w, next);
  if (!next->stack_base) {
    // A fiber gets its stack when it first runs, not when it is started, so
    // fibers that are started together and finish quickly share a few stacks.
    next->stack = stack_acquire(w);
    next->stack_base = next->stack + FIBER_STACK;
    next->saved_sp = fiber_frame(next->stack_base, fiber_entry);
  }
  w->current = next;
  if (next == &main_fiber && w->id < 64) atomic_fetch_or_explicit(&main_threads, (uint64_t)1 << w->id, memory_order_relaxed);
  atomic_store_explicit(&w->tick, atomic_load_explicit(&w->tick, memory_order_relaxed) + 1, memory_order_relaxed);
}

// wait_bound returns the fiber bound to w once it is made ready, waiting
// for it with w's thread. counter counts the workers that wait so.
static fiber *wait_bound(worker *w, _Atomic int *counter) {
  pthread_mutex_lock(&sched_lock);
  atomic_fetch_add(counter, 1);
  if (!w->resume) check_stuck();
  while (!w->resume) pthread_cond_wait(&w->own_wake, &sched_lock);
  fiber *f = w->resume;
  w->resume = NULL;
  atomic_fetch_sub(&nresume, 1);
  atomic_fetch_sub(counter, 1);
  pthread_mutex_unlock(&sched_lock);
  if (atomic_load_explicit(&monitor_asleep, memory_order_relaxed)) monitor_kick();
  return f;
}

// schedule is the loop a worker runs between fibers, on a stack of its own.
static _Noreturn void schedule(void) {
  // A scheduler never moves to another thread.
  worker *w = self();
  for (;;) {
    w->current = NULL;
    finish_switch();
    atomic_store(&w->safe, 1);
    fiber *f = hold_main && w == &workers[0] ? wait_bound(w, &main_waiting) : find_work(w);
    leave_safe(w);
    enter(w, f);
    ard_switch(&w->sched_sp, f->saved_sp);
  }
}

static void *worker_main(void *arg) {
  tls_worker = arg;
  schedule();
}

// park suspends the current fiber until another fiber makes it ready. after
// runs once the fiber's stack is no longer in use; it releases whatever kept
// other workers from making the fiber ready too soon.
// leave switches away from the running fiber, to the next one in this
// worker's queue or to its scheduler, saving the fiber's stack pointer in
// *save.
static void leave(worker *w, void **save) {
  bury(w);
  fiber *next = NULL;
  if (hold_main && w == &workers[0]) goto scheduler;
  // Every so often the shared queue goes first, so that a worker kept busy
  // by its own fibers still gets to what is waiting there.
  if (atomic_load_explicit(&w->tick, memory_order_relaxed) % 61 == 0 && run_len(w) < RUN_RING / 2) next = shared_take(w);
  if (!next) next = run_get(w);
  if (next) {
    enter(w, next);
    ard_switch(save, next->saved_sp);
    return;
  }
scheduler:
  if (!w->sched_sp) {
    // The main thread started on the main fiber's stack, so its scheduler
    // gets one when it is first needed.
    uint8_t *stack = stack_acquire(w);
    w->sched_sp = fiber_frame(stack + FIBER_STACK, (void (*)(void))schedule);
  }
  ard_switch(save, w->sched_sp);
}

static void park_in_callback(worker *w, fiber *f, void (*after)(void *), void *arg);

static void park(void (*after)(void *), void *arg) {
  worker *w = self();
  fiber *f = w->current;
  if (f->c_depth > 0 && f != &main_fiber) {
    // C that called back is on this thread's stack (ADR 0137).
    park_in_callback(w, f, after, arg);
    return;
  }
  w->after = after;
  w->after_arg = arg;
  leave(w, &w->current->saved_sp);
  // The fiber may have been resumed on another worker.
  finish_switch();
}

// ---------------------------------------------------------------------------
// Giving way
//
// A fiber runs until it waits, so one that computes for long would keep its
// thread from every fiber queued behind it. A monitor thread looks at the
// workers every so often. One that has run the same fiber since the last
// look, while fibers are queued, is told to have it give way: the fiber
// sees that at the end of its next pass of a loop, goes to the back of the
// shared queue, and its thread runs what was waiting.
//
// A fiber gives way only in loops written in Ard, where nothing of the
// runtime's is on its stack that belongs to its thread. A fiber with no
// loop, such as one deep in recursion, is not stopped.
// ---------------------------------------------------------------------------

// How long a fiber may keep a thread others are waiting for.
#define GIVE_WAY_NS 10000000

// How many workers have been told to give way and have not yet. The flag
// every loop reads is raised exactly while this is not zero, which holds
// only if the two change together: a request is made and ended a few times
// a second at most, so both are done under a lock.
static int giving_way;
static pthread_mutex_t giving_way_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_mutex_t monitor_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t monitor_wake = PTHREAD_COND_INITIALIZER;

// asked_for counts a request to give way that is about to be made.
static void asked_for(void) {
  pthread_mutex_lock(&giving_way_lock);
  if (giving_way++ == 0) atomic_fetch_or(&ard_poll, POLL_GIVE_WAY);
  pthread_mutex_unlock(&giving_way_lock);
}

// taken_back ends a request to give way, however it ended.
static void taken_back(void) {
  pthread_mutex_lock(&giving_way_lock);
  if (--giving_way == 0) atomic_fetch_and(&ard_poll, ~POLL_GIVE_WAY);
  pthread_mutex_unlock(&giving_way_lock);
}

static void requeue(void *arg) {
  fiber *f = arg;
  shared_put(f, f, 1);
  wake_one();
}

__attribute__((noinline)) static void give_way(void) {
  worker *w = self();
  // Every worker comes by here while one has been asked, so the others
  // only look.
  if (!atomic_load_explicit(&w->give_way, memory_order_relaxed) || !atomic_exchange(&w->give_way, 0)) return;
  taken_back();
  fiber *f = w->current;
  // A fiber bound to its worker has nobody there to give way to.
  if (!f || f->bound || f->c_depth > 0) return;
  park(requeue, f);
}

static void start_worker(int i);

// start_for_c starts another worker when every worker but main's is held
// and fibers wait to run, and some worker, main's among them, is in C: a
// fiber in C keeps its thread, as under cgo, but not every thread the
// program has for fibers, which C may be waiting on. Workers held only by
// callbacks that wait are left to the deadlock check (check_stuck).
static void start_for_c(int started) {
  int in_c = atomic_load_explicit(&workers[0].in_c, memory_order_relaxed);
  for (int i = 1; i < started; i++) {
    worker *w = &workers[i];
    if (atomic_load_explicit(&w->in_c, memory_order_relaxed)) in_c++;
    else if (!atomic_load_explicit(&w->blocked_in, memory_order_relaxed)) return;
  }
  if (in_c > 0 && started < nworkers) start_worker(started);
}

static void *monitor_main(void *arg) {
  (void)arg;
  uint64_t *seen = xcalloc((size_t)nworkers, sizeof *seen);
  for (;;) {
    struct timespec pause = {0, GIVE_WAY_NS};
    nanosleep(&pause, NULL);
    int started = atomic_load(&nstarted);
    if (waiting_workers() == started) {
      // Nothing is running, so there is nothing to look at until a worker
      // wakes, and a program that only waits is left asleep.
      pthread_mutex_lock(&monitor_lock);
      atomic_store(&monitor_asleep, 1);
      while (atomic_load(&monitor_asleep) && waiting_workers() == atomic_load(&nstarted))
        pthread_cond_wait(&monitor_wake, &monitor_lock);
      atomic_store(&monitor_asleep, 0);
      pthread_mutex_unlock(&monitor_lock);
      continue;
    }
    int waiting = any_queued();
    // Worker 0 of a program that imports C runs only the main fiber.
    for (int i = hold_main ? 1 : 0; i < started; i++) {
      worker *w = &workers[i];
      uint64_t tick = atomic_load_explicit(&w->tick, memory_order_relaxed);
      int stuck = waiting && tick == seen[i] && !atomic_load(&w->safe);
      seen[i] = tick;
      if (atomic_exchange(&w->give_way, 0)) {
        // Asked at the last look and still not done: the fiber moved on by
        // itself, or is somewhere it reads no flag, such as a long call
        // into C. The request is dropped for now, since every loop in the
        // program runs slower for as long as one stands.
        taken_back();
      } else if (stuck) {
        // Counted before the worker can see that it is asked: once it
        // can, it may take the request back at any moment, and that has
        // to find the count it lowers.
        asked_for();
        atomic_store(&w->give_way, 1);
      }
    }
    if (hold_main && waiting) start_for_c(started);
  }
  return NULL;
}

// monitor_kick wakes the monitor when a worker has work again.
static void monitor_kick(void) {
  pthread_mutex_lock(&monitor_lock);
  atomic_store(&monitor_asleep, 0);
  pthread_cond_signal(&monitor_wake);
  pthread_mutex_unlock(&monitor_lock);
}

static void fiber_entry(void) {
  finish_switch();
  fiber *f = self()->current;
  ((uint8_t (*)(void *))f->fn)(f->env);
#ifdef ARD_NO_COLLECTOR
  // The fiber owned the closure it ran.
  if (!f->foreign) ard_env_free(f->env);
#endif
  // The stack is still in use here, so it is given back once another
  // context runs. The worker that started the fiber frees the fiber itself,
  // possibly at once, so nothing reads it after it is handed over.
  worker *w = self();
  w->zombie_stack = f->stack;
#ifdef _WIN32
  win_stack_retire(f->stack_base);
#endif
  f->finished = 1;
  worker *home = f->home;
  fiber *dead = atomic_load_explicit(&home->dead, memory_order_relaxed);
  do {
    f->dead_next = dead;
  } while (!atomic_compare_exchange_weak(&home->dead, &dead, f));
  leave(w, &w->discarded_sp);
  abort(); // a finished fiber is never resumed
}

// With ARD_SCHED_TRACE set in the environment, a program reports how many
// workers it had, whether it held its main fiber on the first thread, and
// on how many threads the main fiber ran, when it exits.
static void sched_report(void) {
  int more = atomic_load(&nstarted) - nwanted;
  fprintf(stderr, "ard: %d workers, main held %s, main ran on %d threads", nwanted, hold_main ? "yes" : "no",
          __builtin_popcountll(atomic_load(&main_threads)));
  if (more > 0) fprintf(stderr, ", %d more for C", more);
  fputc('\n', stderr);
}

static void workers_init(void *base) {
#ifdef _WIN32
  long count = win_processors();
#else
  long count = sysconf(_SC_NPROCESSORS_ONLN);
#endif
  const char *wanted = getenv("ARD_THREADS");
  if (wanted && *wanted) count = strtol(wanted, NULL, 10);
  if (count < 1) count = 1;
  // Worker 0 of a program that imports C runs only the main fiber, so the
  // others need a worker of their own.
  if (hold_main && count < 2) count = 2;
  if (count > MAX_WORKERS) count = MAX_WORKERS;
  nwanted = (int)count;
  nworkers = nwanted;
  if (hold_main) nworkers = nwanted + C_SPARE_WORKERS > MAX_WORKERS ? MAX_WORKERS : nwanted + C_SPARE_WORKERS;
  if (posix_memalign((void **)&workers, 128, (size_t)nworkers * sizeof *workers) != 0) ard_panic_cstr("out of memory");
  memset(workers, 0, (size_t)nworkers * sizeof *workers);
  for (int i = 0; i < nworkers; i++) {
    worker *w = &workers[i];
    w->id = i;
    w->seen_tick = xmalloc((size_t)nworkers * sizeof *w->seen_tick);
    w->seen_at = xcalloc((size_t)nworkers, sizeof *w->seen_at);
    for (int j = 0; j < nworkers; j++) w->seen_tick[j] = UINT64_MAX;
    // A worker without a thread is as good as one in its scheduler.
    atomic_store(&w->safe, i != 0);
    pthread_cond_init(&w->own_wake, NULL);
  }
  tls_worker = &workers[0];
  main_fiber.stack_base = base;
  if (hold_main) {
    main_fiber.bound = &workers[0];
    atomic_store(&nbound, 1);
  }
  workers[0].current = &main_fiber;
  link_fiber(&workers[0], &main_fiber);
}

// start_worker starts the thread of worker i, the next one there is. C runs
// on the threads' own stacks (ADR 0137), which are made as large as the
// main thread's usually is.
static void start_worker(int i) {
  pthread_attr_t attr;
  pthread_attr_init(&attr);
  if (hold_main) pthread_attr_setstacksize(&attr, C_THREAD_STACK);
  atomic_fetch_add(&nstarted, 1);
  if (pthread_create(&workers[i].thread, &attr, worker_main, &workers[i]) != 0) {
    ard_panic_cstr("could not start a thread");
  }
  pthread_attr_destroy(&attr);
}

// The other workers' threads are created when the program starts its first
// fiber, so a program with one fiber stays on one thread.
static void start_workers(void) {
  int started = 0;
  if (!atomic_compare_exchange_strong(&threads_started, &started, 1)) return;
  for (int i = 1; i < nwanted; i++) start_worker(i);
  // With one fiber there is nobody to give way to, so the monitor starts
  // with the second. The program runs without it if it cannot be started.
  // It is started last: it starts workers of its own.
  pthread_t monitor;
  if (pthread_create(&monitor, NULL, monitor_main, NULL) == 0) pthread_detach(monitor);
}

// wait_for_quiet returns once every other worker has run out of fibers, or
// after a moment if they do not. The calling thread is ending the program
// and runs no more fibers itself, so with no other worker there is nothing
// to wait for.
static void wait_for_quiet(void) {
  int started = atomic_load(&nstarted);
  if (started == 1) return;
  for (int tries = 0; tries < 2000; tries++) {
    if (atomic_load(&nidle) >= started - 1 && !any_queued()) return;
    usleep(100);
  }
}

_Noreturn void ard_exit(int code) { exit(code); }

void ard_async_start(void *fn, void *env) {
  fiber *f = calloc(1, sizeof *f);
  if (!f) ard_panic_cstr("out of memory");
  f->fn = fn;
  f->env = env;
  link_fiber(self(), f);
  if (!atomic_load(&threads_started)) start_workers();
  ready(f);
}

// ---------------------------------------------------------------------------
// Timers
//
// A fiber that sleeps parks until its time comes. The times are kept in a
// heap, and one thread, which runs no fibers, waits for the earliest of
// them and makes its fiber ready. Workers are not asked to do this, because
// a program whose workers are all busy would then wake nobody.
// ---------------------------------------------------------------------------

// A timer belongs to the fiber that waits for it and sits on that fiber's
// stack, which stays as it is while the fiber is parked. A fiber that may
// be woken by something else first takes its timer out of the heap before
// it goes on.
typedef struct timer {
  uint64_t at; // on the clock now_ns reads
  fiber *f;
  // NULL for a fiber that sleeps. For one that waits for a socket until a
  // time, where the fiber is while it waits: the timer wakes it only by
  // taking it from there, as the poller would.
  _Atomic uintptr_t *slot;
  int64_t index; // its place in the heap, or -1 once it is out
} timer;

static pthread_mutex_t timers_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t timers_changed = PTHREAD_COND_INITIALIZER;
static timer **timers;
static size_t timers_len, timers_cap;
static int timer_thread_started;

static void timers_place(size_t i, timer *t) {
  timers[i] = t;
  t->index = (int64_t)i;
}

// timers_settle puts a timer where it belongs, starting from a place that
// is free for it.
static void timers_settle(size_t i, timer *t) {
  for (; i > 0 && timers[(i - 1) / 2]->at > t->at; i = (i - 1) / 2) timers_place(i, timers[(i - 1) / 2]);
  for (;;) {
    size_t child = 2 * i + 1;
    if (child >= timers_len) break;
    if (child + 1 < timers_len && timers[child + 1]->at < timers[child]->at) child++;
    if (timers[child]->at >= t->at) break;
    timers_place(i, timers[child]);
    i = child;
  }
  timers_place(i, t);
}

static void timers_remove(timer *t) {
  size_t i = (size_t)t->index;
  t->index = -1;
  timer *last = timers[--timers_len];
  if (last != t) timers_settle(i, last);
}

static void *timer_main(void *arg);

// timers_add starts a timer. The lock is held.
static void timers_add(timer *t) {
  if (!timer_thread_started) {
    timer_thread_started = 1;
    pthread_t thread;
    if (pthread_create(&thread, NULL, timer_main, NULL) != 0) ard_panic_cstr("could not start a thread");
    pthread_detach(thread);
  }
  if (timers_len == timers_cap) {
    timers_cap = timers_cap ? timers_cap * 2 : 64;
    timers = realloc(timers, timers_cap * sizeof *timers);
    if (!timers) ard_panic_cstr("out of memory");
  }
  timers_settle(timers_len++, t);
  // Only an earlier time than the one being waited for changes the wait.
  if (timers[0] == t) pthread_cond_signal(&timers_changed);
}

// What a socket's `waiting` holds besides a fiber: nothing, a report from
// the system that the socket is ready, or word that the time a fiber gave
// itself to wait is up.
#define IO_READY ((uintptr_t)1)
#define IO_TIMED_OUT ((uintptr_t)2)

// How long the timer thread watches a program that seems to be waiting
// before it moves a virtual clock on.
#define VIRTUAL_GRACE_NS 200000

// How long after the program last sent something over a socket a virtual
// clock is kept from ending a wait for a socket. What is sent to a socket on
// the same machine is not there at once: the system carries it on a thread
// of its own, and until it arrives nothing in the program shows that
// anything is on its way. A clock moved on in that time would end a wait
// that was about to be answered, which a busy machine made happen often.
#define NET_SETTLE_NS 10000000

static _Atomic uint64_t net_sent_at;

static uint64_t real_ns(void) {
  struct timespec t;
  clock_gettime(CLOCK_MONOTONIC, &t);
  return (uint64_t)t.tv_sec * 1000000000u + (uint64_t)t.tv_nsec;
}

// net_sent notes that something was just sent over a socket: bytes, a
// connection being opened, or one being closed.
static void net_sent(void) {
  if (atomic_load_explicit(&virtual_time, memory_order_relaxed)) atomic_store(&net_sent_at, real_ns());
}

static int poller_pending(void);

// The program is waiting when nothing in it is running or about to: every
// worker is idle, no fiber is queued, no call is being made off the
// workers, and the system holds no report for a socket that the poller has
// yet to read.
static int program_is_waiting(void) {
  return waiting_workers() == atomic_load(&nstarted) && !any_queued() && atomic_load(&calls_out) == 0 && !poller_pending();
}

static void *timer_main(void *arg) {
  (void)arg;
  pthread_mutex_lock(&timers_lock);
  for (;;) {
    uint64_t now = now_ns();
    fiber *due = NULL, *last = NULL;
    int64_t count = 0;
    while (timers_len > 0 && timers[0]->at <= now) {
      timer *t = timers[0];
      timers_remove(t);
      fiber *f = t->f;
      // A fiber waiting for a socket may have been woken by a report since,
      // and is then no longer where it waited.
      uintptr_t waiting = (uintptr_t)f;
      if (t->slot && !atomic_compare_exchange_strong(t->slot, &waiting, IO_TIMED_OUT)) continue;
      f->next = NULL;
      if (last) last->next = f;
      else due = f;
      last = f;
      count++;
    }
    if (due) {
      pthread_mutex_unlock(&timers_lock);
      // Queued before the count goes down, so a worker that finds nothing
      // to run never sees a program with neither.
      shared_put(due, last, count);
      atomic_fetch_sub(&sleeping, count);
      // One worker is woken, and it wakes the next if there is more than
      // it can run.
      wake_one();
      pthread_mutex_lock(&timers_lock);
      continue;
    }
    if (timers_len == 0) {
      pthread_cond_wait(&timers_changed, &timers_lock);
      continue;
    }
    if (atomic_load(&virtual_time)) {
      // Long enough for a fiber that is about to be woken to be: by a
      // report from the system that is on its way, or by a fiber that is
      // on its way to running. If nothing has stirred by then and the
      // program is still waiting, the time it is waiting for comes.
      uint64_t seen = atomic_load(&activity);
      struct timespec grace;
      clock_gettime(CLOCK_REALTIME, &grace);
      grace.tv_nsec += VIRTUAL_GRACE_NS;
      if (grace.tv_nsec >= 1000000000) {
        grace.tv_nsec -= 1000000000;
        grace.tv_sec++;
      }
      pthread_cond_timedwait(&timers_changed, &timers_lock, &grace);
      // Only a wait for a socket is held back: a sleep is no answer to
      // what was sent, and a program that sends and then sleeps, over and
      // over, would be slowed by every round.
      if (timers_len > 0 && timers[0]->slot && real_ns() - atomic_load(&net_sent_at) < NET_SETTLE_NS) continue;
      if (timers_len > 0 && program_is_waiting() && atomic_load(&activity) == seen) {
        uint64_t at = timers[0]->at, reached = now_ns();
        if (at > reached) atomic_fetch_add(&time_skew, at - reached);
      }
      continue;
    }
    // The wait is given a time of day, so the time left is carried over
    // from the clock the timers are kept on.
    uint64_t left = timers[0]->at - now;
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    until.tv_sec += (time_t)(left / 1000000000u);
    until.tv_nsec += (long)(left % 1000000000u);
    if (until.tv_nsec >= 1000000000) {
      until.tv_nsec -= 1000000000;
      until.tv_sec++;
    }
    pthread_cond_timedwait(&timers_changed, &timers_lock, &until);
  }
  return NULL;
}

// ard_test_virtual_time makes the clock virtual until the test that asked
// is over. The timer thread may be waiting out a time on the real clock,
// so it is told to look again.
void ard_test_virtual_time(void) {
  pthread_mutex_lock(&timers_lock);
  atomic_store(&virtual_time, 1);
  pthread_cond_signal(&timers_changed);
  pthread_mutex_unlock(&timers_lock);
}

int64_t ard_clock_monotonic(void) { return (int64_t)now_ns(); }

int64_t ard_clock_wall(void) {
  struct timespec t;
  clock_gettime(CLOCK_REALTIME, &t);
  return (int64_t)t.tv_sec * 1000000000 + (int64_t)t.tv_nsec + (int64_t)atomic_load(&time_skew);
}

// ard_random returns n bytes that cannot be guessed, from the system's
// own source: what keys and nonces are made of. A system that has none to
// give ends the program, since going on with bytes that can be guessed is
// worse than stopping.
ard_list ard_random(int64_t n) {
  if (n <= 0) return (ard_list){NULL, 0, 0};
  ard_list bytes = ard_list_make(n, n, 1, 1);
  uint8_t *at = bytes.ptr;
  size_t left = (size_t)n;
  while (left > 0) {
#ifdef _WIN32
    // rand_s is the system's generator, four bytes a call.
    unsigned int word;
    size_t some = left < sizeof word ? left : sizeof word;
    if (rand_s(&word) != 0) ard_panic_cstr("the system gave no random bytes");
    memcpy(at, &word, some);
#else
    // getentropy gives at most 256 bytes a call.
    size_t some = left < 256 ? left : 256;
    if (getentropy(at, some) != 0) ard_panic_cstr("the system gave no random bytes");
#endif
    at += some;
    left -= some;
  }
  return bytes;
}

// What the machine's zone is at a time: how far east of UTC, and its name.
#ifdef _WIN32
int64_t ard_clock_local_offset(int64_t unix_seconds) {
  int64_t offset;
  return win_local_zone(unix_seconds, &offset, NULL, 0) ? offset : 0;
}

ard_str ard_clock_local_zone(int64_t unix_seconds) {
  int64_t offset;
  char name[128];
  if (!win_local_zone(unix_seconds, &offset, name, sizeof name)) return (ard_str){(const uint8_t *)"", 0};
  return str_new(name, (int64_t)strlen(name));
}
#else
static int local_zone(int64_t unix_seconds, struct tm *out) {
  time_t at = (time_t)unix_seconds;
  return localtime_r(&at, out) != NULL;
}

int64_t ard_clock_local_offset(int64_t unix_seconds) {
  struct tm tm;
  return local_zone(unix_seconds, &tm) ? (int64_t)tm.tm_gmtoff : 0;
}

ard_str ard_clock_local_zone(int64_t unix_seconds) {
  struct tm tm;
  if (!local_zone(unix_seconds, &tm) || !tm.tm_zone) return (ard_str){(const uint8_t *)"", 0};
  return str_new(tm.tm_zone, (int64_t)strlen(tm.tm_zone));
}
#endif

static void unlock_timers(void *arg) {
  (void)arg;
  pthread_mutex_unlock(&timers_lock);
}

void ard_sleep(int64_t nanoseconds) {
  if (nanoseconds <= 0) return;
  timer t = {.at = now_ns() + (uint64_t)nanoseconds, .f = self()->current};
  pthread_mutex_lock(&timers_lock);
  timers_add(&t);
  atomic_fetch_add(&sleeping, 1);
  // The lock is held until this fiber's stack is no longer in use, so the
  // timer thread cannot make the fiber ready before then.
  park(unlock_timers, NULL);
}

// ---------------------------------------------------------------------------
// Sockets
//
// Every socket is non-blocking. A call that cannot go on parks its fiber,
// and one thread, the poller, which runs no fibers, waits for the system to
// say which sockets can be read or written and makes their fibers ready.
//
// A program names a socket by a handle, not by its descriptor: the system
// gives a closed descriptor's number to the next socket opened, so a fiber
// still holding the number would read someone else's connection. A handle
// is a slot in a table together with the slot's generation, which changes
// each time the slot is given out, so a handle to a closed socket is
// refused. The descriptor itself is closed when the last call using it has
// returned.
// ---------------------------------------------------------------------------

// What a call returns in place of a handle when it fails: the system's
// error number, negated, or one of these.
#define NET_CLOSED (-1000001)
#define NET_TIMED_OUT (-1000008)
#define NET_UNKNOWN_NAME (-1000009)
#define NET_UNSUPPORTED (-1000002)
#define NET_BAD_ADDRESS (-1000003)
#define NET_TOO_MANY (-1000004)
// An address that could not be looked up: this less the resolver's code.
#define NET_LOOKUP (-2000000)

#define FS_NOT_TEXT (-1000005)
#define FS_CLOSED (-1000006)
#define PROCESS_WAITED (-1000007)

static const char *io_error_name(int64_t status) {
  switch (status) {
  case FS_NOT_TEXT:
    return "the file is not text in UTF-8";
  case FS_CLOSED:
    return "the file is closed";
  case PROCESS_WAITED:
    return "the program has been waited for";
  case NET_TIMED_OUT:
    return "timed out";
  case NET_UNKNOWN_NAME:
    return "the host or port is not known";
  case NET_CLOSED:
    return "the socket is closed";
  case NET_UNSUPPORTED:
    return "sockets are not supported on this system yet";
  case NET_BAD_ADDRESS:
    return "the address is not of the form host:port";
  case NET_TOO_MANY:
    return "too many sockets are open";
  }
  return NULL;
}

static int64_t io_error(int code) { return -(int64_t)code; }

ard_str ard_io_error_text(int64_t status) {
  const char *name = io_error_name(status);
  if (name) return str_cstr(name);
  if (status <= NET_LOOKUP) {
    // The resolver's codes are below 0 on some systems and above on others.
    int code = (int)(NET_LOOKUP - status);
    return str_cstr(gai_strerror(EAI_NONAME < 0 ? -code : code));
  }
  char text[256];
#ifdef _WIN32
  win_error_text((int)-status, text, sizeof text);
#else
  if (strerror_r((int)-status, text, sizeof text) != 0) snprintf(text, sizeof text, "error %lld", (long long)-status);
#endif
  return str_cstr(text);
}

int64_t ard_io_status(void) { return self()->current->io_status; }

// blocking runs a call that may take long without holding up a collection:
// the worker counts as stopped for as long as the call runs. The call must
// not touch anything the collector manages.
__attribute__((noinline)) static void blocking_stopped(void (*call)(void *), void *arg) {
  worker *w = self();
  volatile uintptr_t marker = 0;
  w->safe_sp = (void *)&marker;
  atomic_store(&w->safe, 1);
  call(arg);
  leave_safe(w);
}

__attribute__((noinline)) static void blocking(void (*call)(void *), void *arg) {
  jmp_buf registers;
  spill_registers(registers);
  __builtin_unwind_init();
  blocking_stopped(call, arg);
  __asm__ volatile("" : : "r"(&registers) : "memory");
}

#define IO_READ 0
#define IO_WRITE 1

struct sock;

// What differs between systems is how the poller is asked which sockets
// are ready. Each system gives:
//
//   poll_event     one report from the system
//   poller_make    makes the poller and returns its descriptor
//   poller_watch   has the poller report each change of a socket once, and
//                  how the socket stands when it is added
//   poller_wait    waits for reports
//   event_sock     the socket a report is about
//   event_ready    whether it reports the socket ready to read, to write
//   SEND_FLAGS     what a send is given so that a connection the other
//                  end closed is an error to report, not a signal that
//                  ends the program
//   sock_prepare   whatever else a new socket needs for that
#if defined(__APPLE__) || defined(__FreeBSD__) || defined(__NetBSD__) || defined(__OpenBSD__) || defined(__DragonFly__)

#include <sys/event.h>

typedef struct kevent poll_event;

static int poller_make(void) { return kqueue(); }

static int poller_watch(int poller, int fd, struct sock *s) {
  struct kevent changes[2];
  EV_SET(&changes[0], fd, EVFILT_READ, EV_ADD | EV_CLEAR, 0, 0, s);
  EV_SET(&changes[1], fd, EVFILT_WRITE, EV_ADD | EV_CLEAR, 0, 0, s);
  return kevent(poller, changes, 2, NULL, 0, NULL);
}

static int poller_wait(int poller, poll_event *events, int max) { return kevent(poller, NULL, 0, events, max, NULL); }

static struct sock *event_sock(const poll_event *e) { return e->udata; }

static int event_ready(const poll_event *e, int mode) {
  if (e->filter == EVFILT_WRITE) return mode == IO_WRITE;
  // A socket whose other end is gone is reported as readable only, and a
  // fiber waiting to write to it has to be told as well.
  return mode == IO_READ || (e->flags & EV_EOF);
}

#define SEND_FLAGS 0

static int sock_prepare(int fd) {
  int on = 1;
  return setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, sizeof on);
}

#elif defined(__linux__)

#include <sys/epoll.h>

typedef struct epoll_event poll_event;

static int poller_make(void) { return epoll_create1(EPOLL_CLOEXEC); }

static int poller_watch(int poller, int fd, struct sock *s) {
  struct epoll_event watch = {.events = EPOLLIN | EPOLLOUT | EPOLLRDHUP | EPOLLET, .data.ptr = s};
  return epoll_ctl(poller, EPOLL_CTL_ADD, fd, &watch);
}

static int poller_wait(int poller, poll_event *events, int max) { return epoll_wait(poller, events, max, -1); }

static struct sock *event_sock(const poll_event *e) { return e->data.ptr; }

static int event_ready(const poll_event *e, int mode) {
  // A socket that has failed or whose other end is gone has every waiting
  // fiber told, to find out what happened from its own call.
  if (e->events & (EPOLLERR | EPOLLHUP | EPOLLRDHUP)) return 1;
  return (e->events & (mode == IO_READ ? EPOLLIN : EPOLLOUT)) != 0;
}

#define SEND_FLAGS MSG_NOSIGNAL

static int sock_prepare(int fd) {
  (void)fd;
  return 0;
}

#elif defined(_WIN32)

// Windows has no one place to wait for every socket that a program may
// use without knowing how the system is built. It does report what
// happens to a socket the way the poller wants it reported: each socket is
// given an event, which the system sets when the socket has something to
// read or can be written again after it could not, once for each time that
// comes to be so. A thread of the system's waits on the events and calls
// sock_event for a socket whose event was set, which makes the fibers
// ready as the poller's thread does elsewhere. So there is no poller here
// to make or to wait on, and a report is what the system says happened.
//
// The event belongs to the socket's slot, and so does the system's wait
// for it: both are made when the slot first holds a socket and kept for
// every socket it holds after. A socket then costs nothing to watch but
// being told which event is its own. It also means no event is ever
// closed. Wine's waiting thread may go on to wait on an event that it was
// just told to forget, and what it is then waiting on is whatever was
// given the closed event's number since, which it takes: a report meant
// for a new socket, or the end of a call the system is in the middle of,
// which then fails.
typedef struct poll_event {
  struct sock *s;
  long happened;
} poll_event;

static struct sock *event_sock(const poll_event *e) { return e->s; }

static int event_ready(const poll_event *e, int mode) {
  // A socket that has closed or failed to connect has every waiting fiber
  // told, to find out what happened from its own call.
  if (e->happened & FD_CLOSE) return 1;
  if (mode == IO_READ) return (e->happened & (FD_READ | FD_ACCEPT)) != 0;
  return (e->happened & (FD_WRITE | FD_CONNECT)) != 0;
}

#define SEND_FLAGS 0

// The system takes all of what it is given to send while it holds nothing
// else to send, however much that is, and holds on to it. Given this much
// at a time it says when it holds enough, and the write waits for the
// other end, as a write does everywhere else.
#define SEND_MOST ((int64_t)1 << 16)

#else
#define ARD_NO_POLLER
#endif

#ifndef SEND_MOST
#define SEND_MOST INT64_MAX
#endif

// Closing a socket is its own call on one system.
#ifdef _WIN32
#define sock_close(fd) closesocket((SOCKET)(fd))
#else
#define sock_close(fd) close(fd)
#endif

#ifndef ARD_NO_POLLER

// The most a single read returns.
#define READ_MAX ((int64_t)1 << 20)

// io_turn lets one fiber at a time read a socket, and one write it. The
// system reports that a socket became readable once, however much there is
// to read, so two fibers waiting for the same report could leave one of
// them waiting with data at hand.
typedef struct io_turn {
  spinlock lock;
  uint8_t taken;
  fiber *first, *last;
} io_turn;

typedef struct sock {
  int fd;
  uint32_t index; // of its slot in the table
  // Changes each time the slot is given out. It is never 0, so a handle is
  // never 0 either.
  _Atomic uint32_t generation;
  // One while the socket is open, and one more for each call using it. The
  // descriptor is closed when it reaches 0.
  _Atomic int32_t refs;
  _Atomic uint8_t closing;
  // For reading and for writing: 0, IO_READY once the system has reported
  // the socket ready, IO_TIMED_OUT, or the fiber waiting for that report.
  _Atomic uintptr_t waiting[2];
  io_turn turn[2];
  // Set by the call that opened the socket, before it gives out the handle.
  int family; // of a socket for datagrams, which is sent addresses to send to
  char *path; // of a listener at a path, which is removed when it closes
  // The file the path named when the listener was made. Something else
  // put at the path since is not the listener's to remove.
  uint64_t path_device, path_inode;
#ifdef _WIN32
  // What the system sets when something happens to the socket the slot
  // holds, and its wait for that. Both outlive the socket.
  _Atomic(HANDLE) event;
  HANDLE wait;
  // The system's error for a connection that could not be made, which it
  // says once, when it reports that the attempt is over.
  _Atomic int refused;
#endif
  struct sock *next_free;
} sock;

#define SOCK_CHUNK 256
#define SOCK_CHUNKS 4096

// Slots are made a chunk at a time and never freed, so a stale handle
// always finds a slot to be refused by.
static sock *_Atomic sock_chunks[SOCK_CHUNKS];
static _Atomic uint32_t sock_slots;
static sock *sock_free;
static pthread_mutex_t socks_lock = PTHREAD_MUTEX_INITIALIZER;
static int poller_fd = -1;

#ifdef _WIN32
// How many reports sock_event is in the middle of making.
static _Atomic int64_t reports_in_hand;
#endif

// poller_pending reports whether the system has something to tell the
// poller that it has not read yet: a socket that became ready a moment ago,
// whose fiber is as good as awake.
static int poller_pending(void) {
#ifdef _WIN32
  // An event stays set until sock_event is called for it, which counts
  // itself in before it unsets the event. So the events are looked at
  // first: one found unset by a report that is being made is counted by
  // the time the count is read.
  uint32_t slots = atomic_load(&sock_slots);
  for (uint32_t i = 0; i < slots; i++) {
    HANDLE event = atomic_load(&atomic_load(&sock_chunks[i / SOCK_CHUNK])[i % SOCK_CHUNK].event);
    if (event && WaitForSingleObject(event, 0) == WAIT_OBJECT_0) return 1;
  }
  return atomic_load(&reports_in_hand) > 0;
#else
  int fd = poller_fd;
  if (fd < 0) return 0;
  struct pollfd p = {.fd = fd, .events = POLLIN};
  return poll(&p, 1, 0) > 0;
#endif
}


// io_unblock marks a socket ready and returns the fiber that was waiting
// for that, if one was.
static fiber *io_unblock(sock *s, int mode) {
  uintptr_t state = atomic_load(&s->waiting[mode]);
  for (;;) {
    if (state == IO_READY) return NULL;
    // A fiber whose time was up has been woken already, and still wants to
    // know the socket is ready.
    fiber *f = state == IO_TIMED_OUT ? NULL : (fiber *)state;
    if (atomic_compare_exchange_weak(&s->waiting[mode], &state, IO_READY)) return f;
  }
}

// poller_report makes ready the fibers that the system's reports are for.
static void poller_report(const poll_event *events, int n) {
  fiber *first = NULL, *last = NULL;
  int64_t count = 0;
  for (int i = 0; i < n; i++) {
    // The slot may have been given to another socket since the report
    // was made. Its fiber then finds nothing to do and waits again.
    sock *s = event_sock(&events[i]);
    for (int mode = IO_READ; mode <= IO_WRITE; mode++) {
      if (!event_ready(&events[i], mode)) continue;
      fiber *f = io_unblock(s, mode);
      if (!f) continue;
      f->next = NULL;
      if (last) last->next = f;
      else first = f;
      last = f;
      count++;
    }
  }
  if (first) {
    // Queued before the count goes down; see timer_main.
    shared_put(first, last, count);
    atomic_fetch_sub(&sleeping, count);
    wake_one();
  }
}

#ifdef _WIN32

static void sock_put(sock *s);

// sock_event is called by a thread of the system's when a slot's event is
// set, and until it is unset. The slot may hold no socket by now, or
// another than the one the event was set for, so the slot's socket is held
// while it is asked what happened to it. Asking also has the system forget
// what it tells and unset the event, as one step, so nothing that happens
// meanwhile is lost. The event is unset before the slot is looked at: a
// socket put in the slot after that sets it again.
static void CALLBACK sock_event(void *arg, BOOLEAN timed_out) {
  (void)timed_out;
  sock *s = arg;
  HANDLE event = atomic_load(&s->event);
  atomic_fetch_add(&reports_in_hand, 1);
  ResetEvent(event);
  int32_t refs = atomic_load(&s->refs);
  while (refs > 0 && !atomic_compare_exchange_weak(&s->refs, &refs, refs + 1)) {
  }
  if (refs > 0) {
    // A socket that cannot be asked has its fibers find out why.
    poll_event report = {s, FD_CLOSE};
    WSANETWORKEVENTS happened;
    if (WSAEnumNetworkEvents((SOCKET)s->fd, event, &happened) == 0) {
      report.happened = happened.lNetworkEvents;
      // Kept for the fiber that is connecting, before it is made ready.
      if (happened.lNetworkEvents & FD_CONNECT && happened.iErrorCode[FD_CONNECT_BIT])
        atomic_store(&s->refused, happened.iErrorCode[FD_CONNECT_BIT]);
    }
    if (report.happened) poller_report(&report, 1);
    sock_put(s);
  }
  atomic_fetch_sub(&reports_in_hand, 1);
}

static int poller_watch(int poller, int fd, sock *s) {
  (void)poller;
  HANDLE event = atomic_load(&s->event);
  if (!event) {
    // Unset only by sock_event, so that one that is set can be seen to be:
    // see poller_pending.
    event = CreateEventW(NULL, TRUE, FALSE, NULL);
    if (!event) return win_failed();
    atomic_store(&s->event, event);
  }
  // The call is made on the thread that waits, which has nothing else to
  // do and is not kept long.
  if (!s->wait && !RegisterWaitForSingleObject(&s->wait, event, sock_event, s, INFINITE, WT_EXECUTEINWAITTHREAD)) {
    s->wait = NULL;
    return win_failed();
  }
  // This also makes the socket non-blocking. Closing the socket ends it.
  if (WSAEventSelect((SOCKET)fd, event, FD_READ | FD_WRITE | FD_ACCEPT | FD_CONNECT | FD_CLOSE) != 0) return win_sock_failed();
  return 0;
}

// The system's sockets are asked for when the program starts: see
// ard_rt_init.
static int poller_start(void) { return 0; }

#else

static void *poller_main(void *arg) {
  (void)arg;
  poll_event events[64];
  for (;;) {
    int n = poller_wait(poller_fd, events, 64);
    if (n < 0) {
      if (errno == EINTR) continue;
      ard_panic_cstr("waiting for sockets failed");
    }
    poller_report(events, n);
  }
  return NULL;
}

// poller_start makes the poller the first time a socket is opened.
static int poller_start(void) {
  int err = 0;
  pthread_mutex_lock(&socks_lock);
  if (poller_fd < 0) {
    int fd = poller_make();
    pthread_t thread;
    if (fd < 0) {
      err = errno;
    } else {
      poller_fd = fd;
      err = pthread_create(&thread, NULL, poller_main, NULL);
      if (err) {
        poller_fd = -1;
        close(fd);
      } else {
        pthread_detach(thread);
      }
    }
  }
  pthread_mutex_unlock(&socks_lock);
  return err;
}

#endif

static void sock_put(sock *s) {
  if (atomic_fetch_sub(&s->refs, 1) != 1) return;
  // Closing the descriptor also ends the poller's interest in it.
  sock_close(s->fd);
  net_sent();
  uint32_t generation = (atomic_load(&s->generation) + 1) & 0x7fffffff;
  atomic_store(&s->generation, generation ? generation : 1);
  pthread_mutex_lock(&socks_lock);
  s->next_free = sock_free;
  sock_free = s;
  pthread_mutex_unlock(&socks_lock);
}

// sock_get returns the open socket a handle names, held until sock_put, or
// NULL if the handle is not one or its socket has been closed.
static sock *sock_get(int64_t handle) {
  if (handle <= 0) return NULL;
  uint32_t index = (uint32_t)handle, generation = (uint32_t)(handle >> 32);
  if (index >= atomic_load(&sock_slots)) return NULL;
  sock *s = &atomic_load(&sock_chunks[index / SOCK_CHUNK])[index % SOCK_CHUNK];
  int32_t refs = atomic_load(&s->refs);
  do {
    if (refs <= 0) return NULL;
  } while (!atomic_compare_exchange_weak(&s->refs, &refs, refs + 1));
  // Looked at with the socket held, so the slot cannot be given out again
  // in between.
  if (atomic_load(&s->generation) != generation || atomic_load(&s->closing)) {
    sock_put(s);
    return NULL;
  }
  return s;
}

// sock_slot returns a slot that holds no socket, or NULL when the table is
// full.
static sock *sock_slot(void) {
  pthread_mutex_lock(&socks_lock);
  sock *s = sock_free;
  if (s) {
    sock_free = s->next_free;
  } else {
    uint32_t index = atomic_load(&sock_slots);
    sock *chunk = NULL;
    if (index % SOCK_CHUNK != 0) {
      chunk = atomic_load(&sock_chunks[index / SOCK_CHUNK]);
    } else if (index / SOCK_CHUNK < SOCK_CHUNKS && (chunk = calloc(SOCK_CHUNK, sizeof *chunk))) {
      atomic_store(&sock_chunks[index / SOCK_CHUNK], chunk);
    }
    if (chunk) {
      s = &chunk[index % SOCK_CHUNK];
      s->index = index;
      atomic_store(&s->generation, 1);
      atomic_store(&sock_slots, index + 1);
    }
  }
  pthread_mutex_unlock(&socks_lock);
  return s;
}

// sock_shut ends a socket the caller holds: calls waiting on it return, and
// calls made from now on are refused. It returns 0 if the socket was ended
// already.
static int sock_shut(sock *s) {
  uint8_t closing = 0;
  if (!atomic_compare_exchange_strong(&s->closing, &closing, 1)) return 0;
  for (int mode = IO_READ; mode <= IO_WRITE; mode++) {
    fiber *f = io_unblock(s, mode);
    if (!f) continue;
    ready(f);
    atomic_fetch_sub(&sleeping, 1);
  }
  if (s->path) {
    // Left there, the path could not be listened at again.
    struct stat there;
    if (lstat(s->path, &there) == 0 && (uint64_t)there.st_dev == s->path_device && (uint64_t)there.st_ino == s->path_inode) unlink(s->path);
    free(s->path);
    s->path = NULL;
  }
  sock_put(s); // it is no longer open
  return 1;
}

// sock_open takes over a descriptor: it makes it non-blocking, gives it a
// slot, and has the poller watch it. The socket comes back held, as from
// sock_get, with its handle in *handle. On failure the descriptor is closed
// and *handle is the error.
static sock *sock_open(int fd, int64_t *handle) {
  int err = poller_start();
#ifdef _WIN32
  // Being watched is what makes a socket non-blocking here.
  if (!err) win_sock_prepare(fd);
#else
  int flags = err ? -1 : fcntl(fd, F_GETFL);
  if (!err && (flags < 0 || fcntl(fd, F_SETFL, flags | O_NONBLOCK) < 0 || fcntl(fd, F_SETFD, FD_CLOEXEC) < 0))
    err = errno;
  if (!err && sock_prepare(fd) < 0) err = errno;
#endif
  sock *s = err ? NULL : sock_slot();
  if (!s) {
    sock_close(fd);
    *handle = err ? io_error(err) : NET_TOO_MANY;
    return NULL;
  }
#ifdef _WIN32
  atomic_store(&s->refused, 0);
#endif
  s->fd = fd;
  s->family = 0;
  s->path = NULL;
  atomic_store(&s->closing, 0);
  atomic_store(&s->waiting[IO_READ], 0);
  atomic_store(&s->waiting[IO_WRITE], 0);
  // Open, and held by the caller.
  atomic_store(&s->refs, 2);
  if (poller_watch(poller_fd, fd, s) < 0) {
    *handle = io_error(errno);
    sock_shut(s);
    sock_put(s);
    return NULL;
  }
  *handle = (int64_t)atomic_load(&s->generation) << 32 | s->index;
  return s;
}

static void unlock_spin(void *lock) { spin_unlock(lock); }

static void io_take(sock *s, int mode) {
  io_turn *t = &s->turn[mode];
  spin_lock(&t->lock);
  if (!t->taken) {
    t->taken = 1;
    spin_unlock(&t->lock);
    return;
  }
  fiber *f = self()->current;
  f->next = NULL;
  if (t->last) t->last->next = f;
  else t->first = f;
  t->last = f;
  // Resumed by io_give, which hands the turn over.
  park(unlock_spin, &t->lock);
}

static void io_give(sock *s, int mode) {
  io_turn *t = &s->turn[mode];
  spin_lock(&t->lock);
  fiber *f = t->first;
  if (f) {
    t->first = f->next;
    if (!t->first) t->last = NULL;
  } else {
    t->taken = 0;
  }
  spin_unlock(&t->lock);
  if (f) ready(f);
}

typedef struct io_parked {
  _Atomic uintptr_t *slot;
  fiber *f;
  timer *until; // NULL for a wait with no limit
} io_parked;

// io_commit runs once the waiting fiber's stack is no longer in use, and
// only then lets the poller see the fiber, and the timer thread its timer.
static void io_commit(void *arg) {
  // On the fiber's stack, so it is read before the fiber can be resumed.
  io_parked parked = *(io_parked *)arg;
  // The timer is started under the lock that the timer thread takes it
  // out under, so the thread never finds a timer whose fiber is not yet
  // where it waits.
  if (parked.until) pthread_mutex_lock(&timers_lock);
  uintptr_t state = 0;
  if (atomic_compare_exchange_strong(parked.slot, &state, (uintptr_t)parked.f)) {
    if (parked.until) timers_add(parked.until);
  } else {
    // The report came while the fiber was being parked.
    atomic_store(parked.slot, 0);
    ready(parked.f);
    atomic_fetch_sub(&sleeping, 1);
  }
  if (parked.until) pthread_mutex_unlock(&timers_lock);
}

// io_deadline turns how long a call may wait into the time on the clock it
// has until, or 0 for a call that may wait for good, which a time below 0
// asks for.
static uint64_t io_deadline(int64_t timeout) {
  if (timeout < 0) return 0;
  uint64_t until = now_ns() + (uint64_t)timeout;
  return until ? until : 1;
}

// io_wait returns when the socket may be ready. The caller holds the turn
// for mode, tries its call again, and waits again if there was nothing to
// do after all. With a time to wait until, it returns 1 once that time has
// come and the socket is still not ready.
static int io_wait(sock *s, int mode, uint64_t until) {
  _Atomic uintptr_t *slot = &s->waiting[mode];
  uintptr_t state = IO_READY;
  if (atomic_compare_exchange_strong(slot, &state, 0)) return 0;
  if (until && now_ns() >= until) return 1;
  timer limit = {.at = until, .f = self()->current, .slot = slot, .index = -1};
  io_parked parked = {slot, limit.f, until ? &limit : NULL};
  // A fiber waiting for a socket is not deadlocked, as one asleep is not.
  atomic_fetch_add(&sleeping, 1);
  park(io_commit, &parked);
  if (until) {
    // The timer is on this stack, so it is out of the heap before this
    // returns.
    pthread_mutex_lock(&timers_lock);
    if (limit.index >= 0) timers_remove(&limit);
    pthread_mutex_unlock(&timers_lock);
  }
  // Cleared before the call is tried again, so a report that comes after
  // this is one the next wait sees. A report that came with the time's end
  // is still a report.
  return atomic_exchange(slot, 0) == IO_TIMED_OUT;
}

typedef struct lookup {
  const char *host, *port;
  struct addrinfo hints, *found;
  int code;
} lookup;

static void lookup_run(void *arg) {
  lookup *l = arg;
  l->code = getaddrinfo(l->host, l->port, &l->hints, &l->found);
}

// resolve turns "host:port" into addresses to bind or connect to. *any is
// set when no host was given. It returns 0 or an error.
static int64_t resolve(ard_str address, int to_listen, int kind, struct addrinfo **found, int *any) {
  char host[256], port[16];
  int64_t colon = address.len;
  while (colon > 0 && address.ptr[colon - 1] != ':') colon--;
  if (colon == 0) return NET_BAD_ADDRESS;
  const uint8_t *h = address.ptr;
  int64_t host_len = colon - 1, port_len = address.len - colon;
  if (host_len >= 2 && h[0] == '[' && h[host_len - 1] == ']') {
    h++;
    host_len -= 2;
  } else if (memchr(h, ':', (size_t)host_len)) {
    // An IPv6 address is written in brackets, to tell its colons from the
    // one before the port.
    return NET_BAD_ADDRESS;
  }
  if (host_len >= (int64_t)sizeof host || port_len == 0 || port_len >= (int64_t)sizeof port) return NET_BAD_ADDRESS;
  if (memchr(h, 0, (size_t)host_len) || memchr(address.ptr + colon, 0, (size_t)port_len)) return NET_BAD_ADDRESS;
  memcpy(host, h, (size_t)host_len);
  host[host_len] = 0;
  memcpy(port, address.ptr + colon, (size_t)port_len);
  port[port_len] = 0;

  lookup l = {.host = host_len ? host : NULL, .port = port};
  l.hints.ai_family = AF_UNSPEC;
  l.hints.ai_socktype = kind;
  l.hints.ai_flags = AI_NUMERICSERV | AI_NUMERICHOST | (to_listen ? AI_PASSIVE : 0);
  // A host given as numbers needs no lookup, and nothing waits for it.
  lookup_run(&l);
  if (l.code == EAI_NONAME && l.host) {
    l.hints.ai_flags &= ~AI_NUMERICHOST;
    blocking(lookup_run, &l);
  }
#ifdef EAI_SYSTEM
  if (l.code == EAI_SYSTEM) return io_error(errno);
#endif
  // The failure a program is most likely to show someone is said the same
  // way on every system.
  if (l.code == EAI_NONAME || l.code == EAI_SERVICE) return NET_UNKNOWN_NAME;
  if (l.code) return NET_LOOKUP - (l.code < 0 ? -l.code : l.code);
  *found = l.found;
  *any = !l.host;
  return 0;
}

static void no_delay(int fd) {
  // Small writes go out as they are made, not held back to be joined.
  int on = 1;
  setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &on, sizeof on);
}

// listen_on binds a socket to an address: one that takes connections, or
// with SOCK_DGRAM one that takes datagrams.
static int64_t listen_on(struct addrinfo *ai, int both_families) {
  int fd = socket(ai->ai_family, ai->ai_socktype, ai->ai_protocol);
  if (fd < 0) return io_error(errno);
  int on = 1, off = 0;
  int stream = ai->ai_socktype == SOCK_STREAM;
  // A port that was listened on a moment ago can be listened on again.
  // Datagrams are left alone: there the same would let two programs share
  // a port, and each get some of what is sent to it. Windows lets a port
  // be listened on again without being asked, and what it calls by this
  // name would let two programs listen on it at once.
#ifndef _WIN32
  if (stream && ai->ai_family != AF_UNIX) setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &on, sizeof on);
#endif
  (void)on;
  if (both_families) setsockopt(fd, IPPROTO_IPV6, IPV6_V6ONLY, &off, sizeof off);
  if (bind(fd, ai->ai_addr, ai->ai_addrlen) < 0) {
    int err = errno;
    sock_close(fd);
    return io_error(err);
  }
  // Binding to a path made a file there, which goes when the socket does.
  char *path = ai->ai_family == AF_UNIX ? xstrdup(((struct sockaddr_un *)ai->ai_addr)->sun_path) : NULL;
  int64_t handle = 0;
  sock *s = NULL;
  if (stream && listen(fd, SOMAXCONN) < 0) {
    handle = io_error(errno);
    sock_close(fd);
  } else {
    s = sock_open(fd, &handle);
  }
  if (!s) {
    if (path) unlink(path);
    free(path);
    return handle;
  }
  s->family = ai->ai_family;
  struct stat made;
  if (path && lstat(path, &made) == 0) {
    s->path_device = (uint64_t)made.st_dev;
    s->path_inode = (uint64_t)made.st_ino;
    s->path = path;
  } else {
    free(path);
  }
  sock_put(s);
  return handle;
}

// bind_to binds a socket of one kind to "host:port".
static int64_t bind_to(ard_str address, int kind) {
  struct addrinfo *found;
  int any;
  int64_t result = resolve(address, 1, kind, &found, &any);
  if (result) return result;
  result = io_error(EADDRNOTAVAIL);
  // With no host given, an IPv6 socket that also takes IPv4 is tried
  // first, so the port is listened on for both.
  for (int pass = 0; pass < 2 && result < 0; pass++) {
    for (struct addrinfo *ai = found; ai && result < 0; ai = ai->ai_next) {
      int v6 = ai->ai_family == AF_INET6;
      if (any ? v6 != (pass == 0) : pass != 0) continue;
      result = listen_on(ai, any && v6);
    }
  }
  freeaddrinfo(found);
  return result;
}

int64_t ard_net_listen(ard_str address) { return bind_to(address, SOCK_STREAM); }
int64_t ard_net_bind_udp(ard_str address) { return bind_to(address, SOCK_DGRAM); }

// at_path fills in the address of a socket that is a file, and an
// addrinfo that leads to it. It returns 0 or an error.
static int64_t at_path(ard_str path, struct sockaddr_un *addr, struct addrinfo *ai) {
  memset(addr, 0, sizeof *addr);
  memset(ai, 0, sizeof *ai);
  if (path.len == 0) return io_error(ENOENT);
  if (path.len >= (int64_t)sizeof addr->sun_path) return io_error(ENAMETOOLONG);
  if (memchr(path.ptr, 0, (size_t)path.len)) return io_error(EINVAL);
  addr->sun_family = AF_UNIX;
  memcpy(addr->sun_path, path.ptr, (size_t)path.len);
  ai->ai_family = AF_UNIX;
  ai->ai_socktype = SOCK_STREAM;
  ai->ai_addr = (struct sockaddr *)addr;
  ai->ai_addrlen = (socklen_t)(offsetof(struct sockaddr_un, sun_path) + (size_t)path.len + 1);
  return 0;
}

int64_t ard_net_listen_unix(ard_str path) {
  struct sockaddr_un addr;
  struct addrinfo ai;
  int64_t result = at_path(path, &addr, &ai);
  return result ? result : listen_on(&ai, 0);
}

static int64_t dial_to(struct addrinfo *ai, uint64_t until) {
  int fd = socket(ai->ai_family, ai->ai_socktype, ai->ai_protocol);
  if (fd < 0) return io_error(errno);
  int64_t handle;
  sock *s = sock_open(fd, &handle);
  if (!s) return handle;
  int err = 0;
  int refused, why;
  for (;;) {
    refused = connect(fd, ai->ai_addr, ai->ai_addrlen) < 0;
    why = errno;
    if (!refused || why != EAGAIN) break;
    // Said only of a socket that is a file, when too many are already
    // waiting to be accepted. Nothing reports when there is room again,
    // so it is tried again in a while.
    if (until && now_ns() >= until) {
      sock_shut(s);
      sock_put(s);
      return NET_TIMED_OUT;
    }
    ard_sleep(1000000);
  }
  net_sent();
  if (refused) {
    if (why != EINPROGRESS && why != EINTR) err = why;
    // The connection is made, or has failed, when the socket can be
    // written. A wait can end early, so each is checked.
    int64_t timed_out = 0;
    while (!err) {
      if (io_wait(s, IO_WRITE, until)) {
        timed_out = NET_TIMED_OUT;
        break;
      }
      socklen_t size = sizeof err;
#ifdef _WIN32
      // Told to the socket's event, and not always kept by the socket
      // for being asked after.
      int refusal = atomic_load(&s->refused);
      if (refusal) {
        err = win_errno((DWORD)refusal);
        break;
      }
#endif
      if (getsockopt(fd, SOL_SOCKET, SO_ERROR, &err, &size) < 0) err = errno;
      if (err) break;
      struct sockaddr_storage peer;
      size = sizeof peer;
      if (getpeername(fd, (struct sockaddr *)&peer, &size) == 0) break;
      if (errno != ENOTCONN) err = errno;
    }
    if (timed_out) {
      sock_shut(s);
      sock_put(s);
      return timed_out;
    }
  }
  if (err) {
    sock_shut(s);
    sock_put(s);
    return io_error(err);
  }
  no_delay(fd);
  sock_put(s);
  return handle;
}

int64_t ard_net_dial(ard_str address, int64_t timeout) {
  uint64_t until = io_deadline(timeout);
  struct addrinfo *found;
  int any;
  int64_t result = resolve(address, 0, SOCK_STREAM, &found, &any);
  if (result) return result;
  result = io_error(EADDRNOTAVAIL);
  // The time is for all the addresses together.
  for (struct addrinfo *ai = found; ai && result < 0 && result != NET_TIMED_OUT; ai = ai->ai_next)
    result = dial_to(ai, until);
  freeaddrinfo(found);
  return result;
}

int64_t ard_net_dial_unix(ard_str path, int64_t timeout) {
  uint64_t until = io_deadline(timeout);
  struct sockaddr_un addr;
  struct addrinfo ai;
  int64_t result = at_path(path, &addr, &ai);
  return result ? result : dial_to(&ai, until);
}

int64_t ard_net_accept(int64_t handle, int64_t timeout) {
  sock *s = sock_get(handle);
  if (!s) return NET_CLOSED;
  uint64_t until = io_deadline(timeout);
  int64_t result;
  io_take(s, IO_READ);
  for (;;) {
    if (atomic_load(&s->closing)) {
      result = NET_CLOSED;
      break;
    }
#ifdef _WIN32
    // A connection is taken only once the system has said that there is
    // one, and it says so again after each one taken while more wait. Wine
    // goes on to report a connection that was taken before it got round to
    // reporting it, and after a report says no more until a connection is
    // taken: a listener that was then asked and had none was never heard
    // from again. So a listener asked with no time to wait has only the
    // connections it has been told of.
    if (io_wait(s, IO_READ, until)) {
      result = NET_TIMED_OUT;
      break;
    }
    if (atomic_load(&s->closing)) continue;
#endif
    int fd = accept(s->fd, NULL, NULL);
    if (fd >= 0) {
      sock *conn = sock_open(fd, &result);
      if (conn) {
        no_delay(fd);
        sock_put(conn);
      }
      break;
    }
    // A connection that was dropped while it waited is not the listener's
    // failure.
    if (errno == EINTR || errno == ECONNABORTED) continue;
    if (errno == EAGAIN || errno == EWOULDBLOCK) {
#ifdef _WIN32
      // The report was of nothing. The next is waited for above, and once:
      // waited for here as well, it would be used up before anything was
      // taken for it, and the system makes no other until something is.
      continue;
#else
      if (!io_wait(s, IO_READ, until)) continue;
      result = NET_TIMED_OUT;
      break;
#endif
    }
    result = io_error(errno);
    break;
  }
  io_give(s, IO_READ);
  sock_put(s);
  return result;
}

ard_list ard_net_read(int64_t handle, int64_t max, int64_t timeout) {
  ard_list bytes = {NULL, 0, 0};
  int64_t status = 0;
  uint64_t until = io_deadline(timeout);
  sock *s = max > 0 ? sock_get(handle) : NULL;
  if (!s) {
    self()->current->io_status = max > 0 ? NET_CLOSED : io_error(EINVAL);
    return bytes;
  }
  if (max > READ_MAX) max = READ_MAX;
  io_take(s, IO_READ);
  for (;;) {
    if (atomic_load(&s->closing)) {
      status = NET_CLOSED;
      break;
    }
    // Read into the worker's buffer, so that the list made is as long as
    // what arrived and no longer. The fiber stays on this worker until the
    // bytes are copied out.
    worker *w = self();
    if (w->io_buffer_size < (size_t)max) {
      free(w->io_buffer);
      w->io_buffer = malloc((size_t)max);
      if (!w->io_buffer) ard_panic_cstr("out of memory");
      w->io_buffer_size = (size_t)max;
    }
    ssize_t n = recv(s->fd, w->io_buffer, (size_t)max, 0);
    if (n >= 0) {
      if (n > 0) {
        bytes = ard_list_make((int64_t)n, (int64_t)n, 1, 1);
        // Making the list may have stopped for a collection, but not moved
        // the fiber, so the buffer is still this worker's.
        memcpy(bytes.ptr, w->io_buffer, (size_t)n);
      }
      break;
    }
    if (errno == EINTR) continue;
    if (errno == EAGAIN || errno == EWOULDBLOCK) {
      if (!io_wait(s, IO_READ, until)) continue;
      status = NET_TIMED_OUT;
      break;
    }
    status = io_error(errno);
    break;
  }
  io_give(s, IO_READ);
  sock_put(s);
  self()->current->io_status = status;
  return bytes;
}

int64_t ard_net_write(int64_t handle, ard_list data, int64_t timeout) {
  sock *s = sock_get(handle);
  if (!s) return NET_CLOSED;
  uint64_t until = io_deadline(timeout);
  int64_t status = 0;
  const uint8_t *p = data.ptr;
  int64_t left = data.len;
  io_take(s, IO_WRITE);
  while (left > 0) {
    if (atomic_load(&s->closing)) {
      status = NET_CLOSED;
      break;
    }
    ssize_t n = send(s->fd, p, (size_t)(left < SEND_MOST ? left : SEND_MOST), SEND_FLAGS);
    if (n >= 0) {
      net_sent();
      p += n;
      left -= n;
      continue;
    }
    if (errno == EINTR) continue;
    if (errno == EAGAIN || errno == EWOULDBLOCK) {
      if (!io_wait(s, IO_WRITE, until)) continue;
      status = NET_TIMED_OUT;
      break;
    }
    status = io_error(errno);
    break;
  }
  io_give(s, IO_WRITE);
  sock_put(s);
  return status;
}

int64_t ard_net_close(int64_t handle) {
  sock *s = sock_get(handle);
  if (!s) return NET_CLOSED;
  int64_t status = sock_shut(s) ? 0 : NET_CLOSED;
  sock_put(s);
  return status;
}

// as_v6 writes an IPv4 address the way a socket that takes both families
// is given one: as the IPv6 address that stands for it.
static void as_v6(const struct sockaddr_in *from, struct sockaddr_in6 *to) {
  memset(to, 0, sizeof *to);
  to->sin6_family = AF_INET6;
  to->sin6_port = from->sin_port;
  to->sin6_addr.s6_addr[10] = to->sin6_addr.s6_addr[11] = 0xff;
  memcpy(&to->sin6_addr.s6_addr[12], &from->sin_addr, 4);
}

int64_t ard_net_send_to(int64_t handle, ard_list data, ard_str address, int64_t timeout) {
  uint64_t until = io_deadline(timeout);
  struct addrinfo *found;
  int any;
  int64_t status = resolve(address, 0, SOCK_DGRAM, &found, &any);
  if (status) return status;
  sock *s = sock_get(handle);
  if (!s) {
    freeaddrinfo(found);
    return NET_CLOSED;
  }
  // The first address the socket can send to.
  struct sockaddr_in6 mapped;
  const struct sockaddr *to = NULL;
  socklen_t to_size = 0;
  for (struct addrinfo *ai = found; ai && !to; ai = ai->ai_next) {
    if (ai->ai_family == s->family) {
      to = ai->ai_addr;
      to_size = ai->ai_addrlen;
    } else if (ai->ai_family == AF_INET && s->family == AF_INET6) {
      as_v6((const struct sockaddr_in *)ai->ai_addr, &mapped);
      to = (const struct sockaddr *)&mapped;
      to_size = sizeof mapped;
    }
  }
  status = to ? 0 : io_error(EAFNOSUPPORT);
  if (to) io_take(s, IO_WRITE);
  while (to) {
    if (atomic_load(&s->closing)) {
      status = NET_CLOSED;
      break;
    }
    // A datagram goes whole or not at all.
    ssize_t n = sendto(s->fd, data.ptr, (size_t)data.len, SEND_FLAGS, to, to_size);
    if (n >= 0) {
      net_sent();
      break;
    }
    if (errno == EINTR) continue;
    if (errno == EAGAIN || errno == EWOULDBLOCK || errno == ENOBUFS) {
      if (!io_wait(s, IO_WRITE, until)) continue;
      status = NET_TIMED_OUT;
      break;
    }
    status = io_error(errno);
    break;
  }
  if (to) io_give(s, IO_WRITE);
  sock_put(s);
  freeaddrinfo(found);
  return status;
}

ard_list ard_net_receive(int64_t handle, int64_t max, int64_t timeout) {
  ard_list bytes = {NULL, 0, 0};
  int64_t status = 0;
  uint64_t until = io_deadline(timeout);
  fiber *f = self()->current;
  f->io_from_size = 0;
  sock *s = max > 0 ? sock_get(handle) : NULL;
  if (!s) {
    f->io_status = max > 0 ? NET_CLOSED : io_error(EINVAL);
    return bytes;
  }
  if (max > READ_MAX) max = READ_MAX;
  io_take(s, IO_READ);
  for (;;) {
    if (atomic_load(&s->closing)) {
      status = NET_CLOSED;
      break;
    }
    worker *w = self();
    if (w->io_buffer_size < (size_t)max) {
      free(w->io_buffer);
      w->io_buffer = malloc((size_t)max);
      if (!w->io_buffer) ard_panic_cstr("out of memory");
      w->io_buffer_size = (size_t)max;
    }
    struct sockaddr_storage from;
    socklen_t from_size = sizeof from;
    ssize_t n = recvfrom(s->fd, w->io_buffer, (size_t)max, 0, (struct sockaddr *)&from, &from_size);
    if (n >= 0) {
      if (from_size <= sizeof f->io_from) {
        memcpy(f->io_from, &from, from_size);
        f->io_from_size = (uint8_t)from_size;
      }
      if (n > 0) {
        bytes = ard_list_make((int64_t)n, (int64_t)n, 1, 1);
        memcpy(bytes.ptr, w->io_buffer, (size_t)n);
      }
      break;
    }
    if (errno == EINTR) continue;
    if (errno == EAGAIN || errno == EWOULDBLOCK) {
      if (!io_wait(s, IO_READ, until)) continue;
      status = NET_TIMED_OUT;
      break;
    }
    status = io_error(errno);
    break;
  }
  io_give(s, IO_READ);
  sock_put(s);
  self()->current->io_status = status;
  return bytes;
}

// address_text writes an address as "host:port", with an IPv6 host in
// brackets, or as the path of a socket that is a file.
static ard_str address_text(const struct sockaddr *sa, socklen_t size) {
  ard_str none = {(const uint8_t *)"", 0};
  if (sa->sa_family == AF_UNIX) {
    const struct sockaddr_un *un = (const struct sockaddr_un *)sa;
    size_t most = size > offsetof(struct sockaddr_un, sun_path) ? size - offsetof(struct sockaddr_un, sun_path) : 0;
    return str_new(un->sun_path, (int64_t)strnlen(un->sun_path, most));
  }
  struct sockaddr_in plain;
  if (sa->sa_family == AF_INET6) {
    // An IPv4 address that came through a socket for both families reads
    // as the IPv4 address it is.
    const struct sockaddr_in6 *v6 = (const struct sockaddr_in6 *)sa;
    if (IN6_IS_ADDR_V4MAPPED(&v6->sin6_addr)) {
      memset(&plain, 0, sizeof plain);
      plain.sin_family = AF_INET;
      plain.sin_port = v6->sin6_port;
      memcpy(&plain.sin_addr, &v6->sin6_addr.s6_addr[12], 4);
      sa = (const struct sockaddr *)&plain;
      size = sizeof plain;
    }
  }
  char host[NI_MAXHOST], port[NI_MAXSERV], text[NI_MAXHOST + NI_MAXSERV + 4];
  if (getnameinfo(sa, size, host, sizeof host, port, sizeof port, NI_NUMERICHOST | NI_NUMERICSERV) != 0) return none;
  snprintf(text, sizeof text, sa->sa_family == AF_INET6 ? "[%s]:%s" : "%s:%s", host, port);
  return str_cstr(text);
}

ard_str ard_net_sender(void) {
  fiber *f = self()->current;
  if (!f->io_from_size) return (ard_str){(const uint8_t *)"", 0};
  struct sockaddr_storage from;
  memset(&from, 0, sizeof from);
  memcpy(&from, f->io_from, f->io_from_size);
  return address_text((const struct sockaddr *)&from, f->io_from_size);
}

static ard_str sock_address(int64_t handle, int peer) {
  ard_str none = {(const uint8_t *)"", 0};
  sock *s = sock_get(handle);
  if (!s) return none;
  struct sockaddr_storage addr;
  memset(&addr, 0, sizeof addr);
  socklen_t size = sizeof addr;
  struct sockaddr *sa = (struct sockaddr *)&addr;
  int failed = peer ? getpeername(s->fd, sa, &size) : getsockname(s->fd, sa, &size);
  sock_put(s);
  return failed ? none : address_text(sa, size);
}

ard_str ard_net_address(int64_t handle) { return sock_address(handle, 0); }
ard_str ard_net_peer(int64_t handle) { return sock_address(handle, 1); }

#else

// The poller is written for one system at a time. Until this one has its
// own, every call says so.
int64_t ard_net_listen(ard_str address) {
  (void)address;
  return NET_UNSUPPORTED;
}

int64_t ard_net_dial(ard_str address, int64_t timeout) {
  (void)address;
  (void)timeout;
  return NET_UNSUPPORTED;
}

int64_t ard_net_accept(int64_t handle, int64_t timeout) {
  (void)handle;
  (void)timeout;
  return NET_UNSUPPORTED;
}

int64_t ard_net_listen_unix(ard_str path) {
  (void)path;
  return NET_UNSUPPORTED;
}

int64_t ard_net_dial_unix(ard_str path, int64_t timeout) {
  (void)path;
  (void)timeout;
  return NET_UNSUPPORTED;
}

int64_t ard_net_bind_udp(ard_str address) {
  (void)address;
  return NET_UNSUPPORTED;
}

int64_t ard_net_send_to(int64_t handle, ard_list data, ard_str address, int64_t timeout) {
  (void)handle;
  (void)data;
  (void)address;
  (void)timeout;
  return NET_UNSUPPORTED;
}

ard_list ard_net_receive(int64_t handle, int64_t max, int64_t timeout) {
  (void)handle;
  (void)max;
  (void)timeout;
  self()->current->io_status = NET_UNSUPPORTED;
  return (ard_list){NULL, 0, 0};
}

ard_str ard_net_sender(void) { return (ard_str){(const uint8_t *)"", 0}; }

ard_list ard_net_read(int64_t handle, int64_t max, int64_t timeout) {
  (void)handle;
  (void)max;
  (void)timeout;
  self()->current->io_status = NET_UNSUPPORTED;
  return (ard_list){NULL, 0, 0};
}

int64_t ard_net_write(int64_t handle, ard_list data, int64_t timeout) {
  (void)handle;
  (void)data;
  (void)timeout;
  return NET_UNSUPPORTED;
}

int64_t ard_net_close(int64_t handle) {
  (void)handle;
  return NET_UNSUPPORTED;
}

ard_str ard_net_address(int64_t handle) {
  (void)handle;
  return (ard_str){(const uint8_t *)"", 0};
}

ard_str ard_net_peer(int64_t handle) {
  (void)handle;
  return (ard_str){(const uint8_t *)"", 0};
}

#endif

// ---------------------------------------------------------------------------
// Calls that block
//
// A call into the system that may take a while, such as reading a file,
// holds up the thread that makes it. It is made on the worker's own thread
// when the fibers the worker would have run can still be run by another: a
// program with one fiber has none, and otherwise one worker at least is
// kept from blocking, so that it is there to take them. A call that may not
// block here is given to a spare thread, which runs no fibers, and its
// fiber waits for it as it would for a channel.
// ---------------------------------------------------------------------------

// The most spare threads that run calls at once. Further calls wait their
// turn.
#define SPARE_THREADS 256
// How long a spare thread waits for a call before it ends.
#define SPARE_IDLE_SECONDS 10

typedef struct job {
  void (*call)(void *);
  void *arg;
  fiber *f;
  struct job *next;
} job;

static pthread_mutex_t jobs_lock = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t jobs_added = PTHREAD_COND_INITIALIZER;
static job *jobs_head, *jobs_tail;
// Calls waiting for a thread, threads there are, and threads waiting for a
// call. All three are guarded by jobs_lock.
static int jobs_queued, spare_threads, spare_idle;
// The workers that are making a call on their own thread.
static _Atomic int blocked_workers;

static void *spare_main(void *arg) {
  (void)arg;
  pthread_mutex_lock(&jobs_lock);
  for (;;) {
    while (!jobs_head) {
      struct timespec until;
      clock_gettime(CLOCK_REALTIME, &until);
      until.tv_sec += SPARE_IDLE_SECONDS;
      spare_idle++;
      int timed_out = pthread_cond_timedwait(&jobs_added, &jobs_lock, &until) == ETIMEDOUT;
      spare_idle--;
      if (timed_out && !jobs_head) {
        spare_threads--;
        pthread_mutex_unlock(&jobs_lock);
        return NULL;
      }
    }
    job *j = jobs_head;
    jobs_head = j->next;
    if (!jobs_head) jobs_tail = NULL;
    jobs_queued--;
    pthread_mutex_unlock(&jobs_lock);

    // The job is on its fiber's stack, which is the fiber's again as soon
    // as the fiber is queued.
    fiber *f = j->f;
    j->call(j->arg);
    // Queued before the count goes down, as a fiber that slept is.
    shared_put(f, f, 1);
    atomic_fetch_sub(&sleeping, 1);
    wake_one();

    pthread_mutex_lock(&jobs_lock);
  }
}

// submit_job runs once the fiber that waits for the job has left its stack.
static void submit_job(void *arg) {
  job *j = arg;
  pthread_mutex_lock(&jobs_lock);
  if (jobs_tail) jobs_tail->next = j;
  else jobs_head = j;
  jobs_tail = j;
  jobs_queued++;
  // A thread is started for a call that no waiting thread is free to take,
  // so that a call never waits behind another while threads may be had.
  if (jobs_queued > spare_idle && spare_threads < SPARE_THREADS) {
    pthread_t thread;
    if (pthread_create(&thread, NULL, spare_main, NULL) == 0) {
      pthread_detach(thread);
      spare_threads++;
    } else if (spare_threads == 0) {
      ard_panic_cstr("could not start a thread");
    }
  }
  pthread_cond_signal(&jobs_added);
  pthread_mutex_unlock(&jobs_lock);
}

// offload_call runs a call that may block and returns when it is done. The
// call may run on another thread, and on either it runs while a collection
// may: it must not allocate, and what it reads and writes must be kept
// alive by the stack of the fiber that waits for it.
//
// A call that may take as long as someone else likes, such as waiting for
// a line of input, is never made on the thread of a worker that has other
// fibers to run: the worker would be lost for that long.
static void offload_call_counted(void (*call)(void *), void *arg, int for_long);

static void offload_call(void (*call)(void *), void *arg, int for_long) {
  // A virtual clock stands still while a call is being made: the call takes
  // the time it takes.
  atomic_fetch_add(&calls_out, 1);
  offload_call_counted(call, arg, for_long);
  atomic_fetch_sub(&calls_out, 1);
}

// step_aside puts a fiber that has stopped at the back of the queue every
// worker takes from.
static void step_aside(void *arg) {
  fiber *f = arg;
  shared_put(f, f, 1);
  wake_one();
}

static void offload_call_counted(void (*call)(void *), void *arg, int for_long) {
  worker *w = self();
  // With one fiber there is nothing else to run. Otherwise the last worker
  // that is not in a call stays out of one.
  // Worker 0 of a program that imports C has no other fiber to run.
  int here = !atomic_load(&threads_started) || (hold_main && w == &workers[0]);
  if (!here && !for_long) {
    if (atomic_fetch_add(&blocked_workers, 1) < atomic_load(&nstarted) - 1) here = 1;
    else atomic_fetch_sub(&blocked_workers, 1);
  }
  if (here) {
    // What this worker has queued is for the others to take meanwhile.
    if (run_len(w) > 0) wake_one();
    blocking(call, arg);
    if (hold_main && w == &workers[0]) return;
    if (atomic_load(&threads_started)) {
      atomic_fetch_sub(&blocked_workers, 1);
      // A call made here comes straight back to the fiber that made it. A
      // fiber that makes one call after another would then keep its worker
      // for as long as it liked, and with every worker kept so, a fiber
      // made ready by a timer or the poller would never run. So when one
      // is waiting for a worker, this fiber goes to the back of the queue.
      if (atomic_load_explicit(&shared_len, memory_order_relaxed) > 0) park(step_aside, w->current);
    }
    return;
  }
  job j = {call, arg, w->current, NULL};
  // A fiber waiting for a call is not deadlocked, as one asleep is not.
  atomic_fetch_add(&sleeping, 1);
  park(submit_job, &j);
}

static void offload(void (*call)(void *), void *arg) { offload_call(call, arg, 0); }
static void offload_long(void (*call)(void *), void *arg) { offload_call(call, arg, 1); }

// ---------------------------------------------------------------------------
// Files
//
// Every call here names a file by its path and is done when it returns.
// ---------------------------------------------------------------------------

// c_path copies a path into a buffer of PATH_MAX bytes as the string the
// system takes. It returns 0 or the error.
static int c_path(ard_str path, char *out) {
  if (path.len == 0) return ENOENT;
  if (path.len >= PATH_MAX) return ENAMETOOLONG;
  if (memchr(path.ptr, 0, (size_t)path.len)) return EINVAL;
  memcpy(out, path.ptr, (size_t)path.len);
  out[path.len] = 0;
  return 0;
}

// What comes between the names in a path. Windows takes its own as well as
// everyone's.
#ifdef _WIN32
#define is_separator(c) ((c) == '/' || (c) == '\\')
#else
#define is_separator(c) ((c) == '/')
#endif

static int open_retrying(const char *path, int flags, mode_t mode) {
  for (;;) {
    int fd = open(path, flags | O_CLOEXEC, mode);
    if (fd >= 0 || errno != EINTR) return fd;
  }
}

// write_all writes every byte. It returns 0 or the error.
static int write_all(int fd, const uint8_t *data, size_t len) {
  while (len > 0) {
    ssize_t n = write(fd, data, len);
    if (n < 0) {
      if (errno == EINTR) continue;
      return errno;
    }
    data += n;
    len -= (size_t)n;
  }
  return 0;
}

// A whole file is read in steps, because the fiber has to allocate the
// room between them and the steps may not: the first opens the file and
// says how large it seems to be, and each one after fills the room there
// is. The file is closed by the step that reaches its end or fails.
typedef struct file_read {
  const char *path;
  int fd;
  uint8_t *data;
  size_t len, cap;
  size_t size; // what the system said, which may be wrong or nothing
  int done, err;
} file_read;

static void file_read_step(void *arg) {
  file_read *r = arg;
  if (r->fd < 0) {
    r->fd = open_retrying(r->path, O_RDONLY, 0);
    if (r->fd < 0) {
      r->err = errno;
      return;
    }
    struct stat st;
    if (fstat(r->fd, &st) == 0) {
      if (S_ISDIR(st.st_mode)) r->err = EISDIR;
      else if (S_ISREG(st.st_mode) && st.st_size > 0) r->size = (size_t)st.st_size;
    }
  } else {
    while (r->len < r->cap) {
      ssize_t n = read(r->fd, r->data + r->len, r->cap - r->len);
      if (n < 0) {
        if (errno == EINTR) continue;
        r->err = errno;
        break;
      }
      if (n == 0) {
        r->done = 1;
        break;
      }
      r->len += (size_t)n;
    }
  }
  if (r->done || r->err) {
    close(r->fd);
    r->fd = -1;
  }
}

// read_file returns the bytes of a file in storage of at least *cap bytes,
// or NULL for a file that is empty or could not be read, with the status
// left for ard_io_status.
static uint8_t *read_file(ard_str path, size_t *len, size_t *cap) {
  char name[PATH_MAX];
  file_read r = {.path = name, .fd = -1};
  *len = *cap = 0;
  r.err = c_path(path, name);
  if (!r.err) offload(file_read_step, &r);
  // One byte more than the file's size lets the read that fills the room
  // also find the end.
  size_t want = r.size + 1;
  if (r.size == 0) want = 512;
  while (!r.err && !r.done) {
    uint8_t *grown = alloc_bytes(want);
    if (r.len > 0) memcpy(grown, r.data, r.len);
    if (r.data) release(r.data);
    r.data = grown;
    r.cap = want;
    offload(file_read_step, &r);
    want = r.cap * 2;
  }
  self()->current->io_status = r.err ? io_error(r.err) : 0;
  if (r.data && (r.err || r.len == 0)) {
    release(r.data);
    r.data = NULL;
  }
  if (r.err) return NULL;
  *len = r.len;
  *cap = r.data ? r.cap : 0;
  return r.data;
}

ard_list ard_fs_read(ard_str path) {
  size_t len, cap;
  uint8_t *data = read_file(path, &len, &cap);
  return (ard_list){data, (int64_t)len, (int64_t)cap};
}

// ascii says whether every byte is ASCII, eight at a time. The last eight
// are looked at again where the length is no multiple of eight.
static int ascii(const uint8_t *p, size_t len) {
  const uint64_t high = 0x8080808080808080ULL;
  uint64_t word, found = 0;
  if (len < sizeof word) {
    for (size_t i = 0; i < len; i++) found |= p[i] & 0x80;
    return !found;
  }
  for (size_t i = 0; i + sizeof word <= len; i += sizeof word) {
    memcpy(&word, p + i, sizeof word);
    found |= word & high;
  }
  memcpy(&word, p + len - sizeof word, sizeof word);
  return !((found | word) & high);
}

static int utf8_valid(const uint8_t *p, size_t len) {
  // Most text is ASCII and needs no closer look. A long text is not gone
  // over twice to find out.
  if (len <= 4096 && ascii(p, len)) return 1;
  size_t i = 0;
  while (i < len) {
    uint8_t c = p[i];
    if (c < 0x80) {
      // Most text is ASCII, which is passed over eight bytes at a time.
      uint64_t word;
      if (len - i >= sizeof word) {
        memcpy(&word, p + i, sizeof word);
        if (!(word & 0x8080808080808080ULL)) {
          i += sizeof word;
          continue;
        }
      }
      i++;
      continue;
    }
    size_t more;
    uint32_t r, least;
    if ((c & 0xE0) == 0xC0) more = 1, r = c & 0x1F, least = 0x80;
    else if ((c & 0xF0) == 0xE0) more = 2, r = c & 0x0F, least = 0x800;
    else if ((c & 0xF8) == 0xF0) more = 3, r = c & 0x07, least = 0x10000;
    else return 0;
    if (len - i <= more) return 0;
    for (size_t k = 1; k <= more; k++) {
      if ((p[i + k] & 0xC0) != 0x80) return 0;
      r = r << 6 | (p[i + k] & 0x3F);
    }
    if (r < least || r > 0x10FFFF || (r >= 0xD800 && r <= 0xDFFF)) return 0;
    i += more + 1;
  }
  return 1;
}

ard_str ard_fs_read_text(ard_str path) {
  ard_str none = {(const uint8_t *)"", 0};
  size_t len, cap;
  uint8_t *data = read_file(path, &len, &cap);
  if (!data) return none;
  if (!utf8_valid(data, len)) {
    release(data);
    self()->current->io_status = FS_NOT_TEXT;
    return none;
  }
  return (ard_str){data, (int64_t)len};
}

typedef struct file_write {
  const char *path;
  const uint8_t *data;
  size_t len;
  int append, err;
} file_write;

static void file_write_run(void *arg) {
  file_write *w = arg;
  int fd = open_retrying(w->path, O_WRONLY | O_CREAT | (w->append ? O_APPEND : O_TRUNC), 0644);
  if (fd < 0) {
    w->err = errno;
    return;
  }
  w->err = write_all(fd, w->data, w->len);
  // What the system could not store may only be said when the file closes.
  if (close(fd) != 0 && !w->err) w->err = errno;
}

static int64_t write_file(ard_str path, const uint8_t *data, int64_t len, int64_t append) {
  char name[PATH_MAX];
  file_write w = {.path = name, .data = data, .len = (size_t)len, .append = append != 0};
  w.err = c_path(path, name);
  if (!w.err) offload(file_write_run, &w);
  return io_error(w.err);
}

int64_t ard_fs_write(ard_str path, ard_list data, int64_t append) {
  return write_file(path, data.ptr, data.len, append);
}

int64_t ard_fs_write_text(ard_str path, ard_str text, int64_t append) {
  return write_file(path, text.ptr, text.len, append);
}

// One call for the ones that take paths and give back only how they went.
typedef struct path_call {
  int (*run)(const char *a, const char *b);
  const char *a, *b;
  int err;
} path_call;

static void path_call_run(void *arg) {
  path_call *c = arg;
  c->err = c->run(c->a, c->b);
}

static int64_t with_paths(int (*run)(const char *, const char *), ard_str a, const ard_str *b) {
  char first[PATH_MAX], second[PATH_MAX];
  path_call c = {.run = run, .a = first, .b = second};
  c.err = c_path(a, first);
  if (!c.err && b) c.err = c_path(*b, second);
  if (!c.err) offload(path_call_run, &c);
  return io_error(c.err);
}

// What there is at a path. `ard/fs` gives these the names of its `Kind`.
#define FS_NOTHING 0
#define FS_FILE 1
#define FS_DIRECTORY 2
#define FS_LINK 3
#define FS_PIPE 4
#define FS_SOCKET 5
#define FS_DEVICE 6
#define FS_OTHER 7

static int mode_kind(mode_t mode) {
  if (S_ISREG(mode)) return FS_FILE;
  if (S_ISDIR(mode)) return FS_DIRECTORY;
  if (S_ISLNK(mode)) return FS_LINK;
  if (S_ISFIFO(mode)) return FS_PIPE;
  if (S_ISSOCK(mode)) return FS_SOCKET;
  if (S_ISCHR(mode) || S_ISBLK(mode)) return FS_DEVICE;
  return FS_OTHER;
}

static int dirent_kind(unsigned char type) {
  switch (type) {
  case DT_REG: return FS_FILE;
  case DT_DIR: return FS_DIRECTORY;
  case DT_LNK: return FS_LINK;
  case DT_FIFO: return FS_PIPE;
  case DT_SOCK: return FS_SOCKET;
  case DT_CHR:
  case DT_BLK: return FS_DEVICE;
  case DT_UNKNOWN: return FS_NOTHING;
  }
  return FS_OTHER;
}

// stat_info is what `ard/fs` makes an `Info` from: the kind, the size, the
// permission bits and when the file was last changed, in nanoseconds since
// 1970, then how many names the file has, the user and group that own it,
// the bytes it takes on the disk, and its number and its device's.
static ard_list stat_info(const struct stat *st) {
  ard_list out = ard_list_make(10, 10, sizeof(int64_t), 1);
  int64_t *at = out.ptr;
#ifdef __APPLE__
  struct timespec modified = st->st_mtimespec;
#else
  struct timespec modified = st->st_mtim;
#endif
  at[0] = mode_kind(st->st_mode);
  at[1] = (int64_t)st->st_size;
  at[2] = (int64_t)(st->st_mode & 07777);
  at[3] = (int64_t)modified.tv_sec * 1000000000 + (int64_t)modified.tv_nsec;
  at[4] = (int64_t)st->st_nlink;
  at[5] = (int64_t)st->st_uid;
  at[6] = (int64_t)st->st_gid;
  // Counted in units of 512 bytes on every system, whatever the disk's.
  at[7] = (int64_t)st->st_blocks * 512;
  at[8] = (int64_t)st->st_ino;
  at[9] = (int64_t)st->st_dev;
  return out;
}

typedef struct kind_call {
  const char *path;
  int kind;
} kind_call;

static void kind_run(void *arg) {
  kind_call *k = arg;
  struct stat st;
  k->kind = stat(k->path, &st) == 0 ? mode_kind(st.st_mode) : FS_NOTHING;
}

int64_t ard_fs_kind(ard_str path) {
  char name[PATH_MAX];
  kind_call k = {name, FS_NOTHING};
  if (c_path(path, name) != 0) return FS_NOTHING;
  offload(kind_run, &k);
  return k.kind;
}

typedef struct info_call {
  const char *path;
  int follow, err;
  struct stat st;
} info_call;

static void info_run(void *arg) {
  info_call *c = arg;
  int failed = c->follow ? stat(c->path, &c->st) : lstat(c->path, &c->st);
  c->err = failed ? errno : 0;
}

// ard_fs_info is what stat_info says of a path, or of the link at it when
// `follow` is 0.
ard_list ard_fs_info(ard_str path, int64_t follow) {
  char name[PATH_MAX];
  info_call c = {.path = name, .follow = follow != 0};
  c.err = c_path(path, name);
  if (!c.err) offload(info_run, &c);
  self()->current->io_status = io_error(c.err);
  if (c.err) return (ard_list){NULL, 0, 0};
  return stat_info(&c.st);
}

typedef struct link_call {
  const char *path;
  char target[PATH_MAX];
  ssize_t len;
  int err;
} link_call;

static void link_run(void *arg) {
  link_call *c = arg;
  c->len = readlink(c->path, c->target, sizeof c->target);
  c->err = c->len < 0 ? errno : 0;
}

// ard_fs_read_link is the path a link holds.
ard_str ard_fs_read_link(ard_str path) {
  char name[PATH_MAX];
  link_call c = {.path = name};
  c.err = c_path(path, name);
  if (!c.err) offload(link_run, &c);
  self()->current->io_status = io_error(c.err);
  return c.err ? (ard_str){NULL, 0} : str_new(c.target, (int64_t)c.len);
}

static int remove_run(const char *path, const char *unused) {
  (void)unused;
  return remove(path) == 0 ? 0 : errno;
}

int64_t ard_fs_remove(ard_str path) { return with_paths(remove_run, path, NULL); }

#ifdef _WIN32
static int remove_all_run(const char *path, const char *unused) {
  (void)unused;
  return win_remove_tree(path);
}
#else
static int remove_visit(const char *path, const struct stat *st, int kind, struct FTW *at) {
  (void)st;
  (void)kind;
  (void)at;
  return remove(path) == 0 || errno == ENOENT ? 0 : -1;
}

static int remove_all_run(const char *path, const char *unused) {
  (void)unused;
  // What a directory holds is visited before the directory, and a link is
  // removed, not followed.
  if (nftw(path, remove_visit, 64, FTW_DEPTH | FTW_PHYS) == 0 || errno == ENOENT) return 0;
  return errno;
}
#endif

int64_t ard_fs_remove_all(ard_str path) { return with_paths(remove_all_run, path, NULL); }

static int rename_run(const char *from, const char *to) { return rename(from, to) == 0 ? 0 : errno; }

int64_t ard_fs_rename(ard_str from, ard_str to) { return with_paths(rename_run, from, &to); }

static int copy_run(const char *from, const char *to) {
  int in = open_retrying(from, O_RDONLY, 0);
  if (in < 0) return errno;
  struct stat st, there;
  int err = 0;
  if (fstat(in, &st) != 0) err = errno;
  else if (S_ISDIR(st.st_mode)) err = EISDIR;
  // Copying a file onto itself would empty it first.
  else if (stat(to, &there) == 0 && there.st_dev == st.st_dev && there.st_ino == st.st_ino) {
    close(in);
    return 0;
  }
  if (err) {
    close(in);
    return err;
  }
  int out = open_retrying(to, O_WRONLY | O_CREAT | O_TRUNC, st.st_mode & 0777);
  if (out < 0) {
    err = errno;
    close(in);
    return err;
  }
  uint8_t buffer[32768];
  while (!err) {
    ssize_t n = read(in, buffer, sizeof buffer);
    if (n < 0) {
      if (errno == EINTR) continue;
      err = errno;
    } else if (n == 0) {
      break;
    } else {
      err = write_all(out, buffer, (size_t)n);
    }
  }
  close(in);
  if (close(out) != 0 && !err) err = errno;
  return err;
}

int64_t ard_fs_copy(ard_str from, ard_str to) { return with_paths(copy_run, from, &to); }

static int is_directory(const char *path) {
  struct stat st;
  return stat(path, &st) == 0 && S_ISDIR(st.st_mode);
}

// make_dirs makes a directory and the ones above it that are missing.
static int make_dirs(const char *path, const char *unused) {
  (void)unused;
  if (mkdir(path, 0755) == 0) return 0;
  int err = errno;
  if (err == EEXIST) return is_directory(path) ? 0 : ENOTDIR;
  if (err != ENOENT) return err;
  char prefix[PATH_MAX];
  size_t len = strlen(path);
  int failed = 0; // why the first directory that could not be made could not
  memcpy(prefix, path, len + 1);
  for (size_t i = 1; i <= len; i++) {
    if (!is_separator(prefix[i]) && prefix[i] != 0) continue;
    char kept = prefix[i];
    prefix[i] = 0;
    if (mkdir(prefix, 0755) != 0) {
      // A file where a directory is wanted is said to exist, and is the
      // reason nothing can be made below it. Anything else is no reason
      // yet: a drive, or the machine a shared directory is on, is no
      // directory and cannot be made, and what is below it can.
      int why = errno;
      if (why == EEXIST && !is_directory(prefix)) return ENOTDIR;
      if (why != EEXIST && !failed) failed = why;
    }
    prefix[i] = kept;
  }
  if (is_directory(path)) return 0;
  return failed ? failed : ENOTDIR;
}

int64_t ard_fs_make_dirs(ard_str path) { return with_paths(make_dirs, path, NULL); }

// A directory is read into one piece of memory from malloc, each entry a
// digit that is its kind and then its name, ended by 0.
typedef struct dir_list {
  const char *path;
  char *entries;
  size_t len, cap, count;
  int err;
} dir_list;

static void dir_list_run(void *arg) {
  dir_list *l = arg;
  DIR *dir = opendir(l->path);
  if (!dir) {
    l->err = errno;
    return;
  }
  for (;;) {
    errno = 0;
    struct dirent *e = readdir(dir);
    if (!e) {
      l->err = errno;
      break;
    }
    const char *name = e->d_name;
    if (name[0] == '.' && (name[1] == 0 || (name[1] == '.' && name[2] == 0))) continue;
    int kind = dirent_kind(e->d_type);
#ifndef _WIN32
    // Some filesystems do not say, and the file has to be asked.
    if (kind == FS_NOTHING) {
      struct stat st;
      kind = fstatat(dirfd(dir), name, &st, AT_SYMLINK_NOFOLLOW) == 0 ? mode_kind(st.st_mode) : FS_OTHER;
    }
#endif
    size_t size = strlen(name) + 2;
    if (l->len + size > l->cap) {
      size_t cap = l->cap ? l->cap * 2 : 4096;
      while (cap < l->len + size) cap *= 2;
      char *grown = realloc(l->entries, cap);
      if (!grown) {
        l->err = ENOMEM;
        break;
      }
      l->entries = grown;
      l->cap = cap;
    }
    l->entries[l->len] = (char)('0' + kind);
    memcpy(l->entries + l->len + 1, name, size - 1);
    l->len += size;
    l->count++;
  }
  closedir(dir);
}

static int entry_order(const void *a, const void *b) {
  return strcmp(*(const char *const *)a + 1, *(const char *const *)b + 1);
}

// ard_fs_list returns the names in a directory in order, each after a
// digit that is its kind.
ard_list ard_fs_list(ard_str path) {
  char name[PATH_MAX];
  dir_list l = {.path = name};
  ard_list out = {NULL, 0, 0};
  l.err = c_path(path, name);
  if (!l.err) offload(dir_list_run, &l);
  self()->current->io_status = io_error(l.err);
  if (!l.err && l.count > 0) {
    char **order = xmalloc(l.count * sizeof *order);
    char *at = l.entries;
    for (size_t i = 0; i < l.count; i++) {
      order[i] = at;
      at += strlen(at + 1) + 2;
    }
    qsort(order, l.count, sizeof *order, entry_order);
    out = ard_list_make((int64_t)l.count, (int64_t)l.count, sizeof(ard_str), 0);
    ard_str *names = out.ptr;
    for (size_t i = 0; i < l.count; i++) names[i] = str_new(order[i], (int64_t)strlen(order[i]));
    free(order);
  }
  free(l.entries);
  return out;
}

typedef struct attr_call {
  const char *path;
  int64_t value;
  int err;
} attr_call;

static void mode_run(void *arg) {
  attr_call *c = arg;
  c->err = chmod(c->path, (mode_t)(c->value & 07777)) == 0 ? 0 : errno;
}

#ifdef _WIN32
static void modified_run(void *arg) {
  attr_call *c = arg;
  c->err = win_set_modified(c->path, c->value);
}
#else
static void modified_run(void *arg) {
  attr_call *c = arg;
  // The time the file was last read is left as it is.
  struct timespec times[2] = {{.tv_nsec = UTIME_OMIT}, {0}};
  int64_t seconds = c->value / 1000000000, nanos = c->value % 1000000000;
  if (nanos < 0) {
    // A time before 1970 counts its nanoseconds on from the second before.
    seconds--;
    nanos += 1000000000;
  }
  times[1].tv_sec = (time_t)seconds;
  times[1].tv_nsec = (long)nanos;
  c->err = utimensat(AT_FDCWD, c->path, times, 0) == 0 ? 0 : errno;
}
#endif

static int64_t with_attr(void (*run)(void *), ard_str path, int64_t value) {
  char name[PATH_MAX];
  attr_call c = {.path = name, .value = value};
  c.err = c_path(path, name);
  if (!c.err) offload(run, &c);
  return io_error(c.err);
}

int64_t ard_fs_set_mode(ard_str path, int64_t mode) { return with_attr(mode_run, path, mode); }

int64_t ard_fs_set_modified(ard_str path, int64_t unix_nanos) { return with_attr(modified_run, path, unix_nanos); }

static int symlink_run(const char *target, const char *path) { return symlink(target, path) == 0 ? 0 : errno; }

static int hard_link_run(const char *from, const char *to) { return link(from, to) == 0 ? 0 : errno; }

int64_t ard_fs_link(ard_str target, ard_str path, int64_t hard) {
  return with_paths(hard ? hard_link_run : symlink_run, target, &path);
}

// temp_base is where temporary files go. Windows has to be asked, and the
// answer is written into `room`, of PATH_MAX bytes.
static const char *temp_base(char *room) {
#ifdef _WIN32
  win_temp_dir(room);
  return room;
#else
  (void)room;
  const char *dir = getenv("TMPDIR");
  return dir && *dir ? dir : "/tmp";
#endif
}

ard_str ard_fs_temp_dir(void) {
  char room[PATH_MAX];
  return str_cstr(temp_base(room));
}

typedef struct temp_call {
  char path[PATH_MAX];
  int directory, err;
} temp_call;

static void temp_run(void *arg) {
  temp_call *c = arg;
#ifdef _WIN32
  c->err = win_make_temp(c->path, c->directory);
#else
  if (c->directory) {
    c->err = mkdtemp(c->path) ? 0 : errno;
    return;
  }
  int fd = mkstemp(c->path);
  c->err = fd < 0 ? errno : 0;
  if (fd >= 0) close(fd);
#endif
}

// ard_fs_make_temp makes a file or a directory that was not there, in
// `dir` or where temporary files go, with a name that starts with `prefix`
// and ends as the system chooses. Only the user who made it can read it.
ard_str ard_fs_make_temp(ard_str dir, ard_str prefix, int64_t directory) {
  temp_call c = {.directory = directory != 0};
  char room[PATH_MAX];
  const char *base = temp_base(room);
  size_t at = dir.len > 0 ? (size_t)dir.len : strlen(base);
  static const char ending[] = "XXXXXX";
  int named = 1;
  for (int64_t i = 0; i < prefix.len && named; i++) named = !is_separator(prefix.ptr[i]) && prefix.ptr[i] != 0;
  if (!named || (dir.len > 0 && memchr(dir.ptr, 0, (size_t)dir.len))) {
    c.err = EINVAL;
  } else if (at + 1 + (size_t)prefix.len + sizeof ending > sizeof c.path) {
    c.err = ENAMETOOLONG;
  } else {
    memcpy(c.path, dir.len > 0 ? (const char *)dir.ptr : base, at);
    if (at > 0 && !is_separator(c.path[at - 1])) c.path[at++] = '/';
    if (prefix.len > 0) memcpy(c.path + at, prefix.ptr, (size_t)prefix.len);
    memcpy(c.path + at + prefix.len, ending, sizeof ending);
    offload(temp_run, &c);
  }
  self()->current->io_status = io_error(c.err);
  return c.err ? (ard_str){NULL, 0} : str_cstr(c.path);
}

ard_str ard_fs_cwd(void) {
  char path[PATH_MAX];
  if (!getcwd(path, sizeof path)) {
    self()->current->io_status = io_error(errno);
    return (ard_str){(const uint8_t *)"", 0};
  }
  self()->current->io_status = 0;
  return str_cstr(path);
}

// ard_fs_abs returns a path from the root with no ".", ".." or repeated
// "/" left in it, without looking at what is there.
ard_str ard_fs_abs(ard_str path) {
  ard_str none = {(const uint8_t *)"", 0};
  char from[2 * PATH_MAX + 2], out[2 * PATH_MAX + 2];
  size_t n = 0;
  fiber *f = self()->current;
  if (path.len >= PATH_MAX) {
    f->io_status = io_error(ENAMETOOLONG);
    return none;
  }
#ifdef _WIN32
  // A path here may start at a drive, or at the directory a drive is in,
  // and the system knows every way one is written.
  int err = c_path(path.len > 0 ? path : (ard_str){(const uint8_t *)".", 1}, from);
  if (!err) err = win_full_path(from, out, sizeof out);
  f->io_status = io_error(err);
  (void)n;
  return err ? none : str_cstr(out);
#else
  if (path.len == 0 || path.ptr[0] != '/') {
    if (!getcwd(from, PATH_MAX)) {
      f->io_status = io_error(errno);
      return none;
    }
    n = strlen(from);
    from[n++] = '/';
  }
  memcpy(from + n, path.ptr, (size_t)path.len);
  n += (size_t)path.len;
  from[n] = 0;

  size_t len = 0;
  for (size_t i = 0; i < n;) {
    while (i < n && from[i] == '/') i++;
    size_t start = i;
    while (i < n && from[i] != '/') i++;
    size_t part = i - start;
    if (part == 0 || (part == 1 && from[start] == '.')) continue;
    if (part == 2 && from[start] == '.' && from[start + 1] == '.') {
      // Above the root there is only the root.
      while (len > 0 && out[--len] != '/') {
      }
      continue;
    }
    out[len++] = '/';
    memcpy(out + len, from + start, part);
    len += part;
  }
  if (len == 0) out[len++] = '/';
  f->io_status = 0;
  return str_new(out, (int64_t)len);
#endif
}

// What ard_io_status says after a call that found nothing to return: the
// end of the input or of a file, or a variable that is not set.
#define IO_NOTHING 1

// taken gathers bytes in memory from malloc, for a call that may not
// allocate what its fiber is going to keep.
typedef struct taken {
  uint8_t *data;
  size_t len, cap;
} taken;

static int take(taken *t, const uint8_t *data, size_t len) {
  if (t->len + len > t->cap) {
    size_t cap = t->cap ? t->cap * 2 : 256;
    while (cap < t->len + len) cap *= 2;
    uint8_t *grown = realloc(t->data, cap);
    if (!grown) return ENOMEM;
    t->data = grown;
    t->cap = cap;
  }
  memcpy(t->data + t->len, data, len);
  t->len += len;
  return 0;
}

// How much is read at once from a file or the input, and how much of what
// is written is held back at most.
#define IO_BUFFER 65536

// read_ahead holds what was read from the system and not yet asked for, so
// that a line or a few bytes do not cost a call into the system each.
typedef struct read_ahead {
  uint8_t *data;
  size_t at, len;
} read_ahead;

// ahead_fill reads more into a buffer that holds nothing. It returns 0 or
// the error, and sets *ended when there was nothing more to read.
static int ahead_fill(read_ahead *a, int fd, int *ended) {
  if (!a->data && !(a->data = malloc(IO_BUFFER))) return ENOMEM;
  for (;;) {
    ssize_t n = read(fd, a->data, IO_BUFFER);
    if (n < 0) {
      if (errno == EINTR) continue;
      return errno;
    }
    a->at = 0;
    a->len = (size_t)n;
    *ended = n == 0;
    return 0;
  }
}

static size_t ahead_take(read_ahead *a, uint8_t *to, size_t max) {
  size_t n = a->len - a->at;
  if (n > max) n = max;
  if (n > 0) memcpy(to, a->data + a->at, n);
  a->at += n;
  return n;
}

// ahead_line takes the bytes up to the next newline, reading more as it
// needs to, and leaves the newline out. It returns 0 or the error. *found
// says whether a newline was reached, and *ended whether the end was.
static int ahead_line(read_ahead *a, int fd, taken *t, int *found, int *ended) {
  *found = 0;
  for (;;) {
    if (a->at == a->len) {
      int err = ahead_fill(a, fd, ended);
      if (err || *ended) return err;
    }
    uint8_t *from = a->data + a->at;
    size_t have = a->len - a->at;
    uint8_t *end = memchr(from, '\n', have);
    size_t n = end ? (size_t)(end - from) : have;
    int err = take(t, from, n);
    if (err) return err;
    a->at += n + (end ? 1 : 0);
    if (end) {
      *found = 1;
      return 0;
    }
  }
}

// exit_flush writes out what open files and the output still hold back.
static void exit_flush(void);
static pthread_once_t exit_flush_once = PTHREAD_ONCE_INIT;
static void exit_flush_register(void) { atexit(exit_flush); }

// An open file is named by a handle, as a socket is and for the same
// reason: the system gives a closed descriptor's number to the next file
// opened. A handle is a place in a table with the generation the place had
// when it was given out. The descriptor is closed once the file has been
// closed and the last call using it has returned.
//
// A file reads ahead, and holds back what is written to it if it was asked
// to. At most one of the two holds anything: what is held back is written
// before a read, and what was read ahead is given back before a write. The
// lock is held by one call at a time for as long as it deals with either,
// which may be while it waits for the system, so it is only ever waited
// for inside a call that may block.
typedef struct file_state {
  pthread_mutex_t lock;
  int fd;
  read_ahead in;
  uint8_t *out; // what is held back, in room for IO_BUFFER bytes
  size_t out_len;
  uint8_t holds_writes;
  uint8_t closed; // nothing more is read or written
  // The other end is a program or a person, who may take as long as they
  // like: a pipe or a terminal, and not a file on a disk.
  uint8_t waits;
} file_state;

typedef struct open_file {
  file_state *state; // made when the place is first used, and kept
  uint32_t generation;
  int users;     // calls that are using the file
  uint8_t open;  // given out and not closed yet
  int32_t next;  // the next free place, less one
} open_file;

static spinlock files_lock;
static open_file *files;
static int32_t files_len, files_cap, files_free = -1;

static int64_t file_add(int fd, int waits) {
  spin_lock(&files_lock);
  int32_t index = files_free;
  if (index >= 0) {
    files_free = files[index].next;
  } else {
    if (files_len == files_cap) {
      int32_t cap = files_cap ? files_cap * 2 : 16;
      open_file *grown = realloc(files, (size_t)cap * sizeof *files);
      if (!grown) {
        spin_unlock(&files_lock);
        return io_error(ENOMEM);
      }
      memset(grown + files_cap, 0, (size_t)(cap - files_cap) * sizeof *files);
      files = grown;
      files_cap = cap;
    }
    index = files_len++;
  }
  open_file *f = &files[index];
  if (!f->state) {
    f->state = calloc(1, sizeof *f->state);
    if (!f->state) {
      f->next = files_free;
      files_free = index;
      spin_unlock(&files_lock);
      return io_error(ENOMEM);
    }
    pthread_mutex_init(&f->state->lock, NULL);
  }
  f->state->fd = fd;
  f->state->holds_writes = 0;
  f->state->waits = waits != 0;
  f->state->closed = 0;
  f->users = 0;
  f->open = 1;
  f->generation++;
  int64_t handle = (int64_t)f->generation << 32 | (int64_t)(index + 1);
  spin_unlock(&files_lock);
  return handle;
}

// file_use returns the file behind a handle for one call to use, or NULL
// for a handle to a file that is closed. file_done ends the use.
static file_state *file_use(int64_t handle) {
  int32_t index = (int32_t)(handle & 0xFFFFFFFF) - 1;
  file_state *s = NULL;
  spin_lock(&files_lock);
  if (handle > 0 && index >= 0 && index < files_len) {
    open_file *f = &files[index];
    if (f->open && f->generation == (uint32_t)(handle >> 32)) {
      f->users++;
      s = f->state;
    }
  }
  spin_unlock(&files_lock);
  return s;
}

// file_release gives a place back once nothing uses it. It returns the
// descriptor to close, or -1 while a call still uses it. The lock is held.
static int file_release(int32_t index) {
  open_file *f = &files[index];
  if (f->open || f->users > 0) return -1;
  file_state *s = f->state;
  int fd = s->fd;
  s->fd = -1;
  free(s->in.data);
  free(s->out);
  s->in = (read_ahead){NULL, 0, 0};
  s->out = NULL;
  s->out_len = 0;
  f->next = files_free;
  files_free = index;
  return fd;
}

static void file_done(int64_t handle) {
  int32_t index = (int32_t)(handle & 0xFFFFFFFF) - 1;
  spin_lock(&files_lock);
  files[index].users--;
  int fd = file_release(index);
  spin_unlock(&files_lock);
  // The file was closed while this call used it, so nobody waits to hear
  // how closing it went.
  if (fd >= 0) close(fd);
}

#define FS_READ 0
#define FS_WRITE 1
#define FS_APPEND 2

typedef struct file_open {
  const char *path;
  int flags, fd, err;
  int waits;
} file_open;

static void file_open_run(void *arg) {
  file_open *o = arg;
  o->fd = open_retrying(o->path, o->flags, 0644);
  if (o->fd < 0) {
    o->err = errno;
    return;
  }
  struct stat st;
  o->waits = fstat(o->fd, &st) == 0 && !S_ISREG(st.st_mode) && !S_ISDIR(st.st_mode);
}

int64_t ard_fs_open(ard_str path, int64_t mode) {
  char name[PATH_MAX];
  file_open o = {.path = name, .fd = -1};
  switch (mode) {
  case FS_READ:
    o.flags = O_RDONLY;
    break;
  case FS_WRITE:
    o.flags = O_RDWR | O_CREAT | O_TRUNC;
    break;
  case FS_APPEND:
    o.flags = O_WRONLY | O_CREAT | O_APPEND;
    break;
  default:
    return io_error(EINVAL);
  }
  o.err = c_path(path, name);
  if (!o.err) offload(file_open_run, &o);
  if (o.err) return io_error(o.err);
  int64_t handle = file_add(o.fd, o.waits);
  if (handle < 0) close(o.fd);
  return handle;
}

// file_wait makes a call on a file that may block, and returns when it is
// done. A call on a file whose other end may take as long as it likes is
// kept off the threads that run fibers, as waiting for input is.
static void file_wait(file_state *s, void (*call)(void *), void *arg) {
  if (s->waits) offload_long(call, arg);
  else offload(call, arg);
}

// write_quiet writes every byte to what may be a pipe whose reader has
// gone. The system would end the program with a signal for that; the
// signal is held off on this thread for the write and taken away after, so
// that the write fails instead. It returns 0 or the error.
static int write_quiet(int fd, const uint8_t *data, size_t len) {
#ifdef _WIN32
  // Windows has no such signal, and the write fails without being asked.
  return write_all(fd, data, len);
#else
  sigset_t pipe_signal, before, pending;
  sigemptyset(&pipe_signal);
  sigaddset(&pipe_signal, SIGPIPE);
  sigpending(&pending);
  int was_pending = sigismember(&pending, SIGPIPE);
  pthread_sigmask(SIG_BLOCK, &pipe_signal, &before);
  int err = write_all(fd, data, len);
  if (err == EPIPE && !was_pending) {
    sigpending(&pending);
    int taken;
    if (sigismember(&pending, SIGPIPE)) sigwait(&pipe_signal, &taken);
  }
  pthread_sigmask(SIG_SETMASK, &before, NULL);
  return err;
#endif
}

static int file_write_out(file_state *s, const uint8_t *data, size_t len) {
  return s->waits ? write_quiet(s->fd, data, len) : write_all(s->fd, data, len);
}

// The three below are called with the file's lock held, in a call that
// may block. Each returns 0 or the status of what went wrong.

// file_flush writes out what the file holds back. What could not be
// written is dropped, and the call that found out reports it.
static int64_t file_flush(file_state *s) {
  if (s->out_len == 0) return 0;
  int err = file_write_out(s, s->out, s->out_len);
  s->out_len = 0;
  return io_error(err);
}

// before_read leaves the file with nothing held back, so that the system
// reads from where the file is at.
static int64_t before_read(file_state *s) {
  if (s->closed) return FS_CLOSED;
  return file_flush(s);
}

// before_write leaves the file with nothing read ahead, so that the system
// writes where the file is at.
static int64_t before_write(file_state *s) {
  if (s->closed) return FS_CLOSED;
  size_t ahead = s->in.len - s->in.at;
  if (ahead == 0) return 0;
  // A pipe has no place to move back to and does not need one: what is
  // written to it goes elsewhere than what is read from it.
  if (lseek(s->fd, -(off_t)ahead, SEEK_CUR) < 0) return errno == ESPIPE ? 0 : io_error(errno);
  s->in.at = s->in.len = 0;
  return 0;
}

// What one call asks of a file and what came of it. `result` is a count or
// a place in the file, or the status of what went wrong.
typedef struct file_call {
  file_state *s;
  uint8_t *data;
  size_t len;
  int64_t to;
  int64_t result;
  taken line;
  int found;
  struct stat *st;
} file_call;

static void file_read_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0 && s->in.at == s->in.len && c->len >= IO_BUFFER) {
    // As much as the file reads ahead is read straight into its place.
    ssize_t n;
    do {
      n = read(s->fd, c->data, c->len);
    } while (n < 0 && errno == EINTR);
    c->result = n < 0 ? io_error(errno) : (int64_t)n;
  } else if (c->result == 0) {
    int ended = 0;
    if (s->in.at == s->in.len) c->result = io_error(ahead_fill(&s->in, s->fd, &ended));
    if (c->result == 0) c->result = (int64_t)ahead_take(&s->in, c->data, c->len);
  }
  pthread_mutex_unlock(&s->lock);
}

// The most one read asks for. The room is allocated before the read, so a
// program that asks for more than it could use is given this much.
#define FS_READ_MAX ((int64_t)1 << 30)

ard_list ard_fs_file_read(int64_t handle, int64_t max) {
  ard_list out = {NULL, 0, 0};
  fiber *f = self()->current;
  if (max <= 0) {
    f->io_status = io_error(EINVAL);
    return out;
  }
  if (max > FS_READ_MAX) max = FS_READ_MAX;
  file_call c = {.s = file_use(handle), .len = (size_t)max};
  if (!c.s) {
    f->io_status = FS_CLOSED;
    return out;
  }
  c.data = alloc_bytes(c.len);
  // What was read ahead is taken without leaving the thread.
  int taken_here = 0;
  if (pthread_mutex_trylock(&c.s->lock) == 0) {
    if (!c.s->closed && c.s->out_len == 0 && c.s->in.at < c.s->in.len) {
      c.result = (int64_t)ahead_take(&c.s->in, c.data, c.len);
      taken_here = 1;
    }
    pthread_mutex_unlock(&c.s->lock);
  }
  if (!taken_here) file_wait(c.s, file_read_run, &c);
  file_done(handle);
  // The fiber may be on another thread by now.
  self()->current->io_status = c.result < 0 ? c.result : 0;
  if (c.result <= 0) {
    release(c.data);
    return out;
  }
  return (ard_list){c.data, c.result, max};
}

static void file_line_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0) {
    int ended = 0;
    c->result = io_error(ahead_line(&s->in, s->fd, &c->line, &c->found, &ended));
  }
  pthread_mutex_unlock(&s->lock);
}

// The longest line that is taken without leaving the thread.
#define LINE_HERE 512

ard_str ard_fs_file_read_line(int64_t handle) {
  ard_str none = {(const uint8_t *)"", 0};
  file_call c = {.s = file_use(handle)};
  if (!c.s) {
    self()->current->io_status = FS_CLOSED;
    return none;
  }
  // A short line that was read ahead already is copied out under the lock
  // and made a string after, since making one may wait for a collection.
  uint8_t here[LINE_HERE];
  const uint8_t *data = here;
  size_t len = 0;
  if (pthread_mutex_trylock(&c.s->lock) == 0) {
    read_ahead *in = &c.s->in;
    if (!c.s->closed && c.s->out_len == 0 && in->at < in->len) {
      uint8_t *from = in->data + in->at;
      uint8_t *end = memchr(from, '\n', in->len - in->at);
      if (end && (size_t)(end - from) <= LINE_HERE) {
        len = (size_t)(end - from);
        memcpy(here, from, len);
        in->at += len + 1;
        c.found = 1;
      }
    }
    pthread_mutex_unlock(&c.s->lock);
  }
  if (!c.found) {
    file_wait(c.s, file_line_run, &c);
    data = c.line.data;
    len = c.line.len;
  }
  file_done(handle);
  fiber *f = self()->current;
  ard_str line = none;
  if (c.result < 0) {
    f->io_status = c.result;
  } else if (!c.found && len == 0) {
    // The last line need not end in a newline, but there is no line after
    // the end of the file.
    f->io_status = IO_NOTHING;
  } else {
    if (len > 0 && data[len - 1] == '\r') len--;
    if (utf8_valid(data, len)) {
      f->io_status = 0;
      line = str_new(data, (int64_t)len);
    } else {
      f->io_status = FS_NOT_TEXT;
    }
  }
  free(c.line.data);
  return line;
}

int64_t ard_io_is_text(ard_list data, int64_t from, int64_t to) {
  if (from < 0 || to > data.len || from > to) return 0;
  return utf8_valid((const uint8_t *)data.ptr + from, (size_t)(to - from));
}

static void handle_write_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_write(s);
  if (c->result == 0 && s->holds_writes && !s->out && !(s->out = malloc(IO_BUFFER))) c->result = io_error(ENOMEM);
  if (c->result == 0 && s->holds_writes) {
    if (s->out_len + c->len > IO_BUFFER) c->result = file_flush(s);
    if (c->result == 0 && c->len < IO_BUFFER) {
      memcpy(s->out + s->out_len, c->data, c->len);
      s->out_len += c->len;
      c->len = 0;
    }
  }
  if (c->result == 0 && c->len > 0) c->result = io_error(file_write_out(s, c->data, c->len));
  pthread_mutex_unlock(&s->lock);
}

static int64_t handle_write(int64_t handle, const uint8_t *data, int64_t len) {
  file_call c = {.s = file_use(handle), .data = (uint8_t *)data, .len = (size_t)len};
  if (!c.s) return FS_CLOSED;
  // What fits with what is held back is added to it without leaving the
  // thread.
  int held_here = 0;
  if (pthread_mutex_trylock(&c.s->lock) == 0) {
    file_state *s = c.s;
    if (!s->closed && s->holds_writes && s->out && s->in.at == s->in.len && s->out_len + c.len <= IO_BUFFER) {
      memcpy(s->out + s->out_len, c.data, c.len);
      s->out_len += c.len;
      held_here = 1;
    }
    pthread_mutex_unlock(&s->lock);
  }
  if (!held_here) file_wait(c.s, handle_write_run, &c);
  file_done(handle);
  return c.result;
}

int64_t ard_fs_file_write(int64_t handle, ard_list data) { return handle_write(handle, data.ptr, data.len); }

int64_t ard_fs_file_write_text(int64_t handle, ard_str text) { return handle_write(handle, text.ptr, text.len); }

// file_call_run makes a call that needs the file's lock and returns what
// it left in `result`.
static int64_t file_call_run(int64_t handle, void (*run)(void *), file_call *c) {
  c->s = file_use(handle);
  if (!c->s) return FS_CLOSED;
  file_wait(c->s, run, c);
  file_done(handle);
  return c->result;
}

static void file_hold_run(void *arg) {
  file_call *c = arg;
  pthread_mutex_lock(&c->s->lock);
  c->result = c->s->closed ? FS_CLOSED : 0;
  if (c->result == 0) c->s->holds_writes = 1;
  pthread_mutex_unlock(&c->s->lock);
}

int64_t ard_fs_file_buffer(int64_t handle) {
  pthread_once(&exit_flush_once, exit_flush_register);
  file_call c = {0};
  return file_call_run(handle, file_hold_run, &c);
}

static void file_flush_run(void *arg) {
  file_call *c = arg;
  pthread_mutex_lock(&c->s->lock);
  c->result = before_read(c->s);
  pthread_mutex_unlock(&c->s->lock);
}

int64_t ard_fs_file_flush(int64_t handle) {
  file_call c = {0};
  return file_call_run(handle, file_flush_run, &c);
}

static void file_seek_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0) {
    if (lseek(s->fd, (off_t)c->to, SEEK_SET) < 0) c->result = io_error(errno);
    else s->in.at = s->in.len = 0;
  }
  pthread_mutex_unlock(&s->lock);
}

int64_t ard_fs_file_seek(int64_t handle, int64_t to) {
  if (to < 0) return io_error(EINVAL);
  file_call c = {.to = to};
  return file_call_run(handle, file_seek_run, &c);
}

static void file_position_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0) {
    off_t at = lseek(s->fd, 0, SEEK_CUR);
    // The system is ahead of the file by what the file read ahead.
    c->result = at < 0 ? io_error(errno) : (int64_t)at - (int64_t)(s->in.len - s->in.at);
  }
  pthread_mutex_unlock(&s->lock);
}

int64_t ard_fs_file_position(int64_t handle) {
  file_call c = {0};
  return file_call_run(handle, file_position_run, &c);
}

static void file_size_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0) {
    struct stat st;
    c->result = fstat(s->fd, &st) != 0 ? io_error(errno) : (int64_t)st.st_size;
  }
  pthread_mutex_unlock(&s->lock);
}

int64_t ard_fs_file_size(int64_t handle) {
  file_call c = {0};
  return file_call_run(handle, file_size_run, &c);
}

static void file_info_run(void *arg) {
  file_call *c = arg;
  file_state *s = c->s;
  pthread_mutex_lock(&s->lock);
  c->result = before_read(s);
  if (c->result == 0 && fstat(s->fd, c->st) != 0) c->result = io_error(errno);
  pthread_mutex_unlock(&s->lock);
}

// ard_fs_file_info is what stat_info says of an open file.
ard_list ard_fs_file_info(int64_t handle) {
  struct stat st;
  file_call c = {.st = &st};
  int64_t status = file_call_run(handle, file_info_run, &c);
  self()->current->io_status = status;
  if (status < 0) return (ard_list){NULL, 0, 0};
  return stat_info(&st);
}

// file_end_run writes out what the file holds back and has every call
// after it refused, so that nothing is left held back for good.
static void file_end_run(void *arg) {
  file_call *c = arg;
  pthread_mutex_lock(&c->s->lock);
  c->result = file_flush(c->s);
  c->s->closed = 1;
  pthread_mutex_unlock(&c->s->lock);
}

typedef struct file_close {
  int fd, err;
} file_close;

static void file_close_run(void *arg) {
  file_close *c = arg;
  if (close(c->fd) != 0) c->err = errno;
}

int64_t ard_fs_file_close(int64_t handle) {
  int32_t index = (int32_t)(handle & 0xFFFFFFFF) - 1;
  file_call end = {.s = file_use(handle)};
  if (!end.s) return FS_CLOSED;
  spin_lock(&files_lock);
  int closing = files[index].open;
  files[index].open = 0;
  spin_unlock(&files_lock);
  if (!closing) {
    // Another call closed the file first.
    file_done(handle);
    return FS_CLOSED;
  }
  file_wait(end.s, file_end_run, &end);
  file_close c = {-1, 0};
  spin_lock(&files_lock);
  files[index].users--;
  c.fd = file_release(index);
  spin_unlock(&files_lock);
  // A call still using the file closes it when it is done.
  if (c.fd >= 0) offload(file_close_run, &c);
  return end.result < 0 ? end.result : io_error(c.err);
}

// ---------------------------------------------------------------------------
// The program's own input and output, arguments, environment and signals
// ---------------------------------------------------------------------------

static int program_argc;
static char **program_argv;

void ard_rt_set_args(int argc, char **argv) {
  program_argc = argc;
  program_argv = argv;
#ifdef _WIN32
  // What the system hands main has been through the machine's code page.
  // The arguments are read again as they were given.
  int count = 0;
  char **given = win_args(&count);
  if (given) {
    program_argc = count;
    program_argv = given;
  }
#endif
}

ard_str ard_env_program(void) { return str_cstr(program_argc > 0 ? program_argv[0] : ""); }

ard_list ard_env_args(void) {
  int64_t count = program_argc > 1 ? program_argc - 1 : 0;
  ard_list out = ard_list_make(count, count, sizeof(ard_str), 0);
  ard_str *args = out.ptr;
  for (int64_t i = 0; i < count; i++) args[i] = str_cstr(program_argv[i + 1]);
  return out;
}

// The name of a user or of a group by its number. With none of that
// number the name is empty and ard_io_status is 1. Windows does not number
// its users and groups, so there none has a name.
#ifdef _WIN32
ard_str ard_env_user_name(int64_t id) {
  (void)id;
  self()->current->io_status = IO_NOTHING;
  return (ard_str){(const uint8_t *)"", 0};
}

ard_str ard_env_group_name(int64_t id) { return ard_env_user_name(id); }
#else
ard_str ard_env_user_name(int64_t id) {
  char text[1024];
  struct passwd entry, *found = NULL;
  getpwuid_r((uid_t)id, &entry, text, sizeof text, &found);
  self()->current->io_status = found ? 0 : IO_NOTHING;
  return found ? str_new(found->pw_name, (int64_t)strlen(found->pw_name)) : (ard_str){(const uint8_t *)"", 0};
}

ard_str ard_env_group_name(int64_t id) {
  char text[4096];
  struct group entry, *found = NULL;
  getgrgid_r((gid_t)id, &entry, text, sizeof text, &found);
  self()->current->io_status = found ? 0 : IO_NOTHING;
  return found ? str_new(found->gr_name, (int64_t)strlen(found->gr_name)) : (ard_str){(const uint8_t *)"", 0};
}
#endif

ard_str ard_env_get(ard_str name) {
  ard_str none = {(const uint8_t *)"", 0};
  fiber *f = self()->current;
  f->io_status = IO_NOTHING;
  if (name.len == 0 || name.len >= 4096 || memchr(name.ptr, 0, (size_t)name.len)) return none;
  char key[4096];
  memcpy(key, name.ptr, (size_t)name.len);
  key[name.len] = 0;
#ifdef _WIN32
  char *value = win_getenv(key);
  if (!value) return none;
  f->io_status = 0;
  ard_str text = str_cstr(value);
  free(value);
  return text;
#else
  const char *value = getenv(key);
  if (!value) return none;
  f->io_status = 0;
  return str_cstr(value);
#endif
}

_Noreturn void ard_process_exit(int64_t code) { ard_exit((int)code); }

// A write to the program's output goes to the system as one call where it
// can, so that lines from several fibers do not mix. A program may ask for
// what it writes to be held back instead, until there is IO_BUFFER of it
// or it asks for it to be written. The error output is never held back.
static pthread_mutex_t output_lock = PTHREAD_MUTEX_INITIALIZER;
static uint8_t *output; // what is held back, once the program has asked
static size_t output_len;

typedef struct stream_call {
  int fd;
  const uint8_t *data;
  size_t len;
  int newline;
  int err;
} stream_call;

// write_parts writes the bytes, and a newline after them if asked to. It
// returns 0 or the error.
static int write_parts(int fd, const uint8_t *data, size_t len, int newline) {
  struct iovec parts[2] = {{(void *)data, len}, {(void *)"\n", newline ? 1 : 0}};
  int first = 0;
  while (first < 2) {
    if (parts[first].iov_len == 0) {
      first++;
      continue;
    }
    ssize_t n = writev(fd, parts + first, 2 - first);
    if (n < 0) {
      if (errno == EINTR) continue;
      return errno;
    }
    while (n > 0 && first < 2) {
      size_t took = (size_t)n < parts[first].iov_len ? (size_t)n : parts[first].iov_len;
      parts[first].iov_base = (char *)parts[first].iov_base + took;
      parts[first].iov_len -= took;
      n -= (ssize_t)took;
      if (parts[first].iov_len == 0) first++;
    }
  }
  return 0;
}

// output_flush writes out what is held back. The lock is held.
static int output_flush(void) {
  if (output_len == 0) return 0;
  int err = write_all(1, output, output_len);
  output_len = 0;
  return err;
}

// output_hold adds to what is held back if there is room. The lock is held
// and the program has asked for its output to be held back.
static int output_hold(stream_call *c) {
  size_t all = c->len + (c->newline ? 1 : 0);
  if (output_len + all > IO_BUFFER) return 0;
  memcpy(output + output_len, c->data, c->len);
  if (c->newline) output[output_len + c->len] = '\n';
  output_len += all;
  return 1;
}

static void stream_write_run(void *arg) {
  stream_call *c = arg;
  if (c->fd == 1) {
    pthread_mutex_lock(&output_lock);
    int held = output != NULL;
    if (held && !output_hold(c)) {
      // What does not fit even once the rest is written goes out as it is.
      c->err = output_flush();
      if (!c->err && !output_hold(c)) c->err = write_parts(c->fd, c->data, c->len, c->newline);
    }
    pthread_mutex_unlock(&output_lock);
    if (held) return;
  }
  c->err = write_parts(c->fd, c->data, c->len, c->newline);
}

static int64_t stream_write(int64_t stream, const uint8_t *data, int64_t len, int64_t newline) {
  if (stream != 1 && stream != 2) return io_error(EBADF);
  stream_call c = {.fd = (int)stream, .data = data, .len = (size_t)len, .newline = newline != 0};
  // What fits with what is held back is added to it without leaving the
  // thread.
  if (stream == 1 && pthread_mutex_trylock(&output_lock) == 0) {
    int done = output && output_hold(&c);
    pthread_mutex_unlock(&output_lock);
    if (done) return 0;
  }
  // The other end may be slow to take what is written.
  offload(stream_write_run, &c);
  return io_error(c.err);
}

int64_t ard_io_write(int64_t stream, ard_str text, int64_t newline) {
  return stream_write(stream, text.ptr, text.len, newline);
}

int64_t ard_io_write_bytes(int64_t stream, ard_list data) { return stream_write(stream, data.ptr, data.len, 0); }

static void output_hold_run(void *arg) {
  int *err = arg;
  pthread_mutex_lock(&output_lock);
  if (!output && !(output = malloc(IO_BUFFER))) *err = ENOMEM;
  pthread_mutex_unlock(&output_lock);
}

int64_t ard_io_buffer_output(void) {
  pthread_once(&exit_flush_once, exit_flush_register);
  int err = 0;
  offload(output_hold_run, &err);
  return io_error(err);
}

static void output_flush_run(void *arg) {
  int *err = arg;
  pthread_mutex_lock(&output_lock);
  *err = output_flush();
  pthread_mutex_unlock(&output_lock);
}

int64_t ard_io_flush(void) {
  int err = 0;
  offload(output_flush_run, &err);
  return io_error(err);
}

// The program is ending, perhaps while other threads still run its fibers.
// What a call on another thread is in the middle of writing is left to it.
static void exit_flush(void) {
  if (pthread_mutex_trylock(&output_lock) == 0) {
    output_flush();
    pthread_mutex_unlock(&output_lock);
  }
  spin_lock(&files_lock);
  for (int32_t i = 0; i < files_len; i++) {
    file_state *s = files[i].state;
    if (!s || s->fd < 0 || pthread_mutex_trylock(&s->lock) != 0) continue;
    file_flush(s);
    pthread_mutex_unlock(&s->lock);
  }
  spin_unlock(&files_lock);
}

// The program's input is read through one buffer, so that reading a line
// does not take the bytes after it from whoever reads next. The lock is
// taken and released inside one call, which stays on one thread.
static pthread_mutex_t input_lock = PTHREAD_MUTEX_INITIALIZER;
static read_ahead input;
// Once the input has ended it is not asked for more.
static int input_ended;

// What a call read from the input, for the fiber to copy into a value of
// its own.
typedef struct input_read {
  taken got;
  size_t max;
  int ended, err;
} input_read;

static void input_line_run(void *arg) {
  input_read *r = arg;
  int found = 0;
  pthread_mutex_lock(&input_lock);
  if (input.at < input.len || !input_ended) r->err = ahead_line(&input, 0, &r->got, &found, &input_ended);
  pthread_mutex_unlock(&input_lock);
  // The last line need not end in a newline, but there is no line after
  // the end of the input.
  if (!found && !r->err && r->got.len == 0) r->ended = 1;
  if (r->got.len > 0 && r->got.data[r->got.len - 1] == '\r') r->got.len--;
}

static void input_some_run(void *arg) {
  input_read *r = arg;
  pthread_mutex_lock(&input_lock);
  if (input.at == input.len && !input_ended) r->err = ahead_fill(&input, 0, &input_ended);
  if (!r->err) {
    size_t have = input.len - input.at;
    size_t n = have < r->max ? have : r->max;
    if (n > 0) r->err = take(&r->got, input.data + input.at, n);
    input.at += n;
    if (n == 0) r->ended = 1;
  }
  pthread_mutex_unlock(&input_lock);
}

ard_str ard_io_read_line(void) {
  input_read r = {0};
  offload_long(input_line_run, &r);
  self()->current->io_status = r.err ? io_error(r.err) : r.ended ? IO_NOTHING : 0;
  ard_str line = {(const uint8_t *)"", 0};
  if (!r.err && !r.ended) line = str_new(r.got.data, (int64_t)r.got.len);
  free(r.got.data);
  return line;
}

ard_list ard_io_read(int64_t max) {
  ard_list out = {NULL, 0, 0};
  if (max <= 0) {
    self()->current->io_status = io_error(EINVAL);
    return out;
  }
  input_read r = {.max = (size_t)max};
  offload_long(input_some_run, &r);
  self()->current->io_status = io_error(r.err);
  if (!r.err && r.got.len > 0) {
    out = ard_list_make((int64_t)r.got.len, (int64_t)r.got.len, 1, 1);
    memcpy(out.ptr, r.got.data, r.got.len);
  }
  free(r.got.data);
  return out;
}

// A signal the program watches for is written to a pipe by its handler,
// which may do little else, and read from the pipe by the fiber that waits
// for one.
static int signal_pipe[2] = {-1, -1};
static pthread_mutex_t signal_lock = PTHREAD_MUTEX_INITIALIZER;

static void signal_arrived(int number) {
  int saved = errno;
  uint8_t byte = (uint8_t)number;
  // A full pipe means signals nobody has read yet, and one more is lost.
  (void)!write(signal_pipe[1], &byte, 1);
  errno = saved;
}

#ifdef _WIN32
// Windows sends a program no signals. What it does tell a program that has
// a console is told here as the signal that means the same: that someone
// pressed Ctrl+C or Ctrl+Break as an interrupt, and that the console is
// closing or the machine shutting down as being asked to end.
static _Atomic int signal_watched[2];

static BOOL WINAPI console_event(DWORD event) {
  int ending = event != CTRL_C_EVENT && event != CTRL_BREAK_EVENT;
  if (!atomic_load(&signal_watched[ending])) return FALSE;
  signal_arrived(ending ? SIGTERM : SIGINT);
  // The system ends the program when this returns from being told that it
  // has to end, and the program is left to end itself.
  if (ending) Sleep(INFINITE);
  return TRUE;
}

int64_t ard_process_watch(int64_t number) {
  if (number != SIGINT && number != SIGTERM) return io_error(number > 0 && number <= 255 ? ENOSYS : EINVAL);
  int err = 0;
  pthread_mutex_lock(&signal_lock);
  static int told; // the system has been asked to call console_event
  if (signal_pipe[0] < 0 && pipe(signal_pipe) != 0) err = errno;
  if (!err && !told) {
    if (SetConsoleCtrlHandler(console_event, TRUE)) told = 1;
    else err = win_last();
  }
  if (!err) atomic_store(&signal_watched[number == SIGTERM], 1);
  pthread_mutex_unlock(&signal_lock);
  return io_error(err);
}
#else
int64_t ard_process_watch(int64_t number) {
  if (number <= 0 || number > 255 || number == SIGKILL || number == SIGSTOP) return io_error(EINVAL);
  int err = 0;
  pthread_mutex_lock(&signal_lock);
  if (signal_pipe[0] < 0) {
    if (pipe(signal_pipe) != 0) {
      err = errno;
    } else {
      for (int i = 0; i < 2; i++) fcntl(signal_pipe[i], F_SETFD, FD_CLOEXEC);
      fcntl(signal_pipe[1], F_SETFL, fcntl(signal_pipe[1], F_GETFL) | O_NONBLOCK);
    }
  }
  if (!err) {
    struct sigaction action;
    memset(&action, 0, sizeof action);
    action.sa_handler = signal_arrived;
    action.sa_flags = SA_RESTART;
    sigemptyset(&action.sa_mask);
    if (sigaction((int)number, &action, NULL) != 0) err = errno;
  }
  pthread_mutex_unlock(&signal_lock);
  return io_error(err);
}
#endif

typedef struct signal_wait {
  int number, err;
} signal_wait;

static void signal_wait_run(void *arg) {
  signal_wait *s = arg;
  uint8_t byte;
  for (;;) {
    ssize_t n = read(signal_pipe[0], &byte, 1);
    if (n == 1) {
      s->number = byte;
      return;
    }
    if (n < 0 && errno == EINTR) continue;
    s->err = n < 0 ? errno : EPIPE;
    return;
  }
}

int64_t ard_process_next_signal(void) {
  if (signal_pipe[0] < 0) return io_error(EINVAL);
  signal_wait s = {0, 0};
  offload_long(signal_wait_run, &s);
  return s.err ? io_error(s.err) : s.number;
}

// A program run to its end, with what it wrote, kept by the fiber that ran
// it until the fiber has taken each part.
typedef struct child_run {
  char **argv;
  uint8_t *output[2]; // what it wrote to its output and its error output
  size_t len[2], cap[2];
  int64_t status; // what it ended with, which on Windows may be any 32 bits
  int err;
} child_run;

// What names a started program: its number, or on Windows the program
// itself, held until it has been waited for.
#ifdef _WIN32
typedef HANDLE child_id;
#else
typedef pid_t child_id;
extern char **environ;
#endif

// Starting a program is done by one thread at a time, so that the pipes
// made for one are never inherited by another started meanwhile.
static pthread_mutex_t spawn_lock = PTHREAD_MUTEX_INITIALIZER;

// spawn_piped starts a program with a pipe to each of its input, output and
// error output, and leaves this program's ends of them in `ends`. Without
// `with_input` the program has no input to wait for and ends[0] is -1. It
// returns 0 or the error.
static int spawn_piped(char **argv, child_id *pid, int ends[3], int with_input) {
#ifdef _WIN32
  pthread_mutex_lock(&spawn_lock);
  int err = win_spawn(argv, pid, ends, with_input);
  pthread_mutex_unlock(&spawn_lock);
  return err;
#else
  // Which end of each pipe is the started program's.
  static const int theirs[3] = {0, 1, 1};
  int pipes[3][2] = {{-1, -1}, {-1, -1}, {-1, -1}};
  int err = 0;
  pthread_mutex_lock(&spawn_lock);
  for (int i = with_input ? 0 : 1; i < 3 && !err; i++) {
    if (pipe(pipes[i]) != 0) {
      err = errno;
      break;
    }
    fcntl(pipes[i][0], F_SETFD, FD_CLOEXEC);
    fcntl(pipes[i][1], F_SETFD, FD_CLOEXEC);
  }
  if (!err) {
    posix_spawn_file_actions_t actions;
    posix_spawn_file_actions_init(&actions);
    if (with_input) posix_spawn_file_actions_adddup2(&actions, pipes[0][theirs[0]], 0);
    else posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0);
    posix_spawn_file_actions_adddup2(&actions, pipes[1][theirs[1]], 1);
    posix_spawn_file_actions_adddup2(&actions, pipes[2][theirs[2]], 2);
    err = posix_spawnp(pid, argv[0], &actions, NULL, argv, environ);
    posix_spawn_file_actions_destroy(&actions);
  }
  for (int i = 0; i < 3; i++) {
    int *pair = pipes[i];
    if (pair[theirs[i]] >= 0) close(pair[theirs[i]]);
    int ours = pair[!theirs[i]];
    if (err && ours >= 0) {
      close(ours);
      ours = -1;
    }
    ends[i] = ours;
  }
  pthread_mutex_unlock(&spawn_lock);
  return err;
#endif
}

// child_await waits for a started program to end and leaves it for its
// status to be taken, so that what names it stays its own until then. It
// returns 0 or the error.
static int child_await(child_id pid) {
#ifdef _WIN32
  return win_await(pid);
#else
  siginfo_t info;
  while (waitid(P_PID, (id_t)pid, &info, WEXITED | WNOWAIT) < 0) {
    if (errno != EINTR) return errno;
  }
  return 0;
#endif
}

// child_reap waits for a started program to end, says what it ended with,
// and lets go of it. It returns 0 or the error.
static int child_reap(child_id pid, int64_t *ended) {
#ifdef _WIN32
  return win_reap(pid, ended);
#else
  int status = 0;
  while (waitpid(pid, &status, 0) < 0) {
    if (errno != EINTR) return errno;
  }
  // A program ended by a signal has the status a shell gives it.
  *ended = WIFEXITED(status) ? WEXITSTATUS(status) : 128 + WTERMSIG(status);
  return 0;
#endif
}

// child_signal sends a started program a signal. It returns 0 or the
// error.
static int child_signal(child_id pid, int number) {
#ifdef _WIN32
  return win_signal(pid, number);
#else
  return kill(pid, number) == 0 ? 0 : errno;
#endif
}

// output_room makes room for more of what a program wrote. It returns 0
// or the error.
static int output_room(child_run *r, int which) {
  if (r->len[which] + 4096 <= r->cap[which]) return 0;
  size_t cap = r->cap[which] ? r->cap[which] * 2 : 8192;
  uint8_t *grown = realloc(r->output[which], cap);
  if (!grown) return ENOMEM;
  r->output[which] = grown;
  r->cap[which] = cap;
  return 0;
}

#ifdef _WIN32

// A pipe cannot be waited on with another here, so each of the two is read
// to its end by a thread of its own.
typedef struct output_read {
  child_run *r;
  int which, fd, err;
} output_read;

static void *output_read_run(void *arg) {
  output_read *o = arg;
  for (;;) {
    if (!o->err) o->err = output_room(o->r, o->which);
    if (o->err) {
      // With no room to keep it, what the program writes is still read,
      // and dropped: a program left with a full pipe would never end, nor
      // close the other one.
      uint8_t dropped[4096];
      if (read(o->fd, dropped, sizeof dropped) <= 0) break;
      continue;
    }
    ssize_t n = read(o->fd, o->r->output[o->which] + o->r->len[o->which], o->r->cap[o->which] - o->r->len[o->which]);
    if (n <= 0) break;
    o->r->len[o->which] += (size_t)n;
  }
  return NULL;
}

static int read_outputs(child_run *r, int out, int err) {
  output_read first = {r, 0, out, 0}, second = {r, 1, err, 0};
  pthread_t other;
  // Read one after the other, a program that filled the second pipe while
  // the first was being read would never end. Without a thread for it
  // neither is read: the caller closes both, and the program finds nobody
  // reading what it writes.
  int unthreaded = pthread_create(&other, NULL, output_read_run, &second);
  if (unthreaded) return unthreaded;
  output_read_run(&first);
  pthread_join(other, NULL);
  return first.err ? first.err : second.err;
}

#else

// read_outputs reads what a program writes to its output and its error
// output until it has closed both. It returns 0 or the error.
static int read_outputs(child_run *r, int out, int err) {
  // Both are read as they come: a program that fills one pipe while this
  // waits on the other would never finish.
  struct pollfd from[2] = {{out, POLLIN, 0}, {err, POLLIN, 0}};
  int open = 2;
  while (open > 0) {
    if (poll(from, 2, -1) < 0) {
      if (errno == EINTR) continue;
      return errno;
    }
    for (int i = 0; i < 2; i++) {
      if (from[i].fd < 0 || !(from[i].revents & (POLLIN | POLLHUP | POLLERR))) continue;
      if (output_room(r, i) != 0) return ENOMEM;
      ssize_t n = read(from[i].fd, r->output[i] + r->len[i], r->cap[i] - r->len[i]);
      if (n > 0) {
        r->len[i] += (size_t)n;
      } else if (n == 0 || errno != EINTR) {
        from[i].fd = -1;
        open--;
      }
    }
  }
  return 0;
}

#endif

static void child_run_all(void *arg) {
  child_run *r = arg;
  int ends[3];
  child_id pid = 0;
  r->err = spawn_piped(r->argv, &pid, ends, 0);
  if (r->err) return;
  r->err = read_outputs(r, ends[1], ends[2]);
  close(ends[1]);
  close(ends[2]);
  int64_t ended = 0;
  int err = child_reap(pid, &ended);
  if (err) {
    if (!r->err) r->err = err;
    return;
  }
  r->status = ended;
}

static void argv_free(char **argv) {
  if (!argv) return;
  for (char **a = argv; *a; a++) free(*a);
  free(argv);
}

static char *c_string(ard_str s) {
  if (memchr(s.ptr, 0, (size_t)s.len)) return NULL;
  char *out = xmalloc((size_t)s.len + 1);
  memcpy(out, s.ptr, (size_t)s.len);
  out[s.len] = 0;
  return out;
}

// argv_make returns a program's name and arguments as the system takes
// them, or NULL where one of them cannot be given to it.
static char **argv_make(ard_str program, ard_list arguments) {
  char **argv = xcalloc((size_t)arguments.len + 2, sizeof *argv);
  const ard_str *given = arguments.ptr;
  int bad = !(argv[0] = c_string(program));
  for (int64_t i = 0; !bad && i < arguments.len; i++) bad = !(argv[i + 1] = c_string(given[i]));
  if (!bad) return argv;
  argv_free(argv);
  return NULL;
}

static void child_run_free(child_run *r) {
  if (!r) return;
  argv_free(r->argv);
  free(r->output[0]);
  free(r->output[1]);
  free(r);
}

int64_t ard_process_run(ard_str program, ard_list arguments) {
  fiber *f = self()->current;
  child_run_free(f->last_run);
  f->last_run = NULL;
  if (program.len == 0) return io_error(ENOENT);
  child_run *r = xcalloc(1, sizeof *r);
  r->argv = argv_make(program, arguments);
  if (!r->argv) {
    child_run_free(r);
    return io_error(EINVAL);
  }
  offload_long(child_run_all, r);
  if (r->err) {
    int64_t status = io_error(r->err);
    child_run_free(r);
    return status;
  }
  // The fiber may be on another thread by now, but it is the same fiber.
  self()->current->last_run = r;
  return r->status;
}

ard_list ard_process_run_output(int64_t which) {
  child_run *r = self()->current->last_run;
  ard_list out = {NULL, 0, 0};
  if (!r || which < 0 || which > 1 || r->len[which] == 0) return out;
  out = ard_list_make((int64_t)r->len[which], (int64_t)r->len[which], 1, 1);
  memcpy(out.ptr, r->output[which], r->len[which]);
  return out;
}

void ard_process_run_done(void) {
  fiber *f = self()->current;
  child_run_free(f->last_run);
  f->last_run = NULL;
}

// A program that was started and has not been waited for is named by a
// handle, a place in a table with the generation the place had, as an open
// file is. The system keeps a program's number for it until it is waited
// for, so a signal sent through a handle reaches that program or nothing.
typedef struct child {
  child_id pid;
  uint32_t generation;
  uint8_t started; // given out and not waited for to the end
  uint8_t waited;  // a fiber is waiting for it
  int32_t next;    // the next free place, less one
} child;

static spinlock children_lock;
static child *children;
static int32_t children_len, children_cap, children_free = -1;

static int64_t child_add(child_id pid) {
  spin_lock(&children_lock);
  int32_t index = children_free;
  if (index >= 0) {
    children_free = children[index].next;
  } else {
    if (children_len == children_cap) {
      int32_t cap = children_cap ? children_cap * 2 : 16;
      child *grown = realloc(children, (size_t)cap * sizeof *children);
      if (!grown) {
        spin_unlock(&children_lock);
        return io_error(ENOMEM);
      }
      memset(grown + children_cap, 0, (size_t)(cap - children_cap) * sizeof *children);
      children = grown;
      children_cap = cap;
    }
    index = children_len++;
  }
  child *c = &children[index];
  c->pid = pid;
  c->started = 1;
  c->waited = 0;
  c->generation++;
  int64_t handle = (int64_t)c->generation << 32 | (int64_t)(index + 1);
  spin_unlock(&children_lock);
  return handle;
}

// child_find returns the program behind a handle, or NULL for one that has
// been waited for. The lock is held.
static child *child_find(int64_t handle) {
  int32_t index = (int32_t)(handle & 0xFFFFFFFF) - 1;
  if (handle <= 0 || index < 0 || index >= children_len) return NULL;
  child *c = &children[index];
  return c->started && c->generation == (uint32_t)(handle >> 32) ? c : NULL;
}

typedef struct child_start {
  char **argv;
  child_id pid;
  int ends[3];
  int err;
} child_start;

static void child_start_run(void *arg) {
  child_start *s = arg;
  s->err = spawn_piped(s->argv, &s->pid, s->ends, 1);
}

// child_end ends a program nothing can be done with and waits for it.
static void child_end(child_id pid) {
  int64_t ended;
  child_signal(pid, SIGKILL);
  child_reap(pid, &ended);
}

// ard_process_start starts a program and returns its handle. The handles
// of the files that are its input, output and error output are left for
// ard_process_started.
int64_t ard_process_start(ard_str program, ard_list arguments) {
  if (program.len == 0) return io_error(ENOENT);
  child_start s = {.argv = argv_make(program, arguments)};
  if (!s.argv) return io_error(EINVAL);
  offload(child_start_run, &s);
  argv_free(s.argv);
  if (s.err) return io_error(s.err);
  int64_t files[3] = {0, 0, 0};
  int64_t handle = 0;
  for (int i = 0; i < 3 && handle == 0; i++) {
    files[i] = file_add(s.ends[i], 1);
    if (files[i] < 0) handle = files[i];
    else s.ends[i] = -1;
  }
  if (handle == 0) handle = child_add(s.pid);
  if (handle < 0) {
    for (int i = 0; i < 3; i++) {
      if (files[i] > 0) ard_fs_file_close(files[i]);
      if (s.ends[i] >= 0) close(s.ends[i]);
    }
    child_end(s.pid);
    return handle;
  }
  // The fiber may be on another thread by now, but it is the same fiber.
  fiber *f = self()->current;
  for (int i = 0; i < 3; i++) f->started[i] = files[i];
  return handle;
}

int64_t ard_process_started(int64_t which) {
  if (which < 0 || which > 2) return io_error(EINVAL);
  return self()->current->started[which];
}

typedef struct child_wait {
  child_id pid;
  int err;
} child_wait;

// child_wait_run waits for a program to end and leaves it for its status
// to be taken, so that its number stays its own until the table says it
// has gone.
static void child_wait_run(void *arg) {
  child_wait *w = arg;
  w->err = child_await(w->pid);
}

// ard_process_wait waits for a program to end and returns what it ended
// with. One fiber waits for a program, once.
int64_t ard_process_wait(int64_t handle) {
  child_wait w = {0, 0};
  spin_lock(&children_lock);
  child *c = child_find(handle);
  if (c && !c->waited) {
    c->waited = 1;
    w.pid = c->pid;
  }
  spin_unlock(&children_lock);
  if (w.pid == 0) return PROCESS_WAITED;
  offload_long(child_wait_run, &w);

  // The program has ended, so taking its status does not wait.
  int64_t ended = 0;
  spin_lock(&children_lock);
  if (!w.err) w.err = child_reap(w.pid, &ended);
#ifdef _WIN32
  // The program is held until it is let go of, however waiting for it went.
  else CloseHandle(w.pid);
#endif
  int32_t index = (int32_t)(handle & 0xFFFFFFFF) - 1;
  children[index].started = 0;
  children[index].next = children_free;
  children_free = index;
  spin_unlock(&children_lock);
  if (w.err) return io_error(w.err);
  return ended;
}

// ard_process_signal sends a signal to a program. One that has been waited
// for is past caring, which is no failure.
int64_t ard_process_signal(int64_t handle, int64_t number) {
  if (number <= 0 || number > 255) return io_error(EINVAL);
  int err = 0;
  spin_lock(&children_lock);
  child *c = child_find(handle);
  if (c) err = child_signal(c->pid, (int)number);
  spin_unlock(&children_lock);
  return io_error(err);
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// test_note adds a line to the results, in one write, so that a test that
// ends the program right after leaves it whole.
static void test_note(int results, const char *line, const uint8_t *more, size_t more_len) {
  if (results < 0) return;
  struct iovec parts[3] = {{(void *)line, strlen(line)}, {(void *)more, more_len}, {(void *)"\n", more ? 1 : 0}};
  (void)!writev(results, parts, more ? 3 : 1);
}

void ard_rt_run_tests(const ard_test_fn *tests, int64_t count) {
  const char *from = getenv("ARD_TEST_FIRST");
  int64_t first = from ? strtoll(from, NULL, 10) : 0;
  const char *path = getenv("ARD_TEST_RESULTS");
  int results = path && *path ? open_retrying(path, O_WRONLY | O_CREAT | O_APPEND, 0644) : -1;
  int fail_fast = getenv("ARD_TEST_FAIL_FAST") != NULL;
  char line[96];
  for (int64_t n = first < 0 ? 0 : first; n < count; n++) {
    snprintf(line, sizeof line, "start %lld\n", (long long)n);
    test_note(results, line, NULL, 0);
    ard_str message = {(const uint8_t *)"", 0};
    // A test is timed on the real clock, and a clock it made virtual is
    // real again for the next.
    uint64_t began = now_ns() - atomic_load(&time_skew);
    int passed = tests[n](&message);
    uint64_t took = now_ns() - atomic_load(&time_skew) - began;
    atomic_store(&virtual_time, virtual_always);
    if (passed) {
      snprintf(line, sizeof line, "pass %lld %llu\n", (long long)n, (unsigned long long)took);
      test_note(results, line, NULL, 0);
      continue;
    }
    snprintf(line, sizeof line, "fail %lld %llu %lld\n", (long long)n, (unsigned long long)took, (long long)message.len);
    test_note(results, line, message.ptr, (size_t)message.len);
    if (fail_fast) break;
  }
  if (results >= 0) close(results);
}

// ---------------------------------------------------------------------------
// Channels
//
// A channel is guarded by its own lock. A fiber that has to wait puts a
// waiter on the channel's queue and parks without letting go of the lock:
// the lock is released once the fiber's stack is no longer in use, so the
// fiber that completes the wait never resumes one that is still running.
// ---------------------------------------------------------------------------

typedef struct wait_state {
  // Set by the first channel to complete the wait. A select waits on
  // several channels at once, and only one of them may have it.
  _Atomic uint8_t done;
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
  spinlock lock;
  size_t elem_size;
  int64_t cap, len, head;
  uint8_t *buffer;
  uint8_t closed;
  // handles counts the values that refer to the channel, in a program that
  // frees its values. A collected program never reads it.
  _Atomic int64_t handles;
  waiter *recvq, *recvq_tail;
  waiter *sendq, *sendq_tail;
} ard_chan;

void *ard_chan_new(int64_t capacity, size_t elem_size, uint8_t leaf) {
  if (capacity < 0) ard_panic_cstr("channel capacity must not be negative");
  ard_chan *c = ard_alloc(sizeof *c);
  c->elem_size = elem_size ? elem_size : 1;
  c->cap = capacity;
  atomic_store(&c->handles, 1);
  if (capacity > 0) c->buffer = alloc_elems((size_t)capacity, c->elem_size, leaf);
  return c;
}

void *ard_chan_retain(void *chan) {
  if (chan) atomic_fetch_add(&((ard_chan *)chan)->handles, 1);
  return chan;
}

void ard_chan_release(void *chan, void (*drop)(void *)) {
  ard_chan *c = chan;
  if (!c || atomic_fetch_sub(&c->handles, 1) > 1) return;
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

// dequeue removes the first waiter whose wait is not over, and claims it.
static waiter *dequeue(waiter **head, waiter **tail) {
  while (*head) {
    waiter *w = *head;
    *head = w->next;
    if (!*head) *tail = NULL;
    uint8_t waiting = 0;
    if (atomic_compare_exchange_strong(&w->state->done, &waiting, 1)) return w;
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

// complete ends a claimed wait and returns the fiber to make ready. The
// caller does that after it has let go of the channel, so that waking a
// thread does not hold up the channel's other users.
static fiber *complete(waiter *w, uint8_t ok) {
  w->state->ok = ok;
  w->state->which = w->index;
  return w->f;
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

// try_send sends without blocking and reports whether it did. The channel
// is locked. *wake is set to a fiber the caller must make ready.
static int try_send(ard_chan *c, const void *value, fiber **wake) {
  if (c->closed) ard_panic_cstr("send on closed channel");
  waiter *w = dequeue(&c->recvq, &c->recvq_tail);
  if (w) {
    memcpy(w->slot, value, c->elem_size);
    *wake = complete(w, 1);
    return 1;
  }
  if (c->len < c->cap) {
    buffer_push(c, value);
    return 1;
  }
  return 0;
}

// try_recv receives without blocking. It returns 0 when it would block,
// 1 for a value, and 2 when the channel is closed and drained. The channel
// is locked. *wake is set to a fiber the caller must make ready.
static int try_recv(ard_chan *c, void *out, fiber **wake) {
  if (c->len > 0) {
    buffer_pop(c, out);
    waiter *w = dequeue(&c->sendq, &c->sendq_tail);
    if (w) {
      buffer_push(c, w->slot);
      *wake = complete(w, 1);
    }
    return 1;
  }
  waiter *w = dequeue(&c->sendq, &c->sendq_tail);
  if (w) {
    memcpy(out, w->slot, c->elem_size);
    *wake = complete(w, 1);
    return 1;
  }
  if (c->closed) {
    memset(out, 0, c->elem_size);
    return 2;
  }
  return 0;
}

static _Noreturn void block_forever(void) {
  for (;;) park(NULL, NULL);
}

static void unlock_chan(void *chan) { spin_unlock(&((ard_chan *)chan)->lock); }

void ard_chan_send(void *chan, const void *value) {
  ard_chan *c = chan;
  if (!c) block_forever();
  fiber *wake = NULL;
  spin_lock(&c->lock);
  if (try_send(c, value, &wake)) {
    spin_unlock(&c->lock);
    if (wake) ready(wake);
    return;
  }
  wait_state state = {0};
  waiter w = {self()->current, (void *)value, 0, &state, NULL};
  enqueue(&c->sendq, &c->sendq_tail, &w);
  park(unlock_chan, c);
  if (!state.ok) ard_panic_cstr("send on closed channel");
}

uint8_t ard_chan_recv(void *chan, void *out) {
  ard_chan *c = chan;
  if (!c) block_forever();
  fiber *wake = NULL;
  spin_lock(&c->lock);
  int got = try_recv(c, out, &wake);
  if (got) {
    spin_unlock(&c->lock);
    if (wake) ready(wake);
    return got == 1;
  }
  wait_state state = {0};
  waiter w = {self()->current, out, 0, &state, NULL};
  enqueue(&c->recvq, &c->recvq_tail, &w);
  park(unlock_chan, c);
  return state.ok;
}

void ard_chan_close(void *chan) {
  ard_chan *c = chan;
  if (!c) ard_panic_cstr("close of nil channel");
  spin_lock(&c->lock);
  if (c->closed) ard_panic_cstr("close of closed channel");
  c->closed = 1;
  // The fibers to wake are chained through the link a parked fiber has no
  // other use for.
  fiber *woken = NULL;
  waiter *w;
  while ((w = dequeue(&c->recvq, &c->recvq_tail))) {
    memset(w->slot, 0, c->elem_size);
    fiber *f = complete(w, 0);
    f->next = woken;
    woken = f;
  }
  while ((w = dequeue(&c->sendq, &c->sendq_tail))) {
    fiber *f = complete(w, 0);
    f->next = woken;
    woken = f;
  }
  spin_unlock(&c->lock);
  while (woken) {
    fiber *next = woken->next;
    ready(woken);
    woken = next;
  }
}

// The channels of a select, each once, in the order they are locked. Every
// select locks in the same order, by address, so two of them never wait on
// each other.
typedef struct chan_set {
  ard_chan **chans;
  int64_t count;
} chan_set;

static void lock_all(chan_set *set) {
  for (int64_t i = 0; i < set->count; i++) spin_lock(&set->chans[i]->lock);
}

// unlock_all may be running while the select it belongs to is resumed on
// another worker, and the set lives on that select's stack. The select
// cannot return before it has taken every lock again, so the set is good
// until the last lock is let go, and is not read after that.
static void unlock_all(void *arg) {
  chan_set *set = arg;
  ard_chan **chans = set->chans;
  for (int64_t i = set->count; i-- > 0;) {
    ard_chan *c = chans[i];
    spin_unlock(&c->lock);
  }
}

int64_t ard_select(ard_select_arm *arms, int64_t count, uint8_t has_default) {
  chan_set set = {alloca((size_t)(count ? count : 1) * sizeof(ard_chan *)), 0};
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    int64_t at = 0;
    while (at < set.count && set.chans[at] < c) at++;
    if (at < set.count && set.chans[at] == c) continue;
    memmove(&set.chans[at + 1], &set.chans[at], (size_t)(set.count - at) * sizeof(ard_chan *));
    set.chans[at] = c;
    set.count++;
  }

  lock_all(&set);
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    fiber *wake = NULL;
    if (arms[i].kind == 1) {
      if (!try_send(c, arms[i].value, &wake)) continue;
    } else {
      int got = try_recv(c, arms[i].value, &wake);
      if (!got) continue;
      arms[i].ok = got == 1;
    }
    unlock_all(&set);
    if (wake) ready(wake);
    return i;
  }
  if (has_default) {
    unlock_all(&set);
    return -1;
  }

  wait_state state = {0};
  waiter *waiters = alloca((size_t)(count ? count : 1) * sizeof *waiters);
  fiber *me = self()->current;
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    waiters[i] = (waiter){me, arms[i].value, i, &state, NULL};
    if (arms[i].kind == 1) enqueue(&c->sendq, &c->sendq_tail, &waiters[i]);
    else enqueue(&c->recvq, &c->recvq_tail, &waiters[i]);
  }
  park(unlock_all, &set);
  // The waiters are about to go out of scope; take them off every queue.
  lock_all(&set);
  for (int64_t i = 0; i < count; i++) {
    ard_chan *c = arms[i].chan;
    if (!c) continue;
    if (arms[i].kind == 1) unlink_waiter(&c->sendq, &c->sendq_tail, &waiters[i]);
    else unlink_waiter(&c->recvq, &c->recvq_tail, &waiters[i]);
  }
  unlock_all(&set);
  if (arms[state.which].kind == 1 && !state.ok) ard_panic_cstr("send on closed channel");
  arms[state.which].ok = state.ok;
  return state.which;
}

// ---------------------------------------------------------------------------
// Embedded files
//
// A set's entries are in order of path, byte by byte, so a file is found by
// halving and the entries under a directory lie together.
// ---------------------------------------------------------------------------

// embed_valid reports whether a path is one a filesystem takes: parts
// separated by single slashes, none of them empty, "." or "..", or the
// whole path ".", which is the filesystem's root.
static int embed_valid(ard_str path) {
  if (path.len == 1 && path.ptr[0] == '.') return 1;
  if (path.len == 0) return 0;
  int64_t start = 0;
  for (int64_t i = 0; i <= path.len; i++) {
    if (i < path.len && path.ptr[i] != '/') continue;
    int64_t n = i - start;
    if (n == 0) return 0;
    if (n == 1 && path.ptr[start] == '.') return 0;
    if (n == 2 && path.ptr[start] == '.' && path.ptr[start + 1] == '.') return 0;
    start = i + 1;
  }
  return 1;
}

// A path within a filesystem as its two parts, the directory the
// filesystem looks from and the path given, which together are the path
// from the root of the set.
typedef struct {
  ard_str dir, rest;
} embed_path;

static embed_path embed_full(const ard_embed_fs *fs, ard_str path) {
  if (path.len == 1 && path.ptr[0] == '.') path.len = 0;
  return (embed_path){fs->dir, path};
}

static int64_t embed_len(embed_path p) { return p.dir.len + (p.dir.len && p.rest.len ? 1 : 0) + p.rest.len; }

static uint8_t embed_at(embed_path p, int64_t i) {
  if (i < p.dir.len) return p.dir.ptr[i];
  if (p.rest.len == 0) return 0;
  if (i == p.dir.len && p.dir.len) return '/';
  return p.rest.ptr[i - p.dir.len - (p.dir.len ? 1 : 0)];
}

// embed_cmp orders an entry's path against a wanted one. With under set
// the wanted path is taken to end in a slash, and an entry that begins
// with it is equal: it lies under that directory.
static int embed_cmp(ard_str have, embed_path want, int under) {
  int64_t n = embed_len(want), total = n + (under && n ? 1 : 0);
  for (int64_t i = 0; i < total; i++) {
    if (i >= have.len) return -1;
    uint8_t w = i < n ? embed_at(want, i) : '/';
    if (have.ptr[i] != w) return have.ptr[i] < w ? -1 : 1;
  }
  if (under) return 0;
  return have.len == total ? 0 : 1;
}

// embed_first is the first entry that is not before the wanted path.
static int64_t embed_first(const ard_embed_fs *fs, embed_path want, int under) {
  int64_t lo = 0, hi = fs->count;
  while (lo < hi) {
    int64_t mid = lo + (hi - lo) / 2;
    if (embed_cmp(fs->entries[mid].path, want, under) < 0) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

static const ard_embed_entry *embed_file(const ard_embed_fs *fs, embed_path want) {
  int64_t i = embed_first(fs, want, 0);
  if (i < fs->count && embed_cmp(fs->entries[i].path, want, 0) == 0) return &fs->entries[i];
  return NULL;
}

// embed_dir is the first entry under a directory, or -1 when there is no
// such directory. The root is a directory even when it holds nothing.
static int64_t embed_dir(const ard_embed_fs *fs, embed_path want) {
  int64_t i = embed_first(fs, want, 1);
  if (i < fs->count && embed_cmp(fs->entries[i].path, want, 1) == 0) return i;
  return embed_len(want) == 0 ? i : -1;
}

static uint8_t embed_fail(ard_str *problem, const char *op, ard_str path, const char *why) {
  size_t a = strlen(op), b = strlen(why);
  uint8_t *p = alloc_bytes(a + 1 + (size_t)path.len + 2 + b + 1);
  size_t n = 0;
  memcpy(p + n, op, a), n += a;
  p[n++] = ' ';
  if (path.len) memcpy(p + n, path.ptr, (size_t)path.len), n += (size_t)path.len;
  p[n++] = ':', p[n++] = ' ';
  memcpy(p + n, why, b), n += b;
  p[n] = 0;
  *problem = (ard_str){p, (int64_t)n};
  return 0;
}

uint8_t ard_embed_read(const ard_embed_fs *fs, ard_str path, uint8_t text, ard_str *out, ard_str *problem) {
  if (!embed_valid(path)) return embed_fail(problem, "read", path, "invalid argument");
  embed_path want = embed_full(fs, path);
  const ard_embed_entry *e = embed_file(fs, want);
  if (!e) {
    if (embed_dir(fs, want) >= 0) return embed_fail(problem, "read", path, "is a directory");
    return embed_fail(problem, "open", path, "file does not exist");
  }
  if (text && !utf8_valid(e->data, (size_t)e->size)) return embed_fail(problem, "read_text", path, "invalid argument");
  *out = (ard_str){e->size ? e->data : (const uint8_t *)"", e->size};
  return 1;
}

// embed_base is the last part of a path.
static ard_str embed_base(ard_str path) {
  int64_t start = path.len;
  while (start > 0 && path.ptr[start - 1] != '/') start--;
  return (ard_str){path.ptr + start, path.len - start};
}

uint8_t ard_embed_stat(const ard_embed_fs *fs, ard_str path, ard_str *name, uint8_t *is_dir, int64_t *size, ard_str *problem) {
  if (!embed_valid(path)) return embed_fail(problem, "open", path, "invalid argument");
  embed_path want = embed_full(fs, path);
  const ard_embed_entry *e = embed_file(fs, want);
  if (e) {
    *name = embed_base(e->path);
    *is_dir = 0;
    *size = e->size;
    return 1;
  }
  int64_t first = embed_dir(fs, want);
  if (first < 0) return embed_fail(problem, "open", path, "file does not exist");
  *is_dir = 1;
  *size = 0;
  if (want.rest.len == 0) {
    *name = (ard_str){(const uint8_t *)".", 1};
    return 1;
  }
  // The name is read out of an entry under the directory, whose path
  // begins with the directory's.
  ard_str whole = fs->entries[first].path;
  whole.len = embed_len(want);
  *name = embed_base(whole);
  return 1;
}

uint8_t ard_embed_sub(const ard_embed_fs *fs, ard_str path, ard_embed_fs *out, ard_str *problem) {
  if (!embed_valid(path)) return embed_fail(problem, "open", path, "invalid argument");
  embed_path want = embed_full(fs, path);
  if (embed_file(fs, want)) return embed_fail(problem, "sub", path, "invalid argument: not a directory");
  int64_t first = embed_dir(fs, want);
  if (first < 0) return embed_fail(problem, "open", path, "file does not exist");
  *out = *fs;
  if (embed_len(want) > 0) {
    // The directory's path is the start of the path of any entry under it.
    out->dir = fs->entries[first].path;
    out->dir.len = embed_len(want);
  }
  return 1;
}

static int embed_by_name(const void *a, const void *b) {
  const ard_embed_dirent *x = a, *y = b;
  int64_t n = x->name.len < y->name.len ? x->name.len : y->name.len;
  int order = n ? memcmp(x->name.ptr, y->name.ptr, (size_t)n) : 0;
  if (order) return order;
  return x->name.len < y->name.len ? -1 : x->name.len > y->name.len;
}

uint8_t ard_embed_read_dir(const ard_embed_fs *fs, ard_str path, ard_list *out, ard_str *problem) {
  if (!embed_valid(path)) return embed_fail(problem, "read", path, "invalid argument");
  embed_path want = embed_full(fs, path);
  if (embed_file(fs, want)) return embed_fail(problem, "read", path, "not a directory");
  int64_t first = embed_dir(fs, want);
  if (first < 0) return embed_fail(problem, "open", path, "file does not exist");
  // Everything under the directory lies together, and so does everything
  // under each thing it holds, so a name that differs from the one before
  // is a new one.
  int64_t skip = embed_len(want) + (embed_len(want) ? 1 : 0), last = first;
  while (last < fs->count && embed_cmp(fs->entries[last].path, want, 1) == 0) last++;
  ard_list list = ard_list_make(0, last - first, sizeof(ard_embed_dirent), 0);
  ard_embed_dirent *held = list.ptr;
  for (int64_t i = first; i < last; i++) {
    ard_str rest = {fs->entries[i].path.ptr + skip, fs->entries[i].path.len - skip};
    int64_t n = 0;
    while (n < rest.len && rest.ptr[n] != '/') n++;
    ard_embed_dirent entry = {{rest.ptr, n}, n < rest.len};
    if (list.len > 0 && embed_by_name(&held[list.len - 1], &entry) == 0) continue;
    held[list.len++] = entry;
  }
  // In order of path a name comes before the same name with more after
  // it only when what follows sorts after a slash: `a.txt` is before `a/b`.
  qsort(held, (size_t)list.len, sizeof *held, embed_by_name);
  *out = list;
  return 1;
}

// ---------------------------------------------------------------------------
// C imports (ADR 0136)
// ---------------------------------------------------------------------------

// A call into C (ADR 0137). The fiber's worker counts as stopped for the
// collector while C runs, so the collector does not wait for C, and the
// fiber is bound to the worker until C returns. C runs on the worker
// thread's own stack, as cgo runs it, below where the worker's scheduler
// is suspended, and the main fiber's C on the process stack it already
// runs on. The call's frame, its arguments and its result, is copied for
// C to memory the collector does not scan, below where the fiber's stack
// is in use, and copied back once the worker is running again: C writes
// nothing the collector may be reading.

typedef struct c_request {
  void (*call)(void *);
  void *frame;
  size_t size;
  worker *w;
} c_request;

// c_run makes the call, on the stack C runs on.
static void c_run(void *arg) {
  c_request *r = arg;
  void *copy = alloca(r->size);
  memcpy(copy, r->frame, r->size);
  r->call(copy);
  leave_safe(r->w);
  memcpy(r->frame, copy, r->size);
}

// c_stack_top is where on its thread's stack a fiber's call into C starts,
// or NULL for a call that runs on the fiber's own stack.
static void *c_stack_top(worker *w, fiber *f) {
#ifdef ARD_C_STACK
  if (f == &main_fiber) return NULL;
  // Below the C that called back, for a call made from a callback.
  if (w->c_next) return (uint8_t *)w->c_next - 128;
  if (!w->sched_sp) return NULL;
  // Below what the suspended scheduler keeps there.
  return (uint8_t *)w->sched_sp - 256;
#else
  (void)w;
  (void)f;
  return NULL;
#endif
}

__attribute__((noinline)) static void c_call_stopped(void (*call)(void *), void *frame, size_t size) {
  worker *w = self();
  fiber *f = w->current;
  volatile uintptr_t marker = 0;
  c_request r = {call, frame, size, w};
  void *fiber_sp = w->c_fiber_sp;
  uint8_t direct = w->c_direct;
  uint8_t in_c = atomic_load_explicit(&w->in_c, memory_order_relaxed);
  f->c_depth++;
  atomic_store_explicit(&w->in_c, 1, memory_order_relaxed);
  void *top = c_stack_top(w, f);
  w->c_direct = top == NULL;
  w->c_fiber_sp = (void *)&marker;
  w->safe_sp = (void *)&marker;
  atomic_store(&w->safe, 1);
#ifdef ARD_C_STACK
  if (top) ard_call_on(c_run, &r, top, &w->c_fiber_sp);
  else c_run(&r);
#else
  c_run(&r);
#endif
  w->c_fiber_sp = fiber_sp;
  w->c_direct = direct;
  atomic_store_explicit(&w->in_c, in_c, memory_order_relaxed);
  f->c_depth--;
}

void ard_c_call(void (*call)(void *), void *frame, size_t size) {
  // A virtual clock stands still while C runs, as it does for any call
  // that waits, and a program waiting on C is not deadlocked.
  atomic_fetch_add(&calls_out, 1);
  jmp_buf registers;
  spill_registers(registers);
  __builtin_unwind_init();
  c_call_stopped(call, frame, size);
  __asm__ volatile("" : : "r"(&registers) : "memory");
  atomic_fetch_sub(&calls_out, 1);
}

// park_in_callback parks a fiber that runs a callback from C on a worker
// whose thread's stack holds that C. The thread waits for the fiber, which
// is bound to it until then; the worker runs nothing else meanwhile. A
// program in which every worker that runs fibers waits so can never go on.
__attribute__((noinline)) static void park_in_callback_stopped(worker *w, fiber *f, void (*after)(void *), void *arg) {
  volatile uintptr_t marker = 0;
  f->bound = w;
  atomic_fetch_add(&nbound, 1);
  atomic_store(&w->blocked_in, f->callback);
  w->safe_sp = (void *)&marker;
  atomic_store(&w->safe, 1);
  // What this worker has queued is for the others now.
  for (fiber *queued; (queued = run_get(w));) shared_put(queued, queued, 1);
  wake_one();
  if (after) after(arg);
  fiber *resumed = wait_bound(w, &nblocked);
  (void)resumed;
  atomic_store(&w->blocked_in, NULL);
  f->bound = NULL;
  atomic_fetch_sub(&nbound, 1);
  leave_safe(w);
}

static void park_in_callback(worker *w, fiber *f, void (*after)(void *), void *arg) {
  jmp_buf registers;
  spill_registers(registers);
  __builtin_unwind_init();
  park_in_callback_stopped(w, f, after, arg);
  __asm__ volatile("" : : "r"(&registers) : "memory");
}

// A callback: C calling a function the program exports (ADR 0137). C that
// a fiber called runs the function on that fiber, back on its own stack,
// with the worker running for as long as it does. C on a thread of its own
// starts a fiber for it and waits until the fiber is done; a thread C made
// could later be made a worker of its own instead, without a change to
// programs.

__attribute__((noinline)) static void export_run(worker *w, fiber *f, void (*body)(void *), void *frame, const char *name) {
  void *fiber_sp = w->c_fiber_sp;
  uint8_t direct = w->c_direct;
  void *next = w->c_next;
  const char *callback = f->callback;
  uint8_t in_c = atomic_load_explicit(&w->in_c, memory_order_relaxed);
  leave_safe(w);
  atomic_store_explicit(&w->in_c, 0, memory_order_relaxed);
  // The call into C that called back is not waiting while its callback
  // runs, so a virtual clock may move for what the callback waits on.
  atomic_fetch_sub(&calls_out, 1);
  f->callback = name;
#ifdef ARD_C_STACK
  if (!direct) {
    // Back to the fiber's stack, below where it called C. A call into C
    // that the callback makes starts below this C.
    ard_call_on(body, frame, (uint8_t *)fiber_sp - 128, &w->c_next);
  } else {
    body(frame);
  }
#else
  body(frame);
#endif
  f->callback = callback;
  atomic_fetch_add(&calls_out, 1);
  atomic_store_explicit(&w->in_c, in_c, memory_order_relaxed);
  w->c_next = next;
  w->c_fiber_sp = fiber_sp;
  w->c_direct = direct;
  w->safe_sp = fiber_sp;
  atomic_store(&w->safe, 1);
}

typedef struct foreign_call {
  void (*body)(void *);
  void *frame;
  pthread_mutex_t lock;
  pthread_cond_t finished;
  int done;
} foreign_call;

static uint8_t foreign_run(void *env) {
  foreign_call *call = env;
  call->body(call->frame);
  pthread_mutex_lock(&call->lock);
  call->done = 1;
  pthread_cond_signal(&call->finished);
  pthread_mutex_unlock(&call->lock);
  return 0;
}

static void foreign_export_call(void (*body)(void *), void *frame, const char *name) {
  foreign_call call = {body, frame};
  pthread_mutex_init(&call.lock, NULL);
  pthread_cond_init(&call.finished, NULL);
  fiber *f = calloc(1, sizeof *f);
  if (!f) ard_panic_cstr("out of memory");
  f->fn = (void *)foreign_run;
  f->env = &call;
  f->foreign = 1;
  f->callback = name;
  start_workers();
  shared_put(f, f, 1);
  wake_one();
  pthread_mutex_lock(&call.lock);
  while (!call.done) pthread_cond_wait(&call.finished, &call.lock);
  pthread_mutex_unlock(&call.lock);
  pthread_cond_destroy(&call.finished);
  pthread_mutex_destroy(&call.lock);
}

void ard_export_call(void (*body)(void *), void *frame, const char *name) {
  worker *w = tls_worker;
  if (!w) {
    foreign_export_call(body, frame, name);
    return;
  }
  fiber *f = w->current;
  if (!f || f->c_depth == 0) {
    char message[256];
    snprintf(message, sizeof message, "C called %s on a thread that runs Ard, outside a call into C", name);
    ard_panic_cstr(message);
  }
  export_run(w, f, body, frame, name);
}

void ard_c_free(uint64_t p) { free((void *)(uintptr_t)p); }

// The live handles, in a table of their addresses and boxes that is open
// addressed: an address of 0 is a free slot, and a box of NULL a deleted
// one. The collector marks every box in it. In a program without the
// collector a handle owns its value, which drop frees: lends counts the
// statements its value is lent to, and a handle deleted while it is lent
// stays, marked deleted, until the last lend ends.
typedef struct handle_slot {
  uintptr_t address;
  void *box;
  ard_str type;
  void (*drop)(void *);
  int64_t lends;
  uint8_t deleted;
} handle_slot;

static pthread_mutex_t handles_lock = PTHREAD_MUTEX_INITIALIZER;
static handle_slot *handles;
static size_t handles_cap, handles_used, handles_live;
// The block of addresses handles are handed out from, a byte each: a
// gigabyte on a 64-bit system, reserved and never made usable.
static uint8_t *handle_block;
static size_t handle_next, handle_size;
#define HANDLE_BLOCK ((size_t)1 << (14 + 2 * sizeof(void *)))

static size_t handle_hash(uintptr_t address, size_t cap) {
  uint64_t h = (uint64_t)address * 0x9E3779B97F4A7C15ull;
  return (size_t)(h >> 17) & (cap - 1);
}

static handle_slot *handle_find(uintptr_t address) {
  if (!handles || address == 0) return NULL;
  for (size_t i = handle_hash(address, handles_cap);; i = (i + 1) & (handles_cap - 1)) {
    handle_slot *s = &handles[i];
    if (s->address == address) return s;
    if (s->address == 0) return NULL;
  }
}

static void handle_insert(uintptr_t address, void *box, ard_str type, void (*drop)(void *)) {
  if ((handles_used + 1) * 4 > handles_cap * 3) {
    // Grows when live handles fill half of it, and is only rehashed
    // otherwise, to drop the deleted slots.
    size_t cap = handles_cap ? handles_cap : 64;
    while ((handles_live + 1) * 2 > cap) cap *= 2;
    handle_slot *old = handles;
    size_t old_cap = handles_cap;
    handle_slot *fresh = calloc(cap, sizeof *fresh);
    if (!fresh) ard_panic_cstr("out of memory");
    for (size_t i = 0; i < old_cap; i++) {
      if (!old[i].box) continue;
      size_t j = handle_hash(old[i].address, cap);
      while (fresh[j].address) j = (j + 1) & (cap - 1);
      fresh[j] = old[i];
    }
    // The collector reads the table with the world stopped, and no worker
    // stops while it holds the lock, so the old table can go.
    handles = fresh;
    handles_cap = cap;
    handles_used = handles_live;
    free(old);
  }
  size_t i = handle_hash(address, handles_cap);
  while (handles[i].address) i = (i + 1) & (handles_cap - 1);
  handles[i] = (handle_slot){address, box, type, drop, 0, 0};
  handles_used++;
  handles_live++;
}

static uintptr_t handle_address(void) {
  if (!handle_block || handle_next == handle_size) {
#ifdef _WIN32
    uint8_t *block = VirtualAlloc(NULL, HANDLE_BLOCK, MEM_RESERVE, PAGE_NOACCESS);
#else
    uint8_t *block = mmap(NULL, HANDLE_BLOCK, PROT_NONE, MAP_PRIVATE | MAP_ANON | MAP_NORESERVE, -1, 0);
    if (block == MAP_FAILED) block = NULL;
#endif
    if (!block) ard_panic_cstr("ard/c: no address space for a handle");
    handle_block = block;
    handle_next = 0;
    handle_size = HANDLE_BLOCK;
  }
  return (uintptr_t)(handle_block + handle_next++);
}

uint64_t ard_c_handle_new(void *box, ard_str type, void (*drop)(void *)) {
  pthread_mutex_lock(&handles_lock);
  uintptr_t address = handle_address();
  handle_insert(address, box, type, drop);
  pthread_mutex_unlock(&handles_lock);
  return (uint64_t)address;
}

// handle_live is the live slot of handle, of a value of type, or panics,
// with the table unlocked. what is "use" or "delete".
static handle_slot *handle_live(uint64_t handle, ard_str type, const char *what) {
  handle_slot *s = handle_find((uintptr_t)handle);
  char message[256];
  if (!s || !s->box || s->deleted) {
    pthread_mutex_unlock(&handles_lock);
    snprintf(message, sizeof message, "ard/c: %s of a deleted or invalid c::Handle", what);
    ard_panic_cstr(message);
  }
  if (s->type.len != type.len || memcmp(s->type.ptr, type.ptr, (size_t)type.len) != 0) {
    ard_str held = s->type;
    pthread_mutex_unlock(&handles_lock);
    snprintf(message, sizeof message, "ard/c: %s of a c::Handle<%.*s> as a c::Handle<%.*s>", what, (int)held.len,
             (const char *)held.ptr, (int)type.len, (const char *)type.ptr);
    ard_panic_cstr(message);
  }
  return s;
}

void *ard_c_handle_value(uint64_t handle, ard_str type, uint8_t lend) {
  pthread_mutex_lock(&handles_lock);
  handle_slot *s = handle_live(handle, type, "use");
  if (lend) s->lends++;
  void *box = s->box;
  pthread_mutex_unlock(&handles_lock);
  return box;
}

// handle_remove takes s out of the table, and frees what it owns once the
// table is unlocked: its drop may take a while, and runs Ard's code.
static void handle_remove(handle_slot *s) {
  void *box = s->box;
  void (*drop)(void *) = s->drop;
  s->box = NULL;
  s->deleted = 0;
  handles_live--;
  pthread_mutex_unlock(&handles_lock);
  if (drop) {
    drop(box);
    ard_free(box);
  }
}

void ard_c_handle_return(uint64_t handle) {
  pthread_mutex_lock(&handles_lock);
  handle_slot *s = handle_find((uintptr_t)handle);
  if (!s || !s->box || s->lends <= 0) {
    pthread_mutex_unlock(&handles_lock);
    ard_panic_cstr("internal error: the value of a c::Handle was given back without a lend");
  }
  if (--s->lends == 0 && s->deleted) {
    handle_remove(s);
    return;
  }
  pthread_mutex_unlock(&handles_lock);
}

void ard_c_handle_delete(uint64_t handle, ard_str type) {
  pthread_mutex_lock(&handles_lock);
  handle_slot *s = handle_live(handle, type, "delete");
  if (s->lends > 0) {
    // Freed when the last statement it is lent to ends.
    s->deleted = 1;
    pthread_mutex_unlock(&handles_lock);
    return;
  }
  handle_remove(s);
}

static void mark_handles(void) {
  for (size_t i = 0; i < handles_cap; i++) {
    if (handles[i].box) mark_word((uintptr_t)handles[i].box);
  }
}

ard_list ard_c_list(uint64_t p, int64_t count, size_t elem_size, uint8_t leaf) {
  if (count < 0) ard_panic_cstr("ard/c: c::list with a negative count");
  if (count == 0) return ard_list_make(0, 0, elem_size, leaf);
  if (elem_size > 0 && (uint64_t)count > (SIZE_MAX >> 1) / elem_size)
    ard_panic_cstr("ard/c: c::list of more elements than memory holds");
  if (!p) ard_panic_cstr("ard/c: c::list of NULL with a count other than zero");
  return ard_list_from((const void *)(uintptr_t)p, count, elem_size, leaf);
}

uint8_t ard_c_string(uint64_t p, int64_t len, uint8_t has_len, ard_str *out) {
  if (!p) return 0;
  if (!has_len) {
    *out = str_cstr((const char *)(uintptr_t)p);
    return 1;
  }
  if (len < 0) ard_panic_cstr("ard/c: c::string with a negative length");
  *out = str_new((const void *)(uintptr_t)p, len);
  return 1;
}
