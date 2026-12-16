package interp

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

func (vm *VM) instTypes(index int32, parent []air.TypeID) []air.TypeID {
	if index == 0 {
		return nil
	}
	return vm.resolveTypes(vm.prog.typeArguments[index-1], parent)
}

func (vm *VM) resolveTypes(args, parent []air.TypeID) []air.TypeID {
	var copyArgs []air.TypeID
	for i, id := range args {
		info := vm.prog.AIR.Types[id-1]
		if info.Kind != air.TypeParam {
			continue
		}
		if info.ParamIndex >= len(parent) {
			panic(fmt.Errorf("missing type argument for %s", info.Name))
		}
		if copyArgs == nil {
			vm.control.allocateItems(uint64(len(args)), memoryTypeID)
			copyArgs = append([]air.TypeID(nil), args...)
		}
		copyArgs[i] = parent[info.ParamIndex]
	}
	if copyArgs != nil {
		return copyArgs
	}
	return args
}

func (vm *VM) zeroValue(id air.TypeID, args []air.TypeID) Value {
	ti := vm.prog.AIR.Types[id-1]
	switch ti.Kind {
	case air.TypeVoid:
		return VoidVal()
	case air.TypeInt:
		return IntVal(0)
	case air.TypeFloat64:
		return FloatVal(0)
	case air.TypeBool:
		return BoolVal(false)
	case air.TypeByte:
		return ByteVal(0)
	case air.TypeRune:
		return RuneVal(0)
	case air.TypeStr:
		return StrVal("")
	case air.TypeEnum:
		return EnumVal(0)
	case air.TypeMaybe:
		return NoneVal()
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return ForeignVal((chan Value)(nil))
	case air.TypeList, air.TypeSlice:
		vm.control.allocate(memoryObject)
		return NewListVal(nil)
	case air.TypeTuple:
		vm.control.allocate(memoryObject)
		elems := vm.control.allocValues(len(ti.Elems))
		for i, id := range ti.Elems {
			elems[i] = vm.zeroValue(id, args)
		}
		return Value{Kind: ValTuple, Obj: &TupleVal{Elems: elems}}
	case air.TypeStruct:
		vm.control.allocate(memoryObject)
		fields := vm.control.allocValues(len(ti.Fields))
		for i, f := range ti.Fields {
			fields[i] = vm.zeroValue(f.Type, args)
		}
		return Value{Kind: ValStruct, Num: int64(id), Obj: &StructVal{TypeID: id, Fields: fields}}
	case air.TypeParam:
		if ti.ParamIndex < len(args) {
			return vm.zeroValue(args[ti.ParamIndex], nil)
		}
	}
	panic(fmt.Errorf("unsupported zero value for Ard type %s", ti.Name))
}
