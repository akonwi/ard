package cimport

import (
	"fmt"
	"sort"
	"strings"
)

// Naming structs and unions (ADR 0135).
//
// A typedef and the struct or union it names are one type. Its key, which
// is its identity, is its tag as cgo spells it (struct_sqlite3), or for an
// unnamed struct, UnnamedStructKey of the typedefs that name it. Its name,
// in messages and signatures, is:
//
//  1. the typedef that names it directly and has the tag's own name, as
//     `typedef struct sqlite3 sqlite3` does;
//  2. otherwise the first, in byte order, of the typedefs that name it
//     directly: Widget for `typedef struct _Widget Widget`;
//  3. otherwise its tag: struct_tag for `struct tag`.
//
// A typedef the import also exports as a constant, function or variable
// is skipped, so that no two declarations share a name. An unnamed struct
// whose typedefs are all skipped is named by a typedef of one of them, or
// else by its key's typedef with "_" added.
//
// A typedef names it directly when its type is the struct itself, not a
// pointer to it (`typedef struct foo *foo_ref`) or another typedef
// (`typedef Widget Widget2`). Its other spellings, the tag, every other
// typedef and the typedefs of typedefs, name the same type. A typedef
// named like a tag, struct_x, neither names nor spells a struct, since cgo
// reads C.struct_x as `struct x`.

// StructKey is the key of the struct or union t is, or "" when t is not
// one Ard can name.
func (d *Decls) StructKey(t *Type) string {
	if t == nil || (t.Kind != Struct && t.Kind != Opaque) {
		return ""
	}
	if t.Tag != "" {
		return t.Tag
	}
	if t.Cgo != "" {
		if key, ok := d.Typedefs[t.Cgo]; ok {
			return key
		}
		if key, ok := d.Spellings[t.Cgo]; ok {
			return key
		}
		return t.Cgo
	}
	return ""
}

// StructName is the name of the struct or union with key, by the rule
// above. When the typedefs could not be read (NamingProblem), it is the
// key: the tag.
func (d *Decls) StructName(key string) string {
	if d.byKey == nil {
		d.byKey = map[string][]string{}
		for name, named := range d.Typedefs {
			d.byKey[named] = append(d.byKey[named], name)
		}
	}
	// A name the import exports as a value too, such as a macro, is not
	// one: the binding declares both under it.
	taken := func(name string) bool {
		_, constant := d.Constants[name]
		_, function := d.Functions[name]
		_, variable := d.Variables[name]
		return constant || function || variable
	}
	var direct []string
	for _, name := range d.byKey[key] {
		if !taken(name) {
			direct = append(direct, name)
		}
	}
	own := tagName(key)
	for _, name := range direct {
		if isTag(key) && name == own {
			return name
		}
	}
	if len(direct) > 0 {
		sort.Strings(direct)
		return direct[0]
	}
	if rest, ok := cutUnnamed(key); ok {
		// An unnamed struct whose direct typedefs are all taken is named
		// by a typedef of one of them, or else by one marked as no C
		// name can be.
		var indirect []string
		for name, spelled := range d.Spellings {
			if spelled == key && !taken(name) {
				indirect = append(indirect, name)
			}
		}
		if len(indirect) > 0 {
			sort.Strings(indirect)
			return indirect[0]
		}
		if taken(rest) {
			return rest + "_"
		}
		return rest
	}
	return key
}

// StructCSpelling is how C source names the struct or union with key: its
// tag (struct sqlite3), or for an unnamed one, its name, a typedef.
func (d *Decls) StructCSpelling(key string) string {
	if isTag(key) {
		return cSpelling(key)
	}
	return d.StructName(key)
}

// Struct is the struct or union named name (StructName) that the
// declarations reach, with its fields when C completes it, or nil.
func (d *Decls) Struct(name string) *Type {
	var found *Type
	seen := map[*Type]bool{}
	var walk func(t *Type)
	walk = func(t *Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		if key := d.StructKey(t); key != "" && d.StructName(key) == name && (found == nil || found.Kind != Struct) {
			found = t
		}
		walk(t.Elem)
		for _, field := range t.Fields {
			walk(field.Type)
		}
	}
	for _, fn := range sortedKeys(d.Functions) {
		for _, p := range d.Functions[fn].Params {
			walk(p)
		}
		walk(d.Functions[fn].Result)
	}
	for _, t := range sortedKeys(d.Types) {
		walk(d.Types[t])
	}
	return found
}

