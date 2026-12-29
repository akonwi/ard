/* Typed pointers (ADR 0135): a corpus for any reader of C headers.
 *
 * expected.txt says how Ard sees each pointer, in each function's
 * parameters and result and each field of struct holder, one declaration a
 * line, sorted:
 *
 *   name(param, ...) result
 *   struct_holder.field type
 *
 * A pointer to a struct or union C does not complete is a typed pointer,
 * written `*<C tag> (<Ard name>)`. Its identity is the tag. Its name is the
 * typedef whose name is the tag's own, or else the tag as Ard spells it
 * (struct_tag). `**` is a parameter that takes an array of them, `[N]` a
 * field array of them. A typedef of such a pointer (cursor_ref) is the
 * typed pointer it names. Every other type, including deeper pointers,
 * pointers to complete structs and function pointers, is "-". The reader
 * in compiler/cimport writes this with TypedPointerView.
 */
#include <stddef.h>

typedef struct store store;          /* a typedef with the tag's name */
struct tag;                          /* no typedef */
typedef struct _widget widget;       /* a typedef with another name */
union blob;                          /* a union */
typedef struct cursor *cursor_ref;   /* a typedef of the pointer */
typedef void (*visit_fn)(void *context);
typedef struct { int x, y; } point;  /* complete */

struct holder {
	store *owner;
	struct tag *tags[2];
	point *at;
	visit_fn visit;
};

store *store_open(const char *name, store **out);
void store_close(struct store *s);
int tag_id(struct tag *t);
widget *widget_new(void);
void blob_free(union blob *b);
cursor_ref store_first(store *s);
void store_each(store *s, visit_fn visit, void *context);
void point_move(point *p, int dx);
size_t holder_size(struct holder *h);
store ***store_grid(void);
