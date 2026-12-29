// Pointers, structs and the names cgo gives them.
#include <stddef.h>

typedef struct db db;
typedef struct handle_s *handle;
typedef struct { int x; int y; } point;
typedef struct named_s { double w; double h; } named_t;
struct list { int value; struct list *next; };
struct keywords { int type; int range; int func; };
typedef struct { int kind; char label[8]; point at; struct list *head; } record;
typedef union { int i; float f; } number;
typedef void (*callback)(void *data, int code);
typedef int *int_ptr;

int open_db(const char *path, db **out);
void close_db(db *d);
handle make_handle(void);
const char *name_of(const char *const *names, size_t i);
char *dup_text(const char *text);
void *alloc(size_t n);
void release(void *p);
void fill(void **slots, int n);
int sum(const int *xs, int n);
double area(named_t n);
point origin(void);
struct list *first(struct list *l);
void each(callback cb, void *data);
void sort(int (*compare)(const void *, const void *));
int deref(int_ptr p);
const struct keywords *keywords(void);
record make_record(void);
number make_number(void);
unsigned char *bytes(unsigned char *b);
extern int counter;
