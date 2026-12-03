package runtime

import (
	"errors"
	"math"

	"github.com/d7z-team/mini-go/compiler/types"
)

// frameStoragePlan belongs to immutable code. Local and temporary locations
// share the scalar and payload banks of each activation.
type frameStoragePlan struct {
	shape        frameShapeIdentity
	localLayouts []preparedValueLayout
	localOffsets []uint32
	tempLayouts  []preparedValueLayout
	tempOffsets  []uint32
	tempTypes    []vmType
	tempHeap     []bool
	scalarKinds  []vmScalarKind
	scalarSlots  []bool
	payloadBytes uint32
	valueIndexes []int
	valueSlots   []int
	maxInputs    int
}

func prepareFrameStorage(function *loadedFunction, module *moduleInstance) error {
	localCount, tempCount := len(function.LocalTypes), len(function.Decl.Code.Types)
	plan := &frameStoragePlan{
		localLayouts: make([]preparedValueLayout, localCount), localOffsets: make([]uint32, localCount),
		tempLayouts: make([]preparedValueLayout, tempCount), tempOffsets: make([]uint32, tempCount),
		tempTypes: make([]vmType, tempCount), tempHeap: make([]bool, tempCount),
		scalarKinds: make([]vmScalarKind, localCount+tempCount), scalarSlots: make([]bool, localCount+tempCount),
		valueIndexes: make([]int, tempCount),
	}
	for i := range plan.valueIndexes {
		plan.valueIndexes[i] = -1
	}
	for _, instruction := range function.Instructions {
		if instruction.operands != nil {
			plan.maxInputs = max(plan.maxInputs, len(instruction.operands.Inputs))
		}
	}
	var total uint64
	for index := 0; index < localCount+tempCount; index++ {
		local := index < localCount
		slot := index - localCount
		var typ vmType
		var layout preparedValueLayout
		if local {
			typ = function.LocalTypes[index]
			if index < len(function.LocalLayouts) {
				layout = function.LocalLayouts[index]
			}
		} else {
			if slot < len(function.TemporaryTypes) {
				typ = function.TemporaryTypes[slot]
			} else if module != nil {
				typ = module.runtimeType(function.Decl.Code.Types[slot])
			} else {
				typ = runtimeTypeWithTable(function.Decl.Code.Types[slot], nil)
			}
			if slot < len(function.TemporaryLayouts) {
				layout = function.TemporaryLayouts[slot]
			}
		}
		if layout.Stride == 0 {
			var err error
			if module != nil && module.vm != nil && module.vm.valueLayouts != nil {
				layout, err = module.vm.valueLayouts.layoutFor(typ)
			} else {
				layout, err = buildPreparedValueLayout(typ, map[string]bool{}, nil)
			}
			if err != nil {
				continue
			}
		}
		if local && index < len(function.LocalEscapes) && function.LocalEscapes[index] {
			continue
		}
		scalar := layout.Primitive == types.PrimitiveBool || layout.NumericKind == types.NumericSigned || layout.NumericKind == types.NumericUnsigned || layout.NumericKind == types.NumericFloat
		if !scalar && module != nil && (module.vm == nil || module.vm.valueLayouts == nil) {
			continue
		}
		plan.scalarSlots[index] = scalar
		switch layout.NumericKind {
		case types.NumericSigned:
			plan.scalarKinds[index] = vmScalarSigned
		case types.NumericUnsigned:
			plan.scalarKinds[index] = vmScalarUnsigned
		case types.NumericFloat:
			plan.scalarKinds[index] = vmScalarFloat
		}
		if !local {
			plan.tempTypes[slot] = typ
			plan.tempLayouts[slot] = layout
		}
		if scalar {
			continue
		}
		if !inlineFrameLayout(layout) {
			if !local && (layout.Shape == types.Array || layout.Shape == types.Struct) {
				plan.tempHeap[slot] = true
			}
			continue
		}
		total = (total + 7) &^ 7
		if total+uint64(layout.Stride) > math.MaxUint32 {
			return errors.New("frame payload exceeds uint32")
		}
		if local {
			plan.localLayouts[index] = layout
			plan.localOffsets[index] = uint32(total)
		} else {
			plan.tempOffsets[slot] = uint32(total)
		}
		total += uint64(layout.Stride)
	}
	plan.payloadBytes = uint32(total)
	for slot := 0; slot < tempCount; slot++ {
		if !plan.scalarSlots[localCount+slot] {
			plan.valueIndexes[slot] = len(plan.valueSlots)
			plan.valueSlots = append(plan.valueSlots, slot)
		}
	}
	function.Storage = plan
	plan.shape = preparedFrameShape(function)
	return nil
}
