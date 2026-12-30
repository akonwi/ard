package native

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/cimport"
)

// typeEnv binds the type parameters of one generic definition to concrete
// types. AIR keeps generic functions generic (ADR 0031); the native target
// instantiates them, one copy per distinct binding.
type typeEnv struct {
	owner string
	args  []air.TypeID
}

func (e *typeEnv) key() string {
	if e == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(e.owner)
	for _, arg := range e.args {
		sb.WriteByte(',')
		sb.WriteString(strconv.Itoa(int(arg)))
	}
	return sb.String()
}

// typeTable is the program's AIR type table extended with the concrete types
// that instantiating generics creates. Substituted types are interned
// structurally, so one concrete type has one TypeID.
type typeTable struct {
	infos  []air.TypeInfo
	byKey  map[string]air.TypeID
	substs map[substKey]air.TypeID
}

type substKey struct {
	id  air.TypeID
	env string
}

func newTypeTable(program *air.Program) *typeTable {
	t := &typeTable{
		infos:  append([]air.TypeInfo(nil), program.Types...),
		byKey:  map[string]air.TypeID{},
		substs: map[substKey]air.TypeID{},
	}
	for i := range t.infos {
		if isCPointer(&t.infos[i]) || isCHandle(&t.infos[i]) {
			// A C pointer is held as a pointer-sized integer (ADR 0136),
			// which every operation on a value already knows, and so is the
			// address a c::Handle stands for (ADR 0137).
			t.infos[i].Kind, t.infos[i].Name = air.TypeScalar, "Uintptr"
		}
	}
	t.cStructPointersAsReferences()
	for i := range t.infos {
		if key, ok := t.structuralKey(&t.infos[i]); ok {
			if _, exists := t.byKey[key]; !exists {
				t.byKey[key] = air.TypeID(i + 1)
			}
		}
	}
	return t
}

// cStructPointersAsReferences makes each `&mut` of a C struct, which AIR
// holds as the Go pointer to its Go struct, the reference to the struct
// that it is on this target (ADR 0136).
func (t *typeTable) cStructPointersAsReferences() {
	values := map[[2]string]air.TypeID{}
	for i := range t.infos {
		if info := &t.infos[i]; isCStruct(info) {
			key := [2]string{info.ForeignNamespace, info.ForeignSymbol}
			if _, ok := values[key]; !ok {
				values[key] = air.TypeID(i + 1)
			}
		}
	}
	for i := range t.infos {
		info := t.infos[i]
		if info.Kind != air.TypeForeignType || !info.ForeignPointer || !info.ForeignStruct || !cimport.IsGoPath(info.ForeignNamespace) || info.ForeignNamespace == cimport.RuntimeModulePath {
			continue
		}
		key := [2]string{info.ForeignNamespace, info.ForeignSymbol}
		value, ok := values[key]
		if !ok {
			struct_ := info
			struct_.ForeignPointer = false
			struct_.Name = strings.TrimPrefix(info.Name, "*")
			struct_.ID = air.TypeID(len(t.infos) + 1)
			t.infos = append(t.infos, struct_)
			value = air.TypeID(len(t.infos))
			values[key] = value
		}
		t.infos[i] = air.TypeInfo{ID: info.ID, Kind: air.TypeReference, Name: "mut " + t.infos[value-1].Name, Elem: value}
	}
}

func (t *typeTable) info(id air.TypeID) (*air.TypeInfo, error) {
	if id <= air.NoType || int(id) > len(t.infos) {
		return nil, fmt.Errorf("invalid type ID %d", id)
	}
	return &t.infos[id-1], nil
}

func idList(ids []air.TypeID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.Itoa(int(id))
	}
	return strings.Join(parts, ",")
}

// structuralKey identifies a type by its shape. Nominal types that are not
// generic instantiations have no structural key: their TypeID is their
// identity.
func (t *typeTable) structuralKey(info *air.TypeInfo) (string, bool) {
	switch info.Kind {
	case air.TypeList:
		return fmt.Sprintf("list:%d", info.Elem), true
	case air.TypeSlice:
		return fmt.Sprintf("slice:%d", info.Elem), true
	case air.TypeFixedArray:
		return fmt.Sprintf("array:%d:%d", info.Length, info.Elem), true
	case air.TypeMap:
		return fmt.Sprintf("map:%d:%d", info.Key, info.Value), true
	case air.TypeMaybe:
		return fmt.Sprintf("maybe:%d", info.Elem), true
	case air.TypeResult:
		return fmt.Sprintf("result:%d:%d", info.Value, info.Error), true
	case air.TypeTuple:
		return "tuple:" + idList(info.Elems), true
	case air.TypeReference:
		return fmt.Sprintf("ref:%t:%d", strings.HasPrefix(info.Name, "&mut ") || strings.HasPrefix(info.Name, "mut "), info.Elem), true
	case air.TypeFunction:
		return fmt.Sprintf("fn:%s:%d:%t", idList(info.Params), info.Return, info.Variadic), true
	case air.TypeChannel:
		return fmt.Sprintf("chan:%d", info.Elem), true
	case air.TypeReceiver:
		return fmt.Sprintf("receiver:%d", info.Elem), true
	case air.TypeSender:
		return fmt.Sprintf("sender:%d", info.Elem), true
	case air.TypeStruct:
		if info.Generic != air.NoType {
			return fmt.Sprintf("struct:%d<%s>", info.Generic, idList(info.GenericArgs)), true
		}
	}
	return "", false
}