func cutUnnamed(key string) (string, bool) {
	const prefix = "unnamed "
	if len(key) > len(prefix) && key[:len(prefix)] == prefix {
		return key[len(prefix):], true
	}
	return "", false
}

// reachesStructs reports whether the declarations reach a struct or union,
// which needs a name.
func reachesStructs(decls *Decls) bool {
	seen := map[*Type]bool{}
	var walk func(t *Type) bool
	walk = func(t *Type) bool {
		if t == nil || seen[t] {
			return false
		}
		seen[t] = true
		if t.Kind == Struct || t.Kind == Opaque && (t.Tag != "" || t.Cgo != "") {
			return true
		}
		if walk(t.Elem) {
			return true
		}
		for _, field := range t.Fields {
			if walk(field.Type) {
				return true
			}
		}
		return false
	}
	for _, f := range decls.Functions {
		for _, p := range f.Params {
			if walk(p) {
				return true
			}
		}
		if walk(f.Result) {
			return true
		}
	}
	for _, t := range decls.Types {
		if walk(t) {
			return true
		}
	}
	return false
}

// NamesView spells, for each function, struct field and type in decls, the
// structs and unions it reaches, one declaration a line, sorted (ADR 0135):
//
//	store_open(-, **struct store (store)) *struct store (store)
//	struct_holder.owner *struct store (store)
//	type Widget2 = struct _Widget (Widget)
//	Widget.x -
//
// A struct is its C spelling, its identity, then its Ard name in
// parentheses; `*` is a pointer to it, `**` one to such a pointer, `[N]` a
// field array of them. Every other type is "-". It is the form
// testdata/c-names/expected.txt holds, for any reader of C headers to
// compare with.
func NamesView(decls *Decls) string {
	view := func(t *Type) string { return namesView(decls, t) }
	var lines []string
	for _, name := range sortedKeys(decls.Functions) {
		f := decls.Functions[name]
		params := make([]string, len(f.Params))
		for i, p := range f.Params {
			params[i] = view(p)
		}
		lines = append(lines, fmt.Sprintf("%s(%s) %s", name, strings.Join(params, ", "), view(f.Result)))
	}
	fielded := map[string]bool{}
	for _, name := range sortedKeys(decls.Types) {
		t := decls.Types[name]
		if v := view(t); v != "-" {
			lines = append(lines, fmt.Sprintf("type %s = %s", name, v))
		}
		if t.Kind != Struct || fielded[decls.StructKey(t)] {
			continue
		}
		// A struct's fields, once, under its name.
		fielded[decls.StructKey(t)] = true
		owner := decls.StructName(decls.StructKey(t))
		for _, field := range t.Fields {
			if field.Name != "_" {
				lines = append(lines, fmt.Sprintf("%s.%s %s", owner, field.Name, view(field.Type)))
			}
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

func namesView(decls *Decls, t *Type) string {
	switch {
	case t == nil:
	case t.Kind == Struct || t.Kind == Opaque:
		key := decls.StructKey(t)
		if key == "" {
			break
		}
		spelling := cSpelling(key)
		if _, unnamed := cutUnnamed(key); unnamed || !isTag(key) {
			spelling = "unnamed struct"
		}
		return fmt.Sprintf("%s (%s)", spelling, decls.StructName(key))
	case t.Kind == Array:
		if elem := namesView(decls, t.Elem); elem != "-" {
			return fmt.Sprintf("[%d]%s", t.Len, elem)
		}
	case t.Kind == Pointer:
		if elem := namesView(decls, t.Elem); elem != "-" && !strings.HasPrefix(elem, "**") {
			return "*" + elem
		}
	}
	return "-"
}
