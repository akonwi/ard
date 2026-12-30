// Layouts in Go of C's structs: cgo pads where C lays a field out past
// where Go would, holds a union as its bytes, and drops what Go cannot lay
// out as C does, such as bitfields and misaligned fields.
#include <stdint.h>

typedef union { double d; int i; } value;
typedef struct { double x; int kind; value v; } tagged;
typedef struct { int kind; value v; } loose;
typedef struct { char c; int n : 3; int m : 5; int after; } bits;
typedef struct __attribute__((packed)) { char c; double x; int n; } tight;
typedef struct { char c; int32_t wide __attribute__((aligned(16))); char tail; } spaced;
typedef struct { int n; char data[]; } flexible;
struct inner_s { char c; double d; };
typedef struct { char c; struct inner_s in; char tail[3]; } outer;
typedef struct { char c; _Bool b; int16_t s; int64_t l; float f; void *p; void (*fn)(void); } scalars;
typedef struct { short s; } __attribute__((aligned(8))) over;
typedef struct { char c; over o; } holds_over;
struct tagged_s { int range; value v; double d; };
typedef struct tagged_s tagged_t;
// A macro named like a field does not move it.
typedef struct { char c; int count; double total; } counted;
#define count total
int use_tagged(tagged t, loose l, bits b, tight p, spaced s, flexible *f);
int use_outer(outer o, scalars s, holds_over h, tagged_t *t, counted n);
