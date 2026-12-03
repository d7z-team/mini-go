package runtime

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestDynamicStoragePreservesDebugProjectionAndInterfaceZero(t *testing.T) {
	module := newManagedValueTestModule()
	defer module.vm.heap.close()
	declared := predeclaredRuntimeTypes["Any"]
	layout, err := module.vm.valueLayouts.layoutFor(declared)
	if err != nil {
		t.Fatal(err)
	}
	for _, number := range []int64{0, 9001} {
		boxed := newVMValue(declared, newVMValue("Int", number))
		cell, err := module.newManagedCell(declared, boxed)
		if err != nil {
			t.Fatal(err)
		}
		managed, err := cell.read()
		if err != nil {
			t.Fatal(err)
		}
		raw := make([]byte, layout.Stride)
		if err := module.writeInlineValue(raw, boxed, map[uintptr]guestRef{}); err != nil {
			t.Fatal(err)
		}
		inline := readInlineAggregateOwned(module, declared, layout, raw, nil)
		for _, value := range []vmValue{boxed, managed, inline} {
			projected := projectDebugValue(value)
			if projected.Kind != ValueInt64 || projected.Int64 == nil || *projected.Int64 != number || projected.Type != declared.String() {
				t.Errorf("debug projection of %d = %+v", number, projected)
			}
			if reflectValueIsZero(module, value) {
				t.Errorf("interface containing %d was zero", number)
			}
		}
	}
}

func TestInlineDynamicAssertionPreservesConcreteIdentity(t *testing.T) {
	module := newManagedValueTestModule()
	defer module.vm.heap.close()
	anyType := predeclaredRuntimeTypes["Any"]
	layout, err := module.vm.valueLayouts.layoutFor(anyType)
	if err != nil {
		t.Fatal(err)
	}
	key := types.TypeKey{ModulePath: "test", DeclID: "Number"}
	table := types.TypeTable{Nodes: []types.TypeNode{{ID: "source", Kind: types.Named, Identity: key, Underlying: types.Builtin(types.PrimitiveInt)}}}
	named := runtimeTypeWithTable(types.TypeRef{Kind: types.Named, Named: key, Node: "source"}, &table)
	otherTable := types.TypeTable{Nodes: []types.TypeNode{{ID: "target", Kind: types.Named, Identity: key, Underlying: types.Builtin(types.PrimitiveInt)}}}
	namedTarget := runtimeTypeWithTable(types.TypeRef{Kind: types.Named, Named: key, Node: "target"}, &otherTable)
	for _, test := range []struct {
		value     vmValue
		target    vmType
		primitive types.PrimitiveKind
		want      uint64
	}{
		{newVMValue("Int", int64(9001)), predeclaredRuntimeTypes["Int"], types.PrimitiveInt, 9001},
		{newBoolValue(true), predeclaredRuntimeTypes["Bool"], types.PrimitiveBool, 1},
		{newVMValue(named, int64(37)), namedTarget, types.PrimitiveInt, 37},
	} {
		t.Run(test.target.String(), func(t *testing.T) {
			raw := make([]byte, layout.Stride)
			if err := module.writeInlineValue(raw, newVMValue(anyType, test.value), map[uintptr]guestRef{}); err != nil {
				t.Fatal(err)
			}
			value := readInlineAggregateOwned(module, anyType, layout, raw, nil)
			if isNilDynamicInterface(module, value) {
				t.Fatal("concrete scalar was nil")
			}
			asserted, present, err := module.typeAssertionOKWithVariadic(value, test.target, false)
			if err != nil || !present || !asserted.Type.Equal(test.target) {
				t.Fatalf("concrete assertion = %+v, %t, %v", asserted, present, err)
			}
			frame := frame{function: &loadedFunction{}, localCells: []*slot{{value: value, initialized: true}}, registers: []uint64{0}}
			instruction := preparedInstruction{
				op: preparedTypeAssert, outputKind: test.primitive,
				preparedInstructionData: &preparedInstructionData{
					scalarOutput: 0, runtimeType: test.target,
				},
				operands: &ir.RegisterFlow{Inputs: []ir.Operand{{Kind: ir.OperandLocal}}, Outputs: []uint32{0}},
			}
			if handled, err := frame.executeScalar(&instruction); err != nil || !handled || frame.registers[0] != test.want {
				t.Fatalf("scalar assertion = %d, handled=%t, %v", frame.registers[0], handled, err)
			}
			instruction.runtimeType = predeclaredRuntimeTypes["String"]
			frame.registers[0] = 91
			if handled, err := frame.executeScalar(&instruction); err != nil || handled || frame.registers[0] != 91 {
				t.Fatalf("mismatched assertion changed output: %d, %t, %v", frame.registers[0], handled, err)
			}
			if _, present, err := module.typeAssertionOKWithVariadic(value, instruction.runtimeType, false); err != nil || present {
				t.Fatalf("mismatched assertion = %t, %v", present, err)
			}
		})
	}
}

