package checker

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

// JSON for any value (ADR 0115). `json::encode(value)` and
// `json::decode<T>(text)` work on any type JSON has a form for, with no
// reflection when the program runs: the compiler writes an encoder or a
// decoder for each struct and enum a call reaches, as Ard, from its fields.
//
// What it writes is ordinary source. For
//
//	struct Story {
//	  title: Str,
//	  #json(name: "by")
//	  author: Str,
//	}
//
// a call of `json::encode(story)` adds to the module
//
//	private fn __json_encode_0(out: &mut [Byte], value: __json_type_0) {
//	  out.write("{\"title\":")
//	  __json::write_text(out, value.title)
//	  out.write(",\"by\":")
//	  __json::write_text(out, value.author)
//	  out.write("}")
//	}
//
// built from the functions of `ard/json` and `ard/decode` and checked like
// the rest of the module, and the call becomes
// `__json::encode_with(story, __json_encode_0)`. A list of stories has a
// function of its own, which is `__json::write_list(out, value,
// __json_encode_0)`. Nothing is written for a type no call reaches.
//
// A decoder reads straight from the text, through a `json::Parser`, with
// no `json::Value` made on the way: a struct's goes through the members
// of an object once and gives each to the reader of its field.

const (
	// JSONModulePath and DecodeModulePath are the modules the generated
	// functions are made of.
	JSONModulePath   = "ard/json"
	DecodeModulePath = "ard/decode"
	// The names those modules go by in generated code, whatever a module
	// calls them itself.
	jsonAlias   = "__json"
	decodeAlias = "__decode"
	// jsonGeneratedRow is the line generated code starts at.
	jsonGeneratedRow = 200000
)

// IsGeneratedName reports whether a name is one the compiler made, which
// tooling does not offer or list.
func IsGeneratedName(name string) bool {
	return strings.HasPrefix(name, "__json_")
}

