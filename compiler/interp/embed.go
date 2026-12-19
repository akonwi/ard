package interp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
)

// ErrStepLimit is returned when execution exhausts its instruction budget.
var ErrStepLimit = errors.New("Ard instruction limit exceeded")

// Engine compiles Ard scripts against a registry of explicitly exposed Go bindings.
type Engine struct {
	mu          sync.RWMutex
	resolver    *HostPackageResolver
	limit       uint64
	memoryLimit uint64
	configErr   error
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

// WithMemoryLimit sets a cumulative logical allocation budget in bytes per call,
// shared by the call and its async tasks. Zero is unlimited. This is not a heap
// limit or a sandbox; it does not constrain allocations inside Go callbacks.
func WithMemoryLimit(n uint64) Option { return func(e *Engine) { e.memoryLimit = n } }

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
	code        *BytecodeProgram
	limit       uint64
	memoryLimit uint64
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
	return &Program{code: code, limit: e.limit, memoryLimit: e.memoryLimit}, nil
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
	control := newExecutionControl(ctx, p.limit)
	control.memory = newMemoryBudget(p.memoryLimit)
	defer recoverMemoryLimit(&err)
	values := control.allocValues(len(args))
	for i, arg := range args {
		codec, err := p.code.boundaryCodec(sig.Params[i].Type, arg.Type())
		if err != nil {
			return out, fmt.Errorf("%s argument %d: %w", name, i+1, err)
		}
		values[i] = codec.fromGo(arg, control)
	}
	result, err := p.code.boundaryCodec(sig.Return, reflect.TypeFor[R]())
	if err != nil {
		return out, fmt.Errorf("%s result: %w", name, err)
	}
	vm := newVMWithStack(p.code, control, nil, p.code.canStartCompact(id))
	v, err := vm.CallByName(name, values...)
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	rv, err := result.toGo(v, control)
	if err != nil {
		return out, err
	}
	reflect.ValueOf(&out).Elem().Set(rv)
	return out, nil
}
