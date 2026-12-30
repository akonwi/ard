package native

// Functions the program exports to C (ADR 0137).
//
// An exported function is a C function of the program's own C, named and
// typed as ard_export.h declares it. It puts its arguments in a frame and
// hands the frame to the runtime's ard_export_call, which runs a function
// made here on a fiber: the fiber whose call into C called back, or one
// started for a thread C made. That function reads the arguments from the
// frame, calls the Ard function, and writes its result there.

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/air"
)

// CExport is a function exported to C.
type CExport struct {
	// Name is its C name, and Params and Result its C types, such as
	// "int32_t", "double *" or "void *"; Result is "void" for none.
	Name   string
	Params []string
	Result string
	// Frame holds the arguments, as this target holds them, and then the
	// result, if any. Body runs the Ard function on a frame.
	Frame *Type
	Body  string
}

// lowerExports lowers every function the program exports.
func (l *lowerer) lowerExports() error {
	for i := range l.air.Functions {
		fn := &l.air.Functions[i]
		if fn.Export == nil {
			continue
		}
		if err := l.lowerExport(fn); err != nil {
			return fmt.Errorf("export %s: %w", fn.Export.Name, err)
		}
	}
	l.out.CExports = len(l.out.Exports) > 0
	return nil
}

func (l *lowerer) lowerExport(fn *air.Function) error {
	export := fn.Export
	if runtimeNames()[export.Name] {
		return fmt.Errorf("%s is the name of a function of the native runtime; export it under another name", export.Name)
	}
	if len(export.Params) != len(fn.Signature.Params) {
		return fmt.Errorf("%d C parameters for %d parameters", len(export.Params), len(fn.Signature.Params))
	}
	inst, err := l.instanceFor(fn.ID, nil)
	if err != nil {
		return err
	}
	sig, err := l.signature(inst)
	if err != nil {
		return err
	}
	fields := make([]Field, 0, len(sig.Params)+1)
	for i, t := range sig.Params {
		fields = append(fields, Field{Name: fmt.Sprintf("a%d", i), Type: t})
	}
	if sig.Ret != nil {
		fields = append(fields, Field{Name: "r", Type: sig.Ret})
	}
	if len(fields) == 0 {
		fields = []Field{{Name: "unused", Type: l.u8}}
	}
	frameT := l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_xf", export.Name), Fields: fields})

	body := l.symbol("ard_xb", export.Name)
	c, f := l.derived(body, "runs "+fn.Name+" for C as "+export.Name, 1, nil)
	frame := f.Params[0]
	args := make([]Temp, len(sig.Params))
	for i, t := range sig.Params {
		args[i] = c.load(c.fieldAddr(frame, frameT, i), t)
	}
	result := c.call(inst.sym, sig.Ret, args...)
	if sig.Ret != nil {
		c.store(c.fieldAddr(frame, frameT, len(sig.Params)), result)
	}
	c.emit(Instr{Op: OpReturn, A: NoTemp})

	l.out.Exports = append(l.out.Exports, CExport{
		Name:   export.Name,
		Params: append([]string(nil), export.Params...),
		Result: export.Result,
		Frame:  frameT,
		Body:   body,
	})
	return nil
}

// cFunctionAddress lowers the C address of an exported function, which C
// calls through a function pointer, as a c::Pointer.
func (c *fnCtx) cFunctionAddress(e *air.Expr) (Temp, error) {
	if e.Target == nil || e.Target.Kind != air.ExprFunctionRef {
		return NoTemp, fmt.Errorf("native: the C address of something other than a function")
	}
	payload := e.Target.CallPayload()
	if payload == nil || payload.Function < 0 || int(payload.Function) >= len(c.l.air.Functions) {
		return NoTemp, fmt.Errorf("native: the C address of an invalid function")
	}
	fn := &c.l.air.Functions[payload.Function]
	if fn.Export == nil {
		return NoTemp, fmt.Errorf("native: the C address of %s, which is not exported", fn.Name)
	}
	t, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	addr := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpFuncAddr, Dst: addr, Sym: fn.Export.Name})
	return c.conv(addr, t), nil
}

// exportWrapper is the C function C calls for an export.
func exportWrapper(x CExport) string {
	var b strings.Builder
	b.WriteString(exportPrototype(x))
	b.WriteString(" {\n")
	fmt.Fprintf(&b, "  %s ard_x = {0};\n", x.Frame.Name)
	for i, param := range x.Params {
		field := x.Frame.Fields[i]
		value := fmt.Sprintf("a%d", i)
		if param == "void *" && field.Type.Kind != KindPtr {
			// A c::Pointer or a c::Handle, held as an integer.
			value = "(" + strings.TrimSpace(cType(field.Type)) + ")(uintptr_t)" + value
		}
		fmt.Fprintf(&b, "  ard_x.%s = %s;\n", field.Name, value)
	}
	fmt.Fprintf(&b, "  ard_export_call(%s, &ard_x, %s);\n", x.Body, cStringLiteral(x.Name))
	if x.Result != "void" {
		field := x.Frame.Fields[len(x.Params)]
		value := "ard_x." + field.Name
		if x.Result == "void *" && field.Type.Kind != KindPtr {
			value = "(void *)(uintptr_t)" + value
		}
		fmt.Fprintf(&b, "  return %s;\n", value)
	}
	b.WriteString("}\n")
	return b.String()
}

// exportPrototype is the C prototype of an export, as ard_export.h has it.
func exportPrototype(x CExport) string {
	params := make([]string, len(x.Params))
	for i, cType := range x.Params {
		params[i] = cParam(cType, fmt.Sprintf("a%d", i))
	}
	if len(params) == 0 {
		params = []string{"void"}
	}
	return fmt.Sprintf("%s %s(%s)", x.Result, x.Name, strings.Join(params, ", "))
}

func cParam(cType, name string) string {
	if strings.HasSuffix(cType, "*") {
		return cType + name
	}
	return cType + " " + name
}

// runtimeNames are the functions the runtime defines for the program, whose
// names C has one namespace for, with the program's exports.
var runtimeNames = sync.OnceValue(func() map[string]bool {
	names := map[string]bool{}
	sources, err := RuntimeSources()
	if err != nil {
		return names
	}
	for _, file := range []string{"ard_rt.h", "ard_rt.c"} {
		for _, m := range runtimeDefinition.FindAllStringSubmatch(string(sources[file]), -1) {
			names[m[1]] = true
		}
	}
	return names
})

// runtimeDefinition matches a declaration or a definition of a function
// that is not static, at the start of a line.
var runtimeDefinition = regexp.MustCompile(`(?m)^(?:_Noreturn\s+)?[A-Za-z_][A-Za-z0-9_ ]*[ *]+(ard_[A-Za-z0-9_]+)\(`)