// ardQuote writes text as an Ard string literal.
func ardQuote(text string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '{':
			sb.WriteString("{{")
		case '}':
			sb.WriteString("}}")
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// jsonKey is a JSON member name as it is written before its value.
func jsonKey(name string) string {
	quoted, _ := json.Marshal(name)
	return string(quoted) + ":"
}

// jsonDerivation is what the compiler has written for a module's calls of
// `json::encode` and `json::decode`.
type jsonDerivation struct {
	// names holds the function written for a type and a direction, by the
	// type's key.
	names map[string]string
	// aliases holds the name each struct and enum goes by in generated
	// code. A type reached through a field may be one the module never
	// imported, and so has no name of its own there.
	aliases map[string]string
	// source is the text written since the last of it was parsed.
	source strings.Builder
	// pending are the functions whose bodies are still to be checked.
	pending []*parse.FunctionDeclaration
	// rows is how many lines of generated code have been parsed, so that
	// each batch is placed after the last.
	rows int
}

// derivesJSON reports whether the module is one `json::encode` and
// `json::decode` can be called in: any but the standard library's own,
// which the generated code is made of.
func (c *Checker) derivesJSON() bool {
	return !strings.HasPrefix(c.filePath, "ard/") && !strings.HasPrefix(c.modulePath, "ard/") && !c.options.inTargetModule
}

// rootScope is the module's own scope, where its top-level names are.
func (c *Checker) rootScope() *SymbolTable {
	scope := c.scope
	for scope.parent != nil {
		scope = scope.parent
	}
	return scope
}

// jsonState readies the module for generated code: the two modules it is
// made of go by names of their own, whatever the module calls them.
func (c *Checker) jsonState() *jsonDerivation {
	if c.json != nil {
		return c.json
	}
	c.json = &jsonDerivation{names: map[string]string{}, aliases: map[string]string{}}
	if module := c.standardModule(JSONModulePath); module != nil {
		c.program.Imports[jsonAlias] = module
	}
	if module := c.standardModule(DecodeModulePath); module != nil {
		c.program.Imports[decodeAlias] = module
	}
	return c.json
}

// standardModule finds a module of the standard library as a `use` of it
// would: the one the module has imported already if it has, then the
// target's own, then the one every target shares.
func (c *Checker) standardModule(path string) Module {
	for _, module := range c.program.Imports {
		if module != nil && module.Path() == path {
			return module
		}
	}
	if module, diagnostics, ok := c.options.TargetModules.load(path, c.targetModuleOptions(), c.singleOwnerValues()); ok {
		c.diagnostics = append(c.diagnostics, diagnostics...)
		if module != nil {
			return module
		}
	}
	if module, ok := findInStdLib(path, c.namedPlatform()); ok {
		return module
	}
	return nil
}

// jsonTypeKey tells one struct or enum from every other, whichever module
// it is declared in.
func jsonTypeKey(modulePath string, t Type) string {
	return modulePath + "." + t.String()
}

// jsonAliasFor gives a struct or enum a name generated code can use.
func (c *Checker) jsonAliasFor(key string, t Type) string {
	state := c.jsonState()
	if alias, ok := state.aliases[key]; ok {
		return alias
	}
	alias := fmt.Sprintf("__json_type_%d", len(state.aliases))
	state.aliases[key] = alias
	c.rootScope().addType(alias, t)
	return alias
}

// jsonFunctionFor names the encoder or decoder of a struct or enum, and
// reports whether it is still to be written.
func (c *Checker) jsonFunctionFor(key string, decode bool) (name string, fresh bool) {
	state := c.jsonState()
	direction := "encode"
	if decode {
		direction = "decode"
	}
	if name, ok := state.names[direction+" "+key]; ok {
		return name, false
	}
	name = fmt.Sprintf("__json_%s_%d", direction, len(state.names))
	state.names[direction+" "+key] = name
	return name, true
}

// jsonField is a struct's field as JSON sees it.
type jsonField struct {
	name    string
	key     string
	typ     Type
	options JSONFieldOptions
}

// jsonFields lists a struct's fields in the order they are declared, each
// with the type it has in this application of the struct.
func jsonFields(def *StructDef) []jsonField {
	canonical := canonicalStructDefinition(def)
	if canonical == nil {
		canonical = def
	}
	fields := make([]jsonField, 0, len(canonical.FieldOrder))
	for _, name := range canonical.FieldOrder {
		typ, ok := structField(def, name)
		if !ok {
			continue
		}
		f := jsonField{name: name, key: name, typ: typ}
		f.options, _ = StructFieldJSON(def, name)
		if f.options.HasName {
			f.key = f.options.Name
		}
		fields = append(fields, f)
	}
	return fields
}

// writeStructEncoder writes the function that writes a struct as an
// object of its fields.
func (c *Checker) writeStructEncoder(name, alias string, def *StructDef) {
	fields := jsonFields(def)
	omits := false
	for _, f := range fields {
		omits = omits || (f.options.OmitNone && !f.options.Skip)
	}
	// The fields' own encoders are named first, since naming one may write
	// it, and what is written goes to the same text.
	var body strings.Builder
	body.WriteString("  out.write(\"{{\")\n")
	if omits {
		body.WriteString("  mut first = true\n")
	}
	written := 0
	for _, f := range fields {
		if f.options.Skip {
			continue
		}
		absent, isMaybe := f.typ.(*Maybe)
		switch {
		case f.options.OmitNone && isMaybe:
			inner, _ := c.jsonCodec(absent.Of(), false)
			fmt.Fprintf(&body, "  match value.%s {\n    present => {\n      if first == false {\n        out.write(\",\")\n      }\n      first = false\n      out.write(%s)\n      %s(out, present)\n    },\n    _ => (),\n  }\n",
				f.name, ardQuote(jsonKey(f.key)), inner)
		case omits:
			encoder, _ := c.jsonCodec(f.typ, false)
			fmt.Fprintf(&body, "  if first == false {\n    out.write(\",\")\n  }\n  first = false\n  out.write(%s)\n  %s(out, value.%s)\n",
				ardQuote(jsonKey(f.key)), encoder, f.name)
		default:
			encoder, _ := c.jsonCodec(f.typ, false)
			comma := ""
			if written > 0 {
				comma = ","
			}
			fmt.Fprintf(&body, "  out.write(%s)\n  %s(out, value.%s)\n", ardQuote(comma+jsonKey(f.key)), encoder, f.name)
		}
		written++
	}
	body.WriteString("  out.write(\"}}\")\n")
	fmt.Fprintf(&c.json.source, "private fn %s(out: &mut [Byte], value: %s) {\n%s}\n\n", name, alias, body.String())
}

// writeStructDecoder writes the function that reads a struct from the text
// of an object. It goes through the members once, as they come, gives each
// to the reader of the field it is for, and reads past the rest. A name
// that comes twice leaves the later value, as it does for other readers of
// JSON.
func (c *Checker) writeStructDecoder(name, alias string, def *StructDef) {
	var locals, arms, checks strings.Builder
	var parts, keys []string
	for i, f := range jsonFields(def) {
		if f.options.Skip {
			parts = append(parts, fmt.Sprintf("%s: Maybe::new()", f.name))
			continue
		}
		key := ardQuote(f.key)
		orElse := "} else if"
		if len(keys) == 0 {
			orElse = "    if"
		}
		// The member's place among the names the struct reads, which is
		// what `decode::member` answers with.
		place := len(keys)
		bytes := make([]string, len(f.key))
		for b := range len(f.key) {
			bytes[b] = fmt.Sprint(f.key[b])
		}
		keys = append(keys, "["+strings.Join(bytes, ", ")+"]")
		nested := fmt.Sprintf("-> e { Result::err(%s::nest(e, %s)) }", decodeAlias, key)
		if absent, isMaybe := f.typ.(*Maybe); isMaybe {
			// Absent when the member is missing, and when it is null.
			inner, _ := c.jsonCodec(absent.Of(), true)
			fmt.Fprintf(&locals, "  mut field%d: %s = Maybe::new()\n", i, c.jsonTypeText(f.typ))
			fmt.Fprintf(&arms, "%s which == %d {\n      let absent = try %s::read_null(r) %s\n      if absent {\n        field%d = Maybe::new()\n      } else {\n        let value = try %s(r) %s\n        field%d = Maybe::new(value)\n      }\n    ",
				orElse, place, decodeAlias, nested, i, inner, nested, i)
			parts = append(parts, fmt.Sprintf("%s: field%d", f.name, i))
			continue
		}
		reader, _ := c.jsonCodec(f.typ, true)
		fmt.Fprintf(&locals, "  mut field%d: %s = Maybe::new()\n", i, c.jsonTypeText(&Maybe{of: f.typ}))
		fmt.Fprintf(&arms, "%s which == %d {\n      let value = try %s(r) %s\n      field%d = Maybe::new(value)\n    ", orElse, place, reader, nested, i)
		fmt.Fprintf(&checks, "  let value%d = try %s::required(move field%d, %s)\n", i, decodeAlias, i, key)
		parts = append(parts, fmt.Sprintf("%s: value%d", f.name, i))
	}
	skip := fmt.Sprintf("let skipped = try %s::skip(r)", decodeAlias)
	if len(keys) == 0 {
		arms.WriteString("    " + skip + "\n")
	} else {
		arms.WriteString("} else {\n      " + skip + "\n    }\n")
	}
	// A struct with type arguments is built under the name of its
	// declaration, which is what has the fields; the arguments follow from
	// what the function returns.
	built := alias
	if canonical := canonicalStructDefinition(def); canonical != nil && canonical != def {
		built = c.jsonAliasFor("declaration "+jsonTypeKey(canonical.ModulePath, canonical), canonical)
	}
	// The names are bytes the module keeps, made once: a name in the text
	// is compared with them where it is.
	table := name + "_names"
	fmt.Fprintf(&c.json.source, "let %s: [[Byte]] = [%s]\n\n", table, strings.Join(keys, ", "))
	fmt.Fprintf(&c.json.source, "private fn %s(r: &mut %s::Parser) %s!%s::Err {\n%s  mut last = -1\n  mut going = try %s::open_object(r)\n  while going {\n    let which = try %s::member(r, %s, last + 1)\n    last = which\n%s    going = try %s::next_member(r)\n  }\n%s  Result::ok(%s{%s})\n}\n\n",
		name, jsonAlias, alias, decodeAlias, locals.String(), decodeAlias, decodeAlias, table, arms.String(), decodeAlias, checks.String(), built, strings.Join(parts, ", "))
}

// jsonTypeText writes a type as generated code names it. A struct or an
// enum goes by the name it was given there.
func (c *Checker) jsonTypeText(t Type) string {
	switch typ := t.(type) {
	case *List:
		return "[" + c.jsonTypeText(typ.Of()) + "]"
	case *Map:
		return "[" + c.jsonTypeText(typ.Key()) + ": " + c.jsonTypeText(typ.Value()) + "]"
	case *Maybe:
		if _, nested := typ.Of().(*Maybe); nested {
			return "(" + c.jsonTypeText(typ.Of()) + ")?"
		}
		return c.jsonTypeText(typ.Of()) + "?"
	case *StructDef:
		return c.jsonAliasFor(jsonTypeKey(typ.ModulePath, typ), typ)
	case *Enum:
		return c.jsonAliasFor(jsonTypeKey(typ.ModulePath, typ), typ)
	case *Union:
		if c.isJSONValue(typ) {
			return jsonAlias + "::Value"
		}
	}
	return t.String()
}

// writeComposedReader writes the reader of a list, a map or a value that
// may be absent, as a function of its own, so that reading one makes no
// function value as the program runs.
func (c *Checker) writeComposedReader(name string, t Type, with string, of Type) {
	inner, _ := c.jsonCodec(of, true)
	fmt.Fprintf(&c.json.source, "private fn %s(r: &mut %s::Parser) %s!%s::Err {\n  %s::%s(r, %s)\n}\n\n",
		name, jsonAlias, c.jsonResultText(t), decodeAlias, decodeAlias, with, inner)
}

// jsonResultText writes a type where a function's result is declared,
// which needs a value that may be absent set apart from the error.
func (c *Checker) jsonResultText(t Type) string {
	if _, absent := t.(*Maybe); absent {
		return "(" + c.jsonTypeText(t) + ")"
	}
	return c.jsonTypeText(t)
}

// writeEnumCodec writes the encoder or the decoder of an enum, which is
// written as the number of its variant.
func (c *Checker) writeEnumCodec(name, alias string, enum *Enum, decode bool) {
	out := &c.json.source
	if !decode {
		fmt.Fprintf(out, "private fn %s(out: &mut [Byte], value: %s) {\n  match value {\n", name, alias)
		for _, variant := range enum.Values {
			fmt.Fprintf(out, "    %s::%s => out.write(\"%d\"),\n", alias, variant.Name, variant.Value)
		}
		out.WriteString("  }\n}\n\n")
		return
	}
	fmt.Fprintf(out, "private fn %s(r: &mut %s::Parser) %s!%s::Err {\n  let number = try %s::read_int(r)\n  match number {\n",
		name, jsonAlias, alias, decodeAlias, decodeAlias)
	for _, variant := range enum.Values {
		fmt.Fprintf(out, "    %d => Result::ok(%s::%s),\n", variant.Value, alias, variant.Name)
	}
	fmt.Fprintf(out, "    _ => Result::err(%s::unreadable(%s)),\n  }\n}\n\n", decodeAlias, ardQuote("the number of a "+enum.Name))
}

// declareGeneratedJSON parses what has been written, and declares each
// function so that it can be called. Their bodies are checked once the
// module's own declarations have been.
func (c *Checker) declareGeneratedJSON() bool {
	state := c.json
	if state == nil || state.source.Len() == 0 {
		return true
	}
	text := state.source.String()
	state.source.Reset()
	// Generated code starts past the end of any file, so a position in it
	// is never mistaken for one in the source.
	generated := parse.Parse([]byte(strings.Repeat("\n", jsonGeneratedRow+state.rows)+text), c.filePath)
	state.rows += strings.Count(text, "\n")
	if len(generated.Errors) > 0 {
		return false
	}
	scope := c.scope
	c.scope = c.rootScope()
	defer func() { c.scope = scope }()
	for _, statement := range generated.Program.Statements {
		fn, ok := statement.(*parse.FunctionDeclaration)
		if !ok {
			// A table of names, which is checked where it is declared:
			// it depends on nothing else.
			if checked := c.checkStmt(&statement); checked != nil {
				c.program.Statements = append(c.program.Statements, *checked)
			}
			continue
		}
		c.topLevelFunctions[fn] = true
		c.hoistFunctionSignature(fn)
		state.pending = append(state.pending, fn)
	}
	return true
}

// checkGeneratedJSON checks the bodies of the functions written for the
// module's JSON calls, and adds them to its declarations.
func (c *Checker) checkGeneratedJSON() {
	if c.json == nil {
		return
	}
	for len(c.json.pending) > 0 {
		fn := c.json.pending[0]
		c.json.pending = c.json.pending[1:]
		var statement parse.Statement = fn
		if checked := c.checkStmt(&statement); checked != nil {
			c.program.Statements = append(c.program.Statements, *checked)
		}
	}
}

// jsonNumberNames gives the name the functions for a number type go by in
// `ard/json` and `ard/decode`: `write_int32`, `decode::int32`.
var jsonNumberNames = map[Type]string{
	Int: "int", Int8: "int8", Int16: "int16", Int32: "int32", Int64: "int64",
	Uint: "uint", Uint8: "uint8", Uint16: "uint16", Uint32: "uint32", Uint64: "uint64",
	Byte: "byte", Float32: "float32",
}

// jsonCodec is the encoder or the decoder of a type, as the Ard that names
// it in generated code, or the reason JSON has no form for the type. Asked
// for a struct or an enum, it writes the function if it is not yet written.
func (c *Checker) jsonCodec(t Type, decode bool) (text, why string) {
	scalar := func(name string) string {
		if decode {
			return decodeAlias + "::read_" + name
		}
		return jsonAlias + "::write_" + name
	}
	// The writer or the reader of a list, a map or a value that may be
	// absent is a function of its own, so that using one makes no function
	// value as the program runs.
	wrap := func(of Type, encoder, reader string) (string, string) {
		if _, why := c.jsonCodec(of, decode); why != "" {
			return "", why
		}
		name, fresh := c.jsonFunctionFor("composed "+c.jsonTypeText(t), decode)
		if fresh && decode {
			c.writeComposedReader(name, t, reader, of)
		} else if fresh {
			inner, _ := c.jsonCodec(of, false)
			fmt.Fprintf(&c.json.source, "private fn %s(out: &mut [Byte], value: %s) {\n  %s::%s(out, value, %s)\n}\n\n",
				name, c.jsonTypeText(t), jsonAlias, encoder, inner)
		}
		return name, ""
	}
	switch t {
	case nil:
		return "", "a type that could not be resolved"
	case Str:
		if decode {
			return decodeAlias + "::read_string", ""
		}
		return jsonAlias + "::write_text", ""
	case Bool:
		return scalar("bool"), ""
	case Float64:
		return scalar("float"), ""
	}
	if name, ok := jsonNumberNames[t]; ok {
		return scalar(name), ""
	}
	switch typ := t.(type) {
	case *List:
		return wrap(typ.Of(), "write_list", "read_list")
	case *Maybe:
		return wrap(typ.Of(), "write_maybe", "read_nullable")
	case *Map:
		if typ.Key() != Str {
			return "", "a map whose keys are not text"
		}
		return wrap(typ.Value(), "write_map", "read_map")
	case *StructDef:
		key := jsonTypeKey(typ.ModulePath, typ)
		alias := c.jsonAliasFor(key, typ)
		name, fresh := c.jsonFunctionFor(key, decode)
		if fresh && decode {
			c.writeStructDecoder(name, alias, typ)
		} else if fresh {
			c.writeStructEncoder(name, alias, typ)
		}
		return name, ""
	case *Enum:
		key := jsonTypeKey(typ.ModulePath, typ)
		alias := c.jsonAliasFor(key, typ)
		name, fresh := c.jsonFunctionFor(key, decode)
		if fresh {
			c.writeEnumCodec(name, alias, typ, decode)
		}
		return name, ""
	case *Union:
		if c.isJSONValue(typ) {
			if decode {
				return decodeAlias + "::read_any", ""
			}
			return jsonAlias + "::write", ""
		}
		return "", "a union"
	}
	return "", "a type JSON has no form for"
}

// isJSONValue reports whether a union is `json::Value`, which is JSON
// already.
func (c *Checker) isJSONValue(union *Union) bool {
	return union.Name == "Value" && union.ModulePath == JSONModulePath
}

// jsonProblem says why a value of a type cannot be written as JSON, or read
// from it, looking into the fields of every struct on the way; or nothing
// if it can. Nothing is written for a type until this has passed it.
func (c *Checker) jsonProblem(t Type, decode bool, inside map[*StructDef]bool) string {
	if t == nil {
		return "a type could not be resolved"
	}
	if t == Str || t == Bool || t == Float64 {
		return ""
	}
	if _, number := jsonNumberNames[t]; number {
		return ""
	}
	switch typ := t.(type) {
	case *List:
		return c.jsonProblem(typ.Of(), decode, inside)
	case *Maybe:
		return c.jsonProblem(typ.Of(), decode, inside)
	case *Map:
		if typ.Key() != Str {
			return fmt.Sprintf("JSON has only text for names, and %s has keys that are %s", formatTypeForDisplay(t), formatTypeForDisplay(typ.Key()))
		}
		return c.jsonProblem(typ.Value(), decode, inside)
	case *StructDef:
		if inside[typ] {
			return ""
		}
		inside[typ] = true
		for _, f := range jsonFields(typ) {
			if f.options.Skip {
				if _, absent := f.typ.(*Maybe); !absent && decode {
					return fmt.Sprintf("the field `%s` of %s is left out of JSON, so there is nothing to give it; a field that is left out has to be one that may be absent", f.name, typ.Name)
				}
				continue
			}
			if why := c.jsonProblem(f.typ, decode, inside); why != "" {
				return fmt.Sprintf("%s, in the field `%s` of %s", why, f.name, typ.Name)
			}
		}
		return ""
	case *Enum:
		if len(typ.Values) == 0 {
			return fmt.Sprintf("the enum %s has no variants", typ.Name)
		}
		return ""
	case *Union:
		if c.isJSONValue(typ) {
			return ""
		}
		return fmt.Sprintf("JSON has no way to tell apart the members of the union %s", formatTypeForDisplay(t))
	}
	return fmt.Sprintf("JSON has no form for %s", formatTypeForDisplay(t))
}

// checkJSONCall checks the calls of `ard/json` that work on any type:
// `encode(value)`, `encode_into(out, value)`, `decode<T>(text)` and
// `decode_bytes<T>(bytes)`. It returns false for any other function of the
// module.
func (c *Checker) checkJSONCall(s *parse.StaticFunction, name string) (Expression, bool) {
	decode := name == "decode" || name == "decode_bytes"
	if !decode && name != "encode" && name != "encode_into" {
		return nil, false
	}
	full := "json::" + name
	args := s.Function.Args
	takes := 1
	if name == "encode_into" {
		takes = 2
	}
	if len(args) != takes {
		c.addArgumentCount(fmt.Sprint(takes), len(args), s.GetLocation(), "")
		return nil, true
	}
	for _, arg := range args {
		if arg.Name != "" {
			c.addUnknownNamedArgument(arg.Name, arg.GetLocation(), full+" takes its arguments without names")
			return nil, true
		}
	}
	if !c.derivesJSON() {
		c.addError(full+" cannot be used in a module of the standard library", s.GetLocation())
		return nil, true
	}
	// What is written or read: the type asked for, or the type of the value
	// given, which is checked here and put into the call below.
	var of Type
	var value Expression
	if decode {
		if len(s.Function.TypeArgs) != 1 {
			c.addInvalidFunctionTypeArguments(full, 1, len(s.Function.TypeArgs), true, s.GetLocation(), "say what to read, as in "+full+"<Story>(text)")
			return nil, true
		}
		if of = c.resolveType(s.Function.TypeArgs[0]); of == nil {
			c.addUnresolvedReference(unrecognizedType, s.Function.TypeArgs[0].GetName(), s.Function.TypeArgs[0].GetLocation())
			return nil, true
		}
	} else {
		if len(s.Function.TypeArgs) != 0 {
			c.addInvalidFunctionTypeArguments(full, 0, len(s.Function.TypeArgs), false, s.GetLocation(), full+" does not take type arguments")
			return nil, true
		}
		if value = c.checkExpr(args[takes-1].Value); value == nil {
			return nil, true
		}
		of = value.Type()
	}
	c.jsonState()
	if why := c.jsonProblem(of, decode, map[*StructDef]bool{}); why != "" {
		c.addDiagnostic(jsonUnsupportedDiagnostic{Decode: decode, Of: of, Why: why, Span: c.sourceSpan(s.GetLocation())}.build())
		return nil, true
	}
	codec, why := c.jsonCodec(of, decode)
	if why != "" {
		c.addDiagnostic(jsonUnsupportedDiagnostic{Decode: decode, Of: of, Why: why, Span: c.sourceSpan(s.GetLocation())}.build())
		return nil, true
	}
	if !c.declareGeneratedJSON() {
		c.addError(full+" could not be written out for "+formatTypeForDisplay(of), s.GetLocation())
		return nil, true
	}
	// The call is written out as the Ard it stands for and checked as that.
	// An argument that is only passed on, the text to read or the bytes to
	// write onto, goes in as it was written, `move` and all. The value to
	// write is checked already, so a name stands in its place and the
	// checked value is put there afterwards.
	const given, written = "__json_given", "__json_value"
	var text string
	passed, valueAt := -1, -1
	switch name {
	case "encode":
		text, valueAt = fmt.Sprintf("%s::encode_with(%s, %s)", jsonAlias, written, codec), 0
	case "encode_into":
		text, passed, valueAt = fmt.Sprintf("%s(%s, %s)", codec, given, written), 0, 1
	case "decode":
		text, passed = fmt.Sprintf("%s::read_all(%s, %s)", decodeAlias, given, codec), 0
	case "decode_bytes":
		text, passed = fmt.Sprintf("%s::read_all_bytes(%s, %s)", decodeAlias, given, codec), 0
	}
	unwritable := func() (Expression, bool) {
		c.addError(full+" could not be written out for "+formatTypeForDisplay(of), s.GetLocation())
		return nil, true
	}
	generated := parse.Parse([]byte("fn __json_site() {\n  "+text+"\n}\n"), c.filePath)
	if len(generated.Errors) > 0 || len(generated.Program.Statements) != 1 {
		return unwritable()
	}
	fn, _ := generated.Program.Statements[0].(*parse.FunctionDeclaration)
	if fn == nil || len(fn.Body) != 1 {
		return unwritable()
	}
	call, _ := fn.Body[0].(parse.Expression)
	var callArgs []parse.Argument
	switch node := call.(type) {
	case *parse.StaticFunction:
		callArgs = node.Function.Args
	case *parse.FunctionCall:
		callArgs = node.Args
	}
	if callArgs == nil || passed >= len(callArgs) || valueAt >= len(callArgs) {
		return unwritable()
	}
	if passed >= 0 {
		callArgs[passed] = args[0]
	}
	parent := c.scope
	scope := makeScope(parent)
	c.scope = &scope
	if value != nil {
		c.scope.add(written, of, false)
	}
	checked := c.checkExpr(call)
	c.scope = parent
	if checked == nil {
		return nil, true
	}
	if valueAt >= 0 {
		var into *FunctionCall
		switch node := checked.(type) {
		case *ModuleFunctionCall:
			into = node.Call
		case *FunctionCall:
			into = node
		}
		if into == nil || valueAt >= len(into.Args) {
			return unwritable()
		}
		into.Args[valueAt] = value
	}
	return checked, true
}