// subst returns the concrete type that id names under env. A type that
// mentions no type parameter is returned unchanged.
func (t *typeTable) subst(id air.TypeID, env *typeEnv) (air.TypeID, error) {
	if id == air.NoType {
		return id, nil
	}
	if env == nil {
		return id, nil
	}
	key := substKey{id: id, env: env.key()}
	if out, ok := t.substs[key]; ok {
		return out, nil
	}
	out, err := t.substUncached(id, env)
	if err != nil {
		return air.NoType, err
	}
	t.substs[key] = out
	return out, nil
}

func (t *typeTable) substUncached(id air.TypeID, env *typeEnv) (air.TypeID, error) {
	info, err := t.info(id)
	if err != nil {
		return air.NoType, err
	}
	if info.Kind == air.TypeParam {
		if info.ParamOwner != env.owner {
			return air.NoType, fmt.Errorf("type parameter %s of %s is unbound while instantiating %s", info.Name, info.ParamOwner, env.owner)
		}
		if info.ParamIndex < 0 || info.ParamIndex >= len(env.args) {
			return air.NoType, fmt.Errorf("type parameter %s has no argument", info.Name)
		}
		return env.args[info.ParamIndex], nil
	}

	next := *info
	changed := false
	one := func(field *air.TypeID) error {
		if *field == air.NoType {
			return nil
		}
		out, err := t.subst(*field, env)
		if err != nil {
			return err
		}
		if out != *field {
			*field = out
			changed = true
		}
		return nil
	}
	many := func(ids []air.TypeID) ([]air.TypeID, error) {
		var out []air.TypeID
		for i, id := range ids {
			sub, err := t.subst(id, env)
			if err != nil {
				return nil, err
			}
			if sub != id && out == nil {
				out = append([]air.TypeID(nil), ids...)
				changed = true
			}
			if out != nil {
				out[i] = sub
			}
		}
		if out == nil {
			return ids, nil
		}
		return out, nil
	}

	switch info.Kind {
	case air.TypeList, air.TypeSlice, air.TypeFixedArray, air.TypeMaybe, air.TypeReference, air.TypeChannel, air.TypeReceiver, air.TypeSender:
		if err := one(&next.Elem); err != nil {
			return air.NoType, err
		}
	case air.TypeMap:
		if err := one(&next.Key); err != nil {
			return air.NoType, err
		}
		if err := one(&next.Value); err != nil {
			return air.NoType, err
		}
	case air.TypeResult:
		if err := one(&next.Value); err != nil {
			return air.NoType, err
		}
		if err := one(&next.Error); err != nil {
			return air.NoType, err
		}
	case air.TypeTuple:
		if next.Elems, err = many(info.Elems); err != nil {
			return air.NoType, err
		}
	case air.TypeFunction:
		if next.Params, err = many(info.Params); err != nil {
			return air.NoType, err
		}
		if err := one(&next.Return); err != nil {
			return air.NoType, err
		}
	case air.TypeStruct:
		if len(info.TypeParams) > 0 && info.Generic == air.NoType {
			// A bare generic definition is not a value type; instantiations
			// refer to it through Generic.
			return id, nil
		}
		if info.Generic == air.NoType {
			return id, nil
		}
		if next.GenericArgs, err = many(info.GenericArgs); err != nil {
			return air.NoType, err
		}
		if !changed {
			return id, nil
		}
		// Rebuild the fields from the generic definition under the new
		// arguments rather than from this instantiation's own fields.
		def, err := t.info(info.Generic)
		if err != nil {
			return air.NoType, err
		}
		// The instantiation is given its ID before its fields are worked
		// out, so that a field which names it, as the `rest: Link<$T>?` of
		// a `Link<$T>` does, finds it rather than starting over.
		next.TypeParams = nil
		next.Fields = nil
		key, _ := t.structuralKey(&next)
		if existing, ok := t.byKey[key]; ok {
			return existing, nil
		}
		next.ID = air.TypeID(len(t.infos) + 1)
		t.infos = append(t.infos, next)
		t.byKey[key] = next.ID
		fieldEnv := &typeEnv{owner: genericOwner(def), args: next.GenericArgs}
		fields := make([]air.FieldInfo, len(def.Fields))
		for i, field := range def.Fields {
			fields[i] = field
			if fields[i].Type, err = t.subst(field.Type, fieldEnv); err != nil {
				return air.NoType, err
			}
		}
		t.infos[next.ID-1].Fields = fields
		return next.ID, nil
	default:
		return id, nil
	}
	if !changed {
		return id, nil
	}
	next.TypeParams = nil
	if key, ok := t.structuralKey(&next); ok {
		if existing, ok := t.byKey[key]; ok {
			return existing, nil
		}
		next.ID = air.TypeID(len(t.infos) + 1)
		t.infos = append(t.infos, next)
		t.byKey[key] = next.ID
		return next.ID, nil
	}
	next.ID = air.TypeID(len(t.infos) + 1)
	t.infos = append(t.infos, next)
	return next.ID, nil
}

// genericOwner is the ParamOwner that a generic struct definition's own type
// parameters carry.
func genericOwner(def *air.TypeInfo) string {
	return "genericdef:" + def.ModulePath + ":" + def.Name
}
