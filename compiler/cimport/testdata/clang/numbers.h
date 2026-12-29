// Numbers as C spells them, through typedefs, enums and macros.
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef enum { LOW = -2, MID, HIGH = 7 } level;
enum color { RED, GREEN = 4, BLUE };
typedef unsigned int count_t;
typedef count_t total_t;

int8_t n_i8(int8_t a);
uint8_t n_u8(uint8_t a);
int16_t n_i16(int16_t a);
uint16_t n_u16(uint16_t a);
int32_t n_i32(int32_t a);
uint32_t n_u32(uint32_t a);
int64_t n_i64(int64_t a);
uint64_t n_u64(uint64_t a);
size_t n_size(size_t a);
uintptr_t n_uintptr(uintptr_t a);
intptr_t n_intptr(intptr_t a);
signed char n_schar(signed char a);
unsigned char n_uchar(unsigned char a);
short n_short(unsigned short a);
long n_long(unsigned long a);
long long n_llong(unsigned long long a);
unsigned n_unsigned(signed s);
float n_float(float a);
double n_double(double a);
bool n_bool(bool a);
_Bool n_Bool(_Bool a);
level n_level(level l);
enum color n_color(enum color c);
total_t n_total(count_t c);
void n_void(void);

#define N_INT 42
#define N_NEG (-1)
#define N_SHIFT (1 << 4)
#define N_HEX 0x10u
#define N_CHAR 'a'
#define N_LONG 5000000000L
#define N_CAST ((unsigned long)5)
#define N_EXPR (N_INT * 2 + N_SHIFT)
#define N_FLOAT 1.5
#define N_EXP 1e3
#define N_FLOAT_F 2.5f
#define N_TEXT "text"
#define N_FN(x) ((x) + 1)
#define N_EMPTY
#define N_KEYWORD int