func TestManagedDynamicCellPreservesDeclaredAndConcreteTypes(t *testing.T) {
	module := newManagedValueTestModule()
	for _, declared := range []string{"Any", "interface{}"} {
		t.Run(declared, func(t *testing.T) {
			typ := coerceRuntimeType(declared)
			left, err := module.newManagedCell(typ, newVMValue(declared, newVMValue("Ptr<Int>", nil)))
			if err != nil {
				t.Fatal(err)
			}
			right, err := module.newManagedCell(typ, newVMValue(declared, newVMValue("Ptr<String>", nil)))
			if err != nil {
				t.Fatal(err)
			}
			leftValue, err := left.read()
			if err != nil {
				t.Fatal(err)
			}
			rightValue, err := right.read()
			if err != nil {
				t.Fatal(err)
			}
			if !leftValue.Type.Equal(typ) || !rightValue.Type.Equal(typ) {
				t.Fatalf("dynamic cell lost declared type: %s / %s", leftValue.Type, rightValue.Type)
			}
			if equal, err := module.equalValues(leftValue, rightValue); err != nil || equal {
				t.Fatalf("different concrete pointer types compared equal: %v, %v", equal, err)
			}
			if equal, err := module.equalValues(leftValue, newVMValue(declared, nil)); err != nil || equal {
				t.Fatalf("typed nil compared equal to nil interface: %v, %v", equal, err)
			}
			if err := right.write(newVMValue(declared, newVMValue("Ptr<Int>", nil))); err != nil {
				t.Fatal(err)
			}
			rightValue, err = right.read()
			if err != nil {
				t.Fatal(err)
			}
			if equal, err := module.equalValues(leftValue, rightValue); err != nil || !equal {
				t.Fatalf("identical concrete nil pointers differ: %v, %v", equal, err)
			}
		})
	}
}

func TestManagedTypedNilDoesNotAcquireStorageIdentity(t *testing.T) {
	module := newManagedValueTestModule()
	for _, value := range []vmValue{
		newVMValue("Ptr<Int>", (*vmPointer)(nil)),
		newVMValue("Map<String,Int>", (*vmMap)(nil)),
		newVMValue("Waitable<Int>", (*waitableResource)(nil)),
	} {
		t.Run(value.Type.String(), func(t *testing.T) {
			published, err := module.importDetachedValue(value, map[uintptr]guestRef{})
			if err != nil || published.ref.valid() || !isNilRuntimeValue(published) {
				t.Fatalf("typed nil publication = %+v, %v", published, err)
			}
			cell, err := module.newManagedCell(coerceRuntimeType("Any"), newVMValue("Any", value))
			if err != nil {
				t.Fatal(err)
			}
			dynamic, err := cell.read()
			if err != nil {
				t.Fatal(err)
			}
			concrete, ok := dynamic.payload().(vmValue)
			if !ok || concrete.Type.String() != value.Type.String() || !isNilRuntimeValue(concrete) {
				t.Fatalf("dynamic typed nil = %+v", dynamic)
			}
		})
	}
}

func TestInlineNilInterfaceHasNoDynamicType(t *testing.T) {
	module := newManagedValueTestModule()
	typ := predeclaredRuntimeTypes["Any"]
	layout, err := module.vm.valueLayouts.layoutFor(typ)
	if err != nil {
		t.Fatal(err)
	}
	var bytes [24]byte
	if err := module.writeInlineValue(bytes[:], newVMValue(typ, nil), map[uintptr]guestRef{}); err != nil {
		t.Fatal(err)
	}
	value := readInlineAggregateOwned(module, typ, layout, bytes[:], nil)
	if !isNilDynamicInterface(module, value) {
		t.Fatalf("nil interface acquired a dynamic value: %+v", value)
	}
}
