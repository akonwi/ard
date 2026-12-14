package interp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"

	"github.com/akonwi/ard/compiler/air"
)

// ErrStepLimit is returned when execution exhausts its instruction budget.
var ErrStepLimit = errors.New("Ard instruction limit exceeded")

// Engine compiles Ard scripts against a registry of explicitly exposed Go bindings.
type Engine struct {
	mu        sync.RWMutex
	resolver  *HostPackageResolver
	limit     uint64
	configErr error
}

// Option configures an Engine before it is used.
type Option func(*Engine)

// WithStdlib exposes the interpreter's supported functions in the given Go packages.
func WithStdlib(names ...string) Option {
	names = append([]string(nil), names...)
	return func(e *Engine) { e.configErr = errors.Join(e.configErr, e.resolver.RegisterStdlib(names...)) }
}

// WithStepLimit sets the number of bytecode instructions allowed per call. Zero is unlimited.
func WithStepLimit(n uint64) Option { return func(e *Engine) { e.limit = n } }

// NewEngine creates an engine. No Go packages are exposed by default.
// Configuration errors are reported by Compile.
func NewEngine(options ...Option) *Engine {
	e := &Engine{resolver: NewHostPackageResolver()}
	for _, option := range options {
		option(e)
	}
	return e
}

// Program is compiled Ard code. Each call uses fresh globals and VM state.
// Calls can run concurrently, but registered Go functions must be safe for that use.
type Program struct {
	code  *BytecodeProgram
	limit uint64
}

// Compile parses and type-checks source against the engine's current bindings.
// It neither loads unregistered Go packages nor invokes the Go toolchain.
func (e *Engine) Compile(filename, source string) (*Program, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.configErr != nil {
		return nil, e.configErr
	}
	code, err := CompileSource(filename, source, e.resolver)
	if err != nil {
		return nil, err
	}
	return &Program{code: code, limit: e.limit}, nil
}

// Call0 calls a non-generic top-level function with no arguments. Use struct{} for Void.
func (p *Program) Call0[R any](ctx context.Context, name string) (R, error) {
	return callTyped[R](ctx, p, name, nil)
}

// Call1 calls a non-generic top-level function with one argument. Use struct{} for Void.
func (p *Program) Call1[A, R any](ctx context.Context, name string, a A) (R, error) {
	return callTyped[R](ctx, p, name, []reflect.Value{reflect.ValueOf(&a).Elem()})
}

// Call2 calls a non-generic top-level function with two arguments. Use struct{} for Void.
func (p *Program) Call2[A, B, R any](ctx context.Context, name string, a A, b B) (R, error) {
	return callTyped[R](ctx, p, name, []reflect.Value{reflect.ValueOf(&a).Elem(), reflect.ValueOf(&b).Elem()})
}

func callTyped[R any](ctx context.Context, p *Program, name string, args []reflect.Value) (out R, err error) {
	if err := ctx.Err(); err != nil {
		return out, err
	}
	id, ok := p.code.FuncByName[name]
	if !ok {
		return out, fmt.Errorf("Ard function %q not found", name)
	}
	fn := &p.code.AIR.Functions[id]
	if len(fn.TypeParams) != 0 {
		return out, fmt.Errorf("cannot call generic Ard function %q from Go", name)
	}
	sig := fn.Signature
	if len(args) != len(sig.Params) {
		return out, fmt.Errorf("%s expects %d arguments, got %d", name, len(sig.Params), len(args))
	}
	values := make([]Value, len(args))
	for i, arg := range args {
		if err := p.checkBoundaryType(sig.Params[i].Type, arg.Type()); err != nil {
			return out, fmt.Errorf("%s argument %d: %w", name, i+1, err)
		}
		values[i] = fromBoundary(arg)
	}
	result := reflect.TypeFor[R]()
	if err := p.checkBoundaryType(sig.Return, result); err != nil {
		return out, fmt.Errorf("%s result: %w", name, err)
	}
	vm := NewVM(p.code)
	vm.control = newExecutionControl(ctx, p.limit)
	v, err := vm.CallByName(name, values...)
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	rv, err := toBoundary(v, result)
	if err != nil {
		return out, err
	}
	reflect.ValueOf(&out).Elem().Set(rv)
	return out, nil
}

func (p *Program) checkBoundaryType(id air.TypeID, typ reflect.Type) error {
	info := p.code.AIR.Types[id-1]
	var expected reflect.Type
	switch info.Kind {
	case air.TypeMaybe, air.TypeResult:
		return p.checkAggregate(info, typ)
	case air.TypeTraitObject:
		if p.code.AIR.Traits[info.Trait].BuiltinError && typ == goErrorType {
			return nil
		}
		return fmt.Errorf("Ard type %s is not supported by typed calls", info.Name)
	case air.TypeVoid:
		expected = reflect.TypeFor[struct{}]()
	case air.TypeInt:
		expected = reflect.TypeFor[int]()
	case air.TypeBool:
		expected = reflect.TypeFor[bool]()
	case air.TypeStr:
		expected = reflect.TypeFor[string]()
	case air.TypeFloat64:
		expected = reflect.TypeFor[float64]()
	case air.TypeByte:
		expected = reflect.TypeFor[byte]()
	case air.TypeRune:
		expected = reflect.TypeFor[rune]()
	default:
		return fmt.Errorf("Ard type %s is not supported by typed calls", info.Name)
	}
	if typ != expected {
		return fmt.Errorf("expected Go %s for Ard %s, got %s", expected, info.Name, typ)
	}
	return nil
}
