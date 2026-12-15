package interp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"

	"github.com/akonwi/ard/compiler/air"
)

// Async tasks share Ard globals and captured reference cells, like the Go
// target. Programs must synchronize conflicting accesses. Each task gets its
// own VM stack; the resource budgets and lifetime belong to the host call.
// On return the root cancels pending work and joins all descendants. This is
// cooperative: an in-flight Go binding must return before its task can stop.
type taskScope struct {
	cancel context.CancelFunc
	tasks  sync.WaitGroup
	once   sync.Once
	err    error // written once by a worker, read by the root after joining
}

func (vm *VM) runTop(entry *BytecodeFunc, args []Value) (Value, error) {
	if !vm.prog.usesConcurrency {
		if err := vm.initGlobals(); err != nil {
			return VoidVal(), err
		}
		return vm.run(entry, args, nil)
	}
	previous := vm.control
	var parent context.Context = context.Background()
	var control executionControl
	if previous != nil {
		control = *previous
		parent = previous.ctx
	}
	ctx, cancel := context.WithCancel(parent)
	scope := &taskScope{cancel: cancel}
	control.ctx, control.tasks = ctx, scope
	vm.control = &control
	defer func() {
		cancel()
		scope.tasks.Wait()
		vm.control = previous
	}()
	v, err := VoidVal(), vm.initGlobals()
	if err == nil {
		v, err = vm.run(entry, args, nil)
	}
	cancel()
	scope.tasks.Wait()
	if scope.err != nil {
		if err != nil && !errors.Is(err, ctx.Err()) && !errors.Is(err, ErrStepLimit) {
			return VoidVal(), errors.Join(err, scope.err)
		}
		return VoidVal(), scope.err
	}
	if err == nil {
		err = parent.Err()
	}
	return v, err
}

func (vm *VM) startTask(v Value) {
	control := vm.control
	if err := control.ctx.Err(); err != nil {
		panic(err)
	}
	closure := v.Obj.(*ClosureVal)
	scope := control.tasks
	worker := newVM(vm.prog, control, vm)
	worker.inited = true
	worker.initialTypes = closure.TypeArgs
	// A running worker remains counted until it has finished spawning children.
	scope.tasks.Add(1)
	go func() {
		defer scope.tasks.Done()
		_, err := worker.run(&worker.prog.Funcs[closure.FnID], nil, closure.Captures)
		if err != nil && !(control.ctx.Err() != nil && errors.Is(err, control.ctx.Err())) {
			scope.once.Do(func() {
				scope.err = fmt.Errorf("Ard async task: %w", err)
				scope.cancel()
			})
		}
	}()
}

// Channels are opaque VM handles. Directional views share the same handle;
// checker/AIR already constrain the operations on each view.
func makeChannel(control *executionControl, capacity Value) Value {
	var size int64
	if capacity.Bool() { // AIR carries the optional Int capacity as Maybe<Int>.
		size = capacity.Obj.(*Value).Num
	}
	if size < 0 || int64(int(size)) != size {
		panic("invalid Ard channel capacity")
	}
	control.allocate(memoryObject)
	control.allocateItems(uint64(size), memoryValue)
	return ForeignVal(make(chan Value, int(size)))
}

func channel(v Value) chan Value { return v.Obj.(chan Value) }

func (vm *VM) channelContext() context.Context {
	ctx := vm.control.ctx
	if err := ctx.Err(); err != nil {
		panic(err)
	}
	return ctx
}

func (vm *VM) sendChannel(ch, value Value) {
	ctx := vm.channelContext()
	select {
	case channel(ch) <- vm.control.cloneValue(value):
	case <-ctx.Done():
		panic(ctx.Err())
	}
}

func (vm *VM) recvChannel(ch Value) Value {
	ctx := vm.channelContext()
	select {
	case value, ok := <-channel(ch):
		if ok {
			return vm.control.some(value)
		}
		return NoneVal()
	case <-ctx.Done():
		panic(ctx.Err())
	}
}

type selectSpec struct {
	arms     []selectArm
	operands int
}

type selectArm struct {
	kind    air.SelectArmKind
	pc      int
	hasBind bool
}

func (vm *VM) selectChannel(spec *selectSpec, operands []Value) (selectArm, Value) {
	ctx := vm.channelContext()
	vm.control.allocateItems(uint64(len(spec.arms))+1, memoryObject)
	cases := make([]reflect.SelectCase, len(spec.arms)+1)
	i := 0
	for k, arm := range spec.arms {
		switch arm.kind {
		case air.SelectArmDefault:
			cases[k].Dir = reflect.SelectDefault
		case air.SelectArmRecv:
			cases[k] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(channel(operands[i]))}
			i++
		case air.SelectArmSend:
			cases[k] = reflect.SelectCase{Dir: reflect.SelectSend, Chan: reflect.ValueOf(channel(operands[i])), Send: reflect.ValueOf(operands[i+1])}
			i += 2
		}
	}
	cases[len(spec.arms)] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ctx.Done())}
	chosen, value, ok := reflect.Select(cases)
	if chosen == len(spec.arms) {
		panic(ctx.Err())
	}
	arm := spec.arms[chosen]
	if arm.hasBind && ok {
		return arm, vm.control.some(value.Interface().(Value))
	}
	return arm, NoneVal()
}
