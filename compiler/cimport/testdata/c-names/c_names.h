/* Names of C structs and unions (ADR 0135): a corpus for any reader of C
 * headers.
 *
 * A typedef and the struct or union it names are one type. Its identity is
 * its tag, or for an unnamed struct, the struct itself. Its name is the
 * typedef that names it directly and has the tag's own name; otherwise the
 * first, in byte order, of the typedefs that name it directly; otherwise
 * the tag as Ard spells it (struct_tag). A typedef of a pointer to it, or
 * of another typedef, does not name it directly; a typedef of a typedef
 * still spells it. A typedef by a name cgo reserves (struct_x, uint)
 * neither names nor spells it.
 *
 * expected.txt holds cimport.NamesView of the declarations below: each
 * function, struct field and type name, one a line, sorted, with each
 * struct or union written as its C spelling, then its name in parentheses.
 * `*` is a pointer to one, `**` a pointer to such a pointer, `[N]` a field
 * array of them; any other type is "-".
 */
#include <stddef.h>

/* The tag's own name. */
typedef struct store store;
typedef struct ticket { int id; } ticket;

/* Another name: the GTK idiom. */
typedef struct _Widget Widget;
typedef struct _Point { int x, y; } Point;

/* No typedef. A tag starting with __ is a tag, not cgo's number for an
 * unnamed struct (struct___0). */
struct tag;
struct __hidden;
struct pair { int a; };

/* No tag. */
typedef struct { int id; } receipt;
typedef struct { int r; } color_t, Color;

/* Several typedefs for one tag: byte order. */
typedef struct node node_t;
typedef struct node Node;
typedef struct _Rect { int w; } Rect;
typedef struct _Rect rect_t;

/* A typedef of a typedef, which spells the struct, and of a pointer,
 * which does not. */
typedef Widget Widget2;
typedef Point Point2;
typedef Color Shade;
typedef struct cursor *cursor_ref;

/* Typedefs by names cgo reserves: it reads C.struct_pair as `struct
 * pair` and C.uint as `unsigned int`, so they neither name nor spell
 * struct odd and struct gauge. */
typedef struct odd { int o; } struct_pair;
typedef struct gauge { int g; } uint;

/* Unions. */
typedef union _Blob Blob;
union bits;
typedef union cell cell;

typedef void (*visit_fn)(void *context);

struct holder {
	store *owner;
	struct tag *tags[2];
	Point at;
	Point *ref;
	visit_fn visit;
};

store *store_open(const char *name, store **out);
void store_close(struct store *s);
store ***store_grid(void);
cursor_ref store_first(store *s);
void store_each(store *s, visit_fn visit, void *context);
ticket ticket_make(int id);
int ticket_id(struct ticket t);
Widget *widget_new(void);
void widget_free(struct _Widget *w);
Widget2 *widget_clone(Widget *w);
Point point_make(int x, int y);
void point_move(Point *p, int dx);
struct _Point *point_ref(void);
int tag_id(struct tag *t);
void hidden_use(struct __hidden *h);
struct pair pair_make(int a);
struct_pair odd_make(int o);
uint gauge_make(void);
receipt receipt_make(int id);
Color color_of(int r);
Shade shade_of(int r);
int point2_x(Point2 p);
Node *node_next(node_t *n);
Rect rect_make(int w);
int rect_area(rect_t r);
Blob *blob_new(void);
void bits_clear(union bits *b);
cell *cell_at(int i);
size_t holder_size(struct holder *h);
