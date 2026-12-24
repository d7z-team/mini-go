package runtime

import (
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func (vm *vm) executeInstruction(task *executionTask, frame *frame, inst *preparedInstruction) error {
	err := vm.executeInstructionBody(task, frame, inst)
	frame.releasePopValues()
	return err
}

func (vm *vm) executeInstructionBody(task *executionTask, frame *frame, inst *preparedInstruction) error {
	if inst.op == preparedCallIntrinsic && inst.primitive != nil && inst.primitive.Compute != 0 && inst.implementation == nil {
		return fmt.Errorf("VM operation %s is unavailable", inst.primitive.Compute)
	}
	if inst.preparedInstructionAux != nil && (inst.reflectRead || inst.reflectWrite) {
		operand := inst.operands.Inputs[0]
		var reflected vmValue
		if operand.Kind == ir.OperandLocal && frame.localCells[operand.Index].inlineOwner != nil {
			cell := frame.localCells[operand.Index]
			reflected = vmValue{Type: cell.typ, inlineOwner: cell.inlineOwner, inlineIndex: cell.inlineIndex}
		} else if operand.Kind == ir.OperandSlot && frame.rawSlotValue(int(operand.Index)).inlineOwner == nil && !frame.tempHeap[operand.Index] {
			reflected = vmValue{Type: frame.tempTypes[operand.Index], inlineOwner: frame, inlineIndex: int(operand.Index), inlineTemp: true}
		} else {
			var err error
			reflected, err = frame.readOperand(operand)
			if err != nil {
				return err
			}
		}
		property, err := frame.readOperand(inst.operands.Inputs[1])
		if err != nil {
			return err
		}
		if inst.reflectWrite {
			selector, err := frame.readOperand(inst.operands.Inputs[2])
			if err != nil {
				return err
			}
			writeErr := writeReflectProperty(intrinsicContext{vm: vm, module: frame.module, batch: frame.allocationBatch}, reflected, property, selector)
			message := ""
			if writeErr != nil {
				message = writeErr.Error()
			}
			frame.slotInput = 0
			frame.push(newVMValue("String", message))
			frame.push(newBoolValue(writeErr == nil))
			return nil
		}
		result, readErr := readReflectProperty(intrinsicContext{vm: vm, module: frame.module, batch: frame.allocationBatch}, reflected, property)
		if readErr == nil && !result.Type.Primitive(inst.outputKind) {
			readErr = errors.New("reflect: property result type mismatch")
		}
		message := ""
		if readErr != nil {
			message = readErr.Error()
		}
		frame.slotInput = 0
		if readErr == nil {
			frame.push(result)
		} else {
			target := inst.operands.Outputs[0]
			var typ vmType
			if target&ir.LocalOutput != 0 {
				typ = frame.function.LocalTypes[target&^ir.LocalOutput]
			} else {
				typ = frame.tempTypes[target]
			}
			frame.push(frame.module.zeroValue(typ))
		}
		frame.push(newVMValue("String", message))
		frame.push(newBoolValue(readErr == nil))
		return nil
	}
	if inst.preparedInstructionAux != nil && inst.place != nil {
		return frame.executePlace(inst)
	}
	if inst.preparedInstructionAux != nil && inst.construction != nil {
		if handled, err := frame.executeConstruction(inst); handled {
			return err
		}
	}
	if inst.mapLayout != nil {
		object, err := frame.readOperand(inst.operands.Inputs[0])
		if err != nil {
			return err
		}
		var key vmMapKey
		var text []byte
		if inst.mapLayout.keyLayout.Primitive == types.PrimitiveString {
			var ready bool
			text, ready, err = frame.stringOperandBytes(inst.operands.Inputs[1])
			if err != nil {
				return err
			}
			if ready {
				key = vmMapKey{Kind: vmMapKeyString, TypeIdentity: inst.mapLayout.keyIdentity}
				if text == nil {
					text = []byte{}
				}
			}
		}
		if text == nil {
			index, err := frame.readOperand(inst.operands.Inputs[1])
			if err != nil {
				return err
			}
			key, err = frame.module.mapKeyWithLayout(object.Type, index, inst.mapLayout)
			if err != nil {
				return err
			}
		}
		var location frameLocation
		var found bool
		if object.ref.valid() {
			storage := managedMapStorage{heap: object.heap, identity: object.ref, layouts: object.layouts, owner: object.owner, preparedMapLayout: inst.mapLayout}
			location, found, err = storage.lookup(key, text)
			if err != nil {
				return err
			}
		}
		copied := false
		if found {
			copied, err = frame.copyLocationToOutput(location)
			if err != nil {
				return err
			}
		}
		if !copied {
			var value vmValue
			if found {
				value = decodeManagedInline(object.heap, location.ref, location.offset, location.typ, location.layout, object.layouts, object.owner)
			} else {
				value = frame.module.zeroValue(inst.mapLayout.valueType)
			}
			frame.slotInput = 0
			frame.push(value)
		}
		if inst.op == preparedLoadIndexOK {
			frame.push(newBoolValue(found))
		}
		return nil
	}
	if inst.preparedInstructionData != nil && inst.operands != nil && len(inst.operands.Inputs) <= 2 {
		if handled, err := frame.executeScalar(inst); handled {
			return err
		}
		switch inst.op {
		case preparedLoadIndex, preparedStringDecodeRune, preparedLen, preparedCap, preparedLoadField, preparedGetPath:
			if handled, err := frame.executePosition(inst, nil); handled {
				return err
			}
		}
	}
	switch inst.op {
	case preparedSwitchValue:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		frame.pc = inst.valueSwitch.target(value)
		return nil
	case preparedStringDecodeRune:
		text, index, err := frame.pop2()
		if err != nil {
			return err
		}
		data, ok := text.payload().(string)
		if !ok {
			return errors.New("rune operation requires a string")
		}
		i, err := asInt64(index)
		if err != nil {
			return err
		}
		if i < 0 || i >= int64(len(data)) {
			return newGuestPanic(fmt.Errorf("string index out of range: %d", i))
		}
		r, width := utf8.DecodeRuneInString(data[int(i):])
		frame.push(newSignedVMValue(predeclaredRuntimeTypes["Int32"], int64(r)))
		frame.push(newSignedVMValue(predeclaredRuntimeTypes["Int"], i+int64(width)))
		return nil
	case preparedTypeDispatch:
		dispatch := inst.dispatch
		if !frame.typeDispatchActive {
			frame.typeDispatchValue = frame.localCells[dispatch.subject].load()
			frame.typeDispatchActive = true
		}
		value := frame.typeDispatchValue
		if frame.typeDispatchIndex == 0 && dispatch.concreteEnd > 0 {
			dynamic, present, err := frame.module.unwrapDynamicInterfaceValue(value, "type switch")
			if err != nil {
				return err
			}
			key, known := typeDispatchIdentity{}, !present
			if present {
				key, known = typeDispatchIdentityOf(dynamic.Type)
			}
			if known {
				frame.typeDispatchIndex = dispatch.concreteEnd
				if index, found := dispatch.concrete[key]; found {
					frame.typeDispatchIndex = index
				}
			}
		}
		target, binding := dispatch.fallback, dispatch.fallbackLocal
		if frame.typeDispatchIndex < len(dispatch.cases) {
			match := dispatch.cases[frame.typeDispatchIndex]
			matched := isNilDynamicInterface(frame.module, value)
			selected := value
			if match.typ.Valid() {
				var err error
				selected, matched, err = frame.module.matchTypeAssertion(value, match.typ, false)
				if err != nil {
					return err
				}
			}
			if !matched {
				frame.typeDispatchIndex++
				frame.pc--
				return nil
			}
			if !match.original {
				value = selected
			}
			target, binding = match.target, match.binding
		}
		if binding >= 0 {
			if err := frame.localCells[binding].store(value); err != nil {
				return err
			}
		}
		frame.typeDispatchIndex, frame.pc = 0, target
		frame.typeDispatchValue, frame.typeDispatchActive = vmValue{}, false
		return nil
	case preparedPanic, preparedDeferPush, preparedRecover, preparedLoadExport, preparedInitModule,
		preparedCallDirect, preparedTailCallDirect, preparedCallValue, preparedCallInterface, preparedSpawn,
		preparedWaitableSend, preparedWaitableRecv, preparedWaitableRecvOK,
		preparedReadEntropy, preparedCallFFI, preparedReturn:
		return fmt.Errorf("control opcode %q reached non-scheduler instruction path", inst.opcodeText())
	case preparedExtension:
		return vm.executeExtension(frame, inst)
	case preparedHasOps:
		frame.push(newBoolValue(frame.revision.availableOps[inst.queryID]))
	case preparedZero:
		payload := inst.typeOperand
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		if typ.ShapeKind() == types.Array || typ.ShapeKind() == types.Struct {
			// Zero is already represented by the destination's zero-filled
			// typed lanes. Do not construct a host tree merely to encode it.
			frame.push(vmValue{Type: typ})
		} else {
			frame.push(frame.module.zeroValue(typ))
		}
	case preparedUnary:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		out, err := frame.module.evalUnary(inst.operator, value, inst.inputKinds[0])
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedBinary:
		left, right, err := frame.pop2()
		if err != nil {
			return err
		}
		out, err := frame.module.evalBinary(inst.operator, left, right, [2]types.PrimitiveKind{inst.inputKinds[0], inst.inputKinds[1]})
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMinMax:
		values, err := frame.popN(inst.minMax.ArgCount)
		if err != nil {
			return err
		}
		out, err := frame.module.evalMinMax(inst.minMaxKind, inst.minMax.Operator, values)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedTypeAssert:
		payload := inst.typeOperand
		value, err := frame.pop()
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, err := frame.module.typeAssertionValueWithVariadic(value, typ, inst.typeVariadic)
		if err != nil {
			return newGuestPanic(err)
		}
		frame.push(out)
	case preparedTypeAssertOK:
		payload := inst.typeOperand
		value, err := frame.pop()
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, ok, err := frame.module.typeAssertOKValueWithVariadic(value, typ, inst.typeVariadic)
		if err != nil {
			return err
		}
		frame.push(out)
		frame.push(ok)
	case preparedConvert:
		payload := inst.typeOperand
		value, err := frame.pop()
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		if inst.conversion.scalarTarget() {
			if out, handled, fastErr := convertPrimitiveValue(value, typ, inst.conversion); handled || fastErr != nil {
				if fastErr != nil {
					return fastErr
				}
				frame.push(out)
				return nil
			}
		}
		out, err := frame.module.convertValueWithVariadic(value, typ, inst.typeVariadic)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMakeSequence:
		payload := inst.makeSequence
		values, err := frame.popN(payload.ElementCount)
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, err := newSequenceValueWithBatch(frame.module, typ, values, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMakeMap:
		payload := inst.makeMap
		valueCount := payload.EntryCount * 2
		popCount := valueCount
		if payload.HasCapacity {
			popCount++
		}
		values, err := frame.popN(popCount)
		if err != nil {
			return err
		}
		capacityValue := int64(valueCount / 2)
		if payload.HasCapacity {
			requested := values[valueCount]
			capacityInt, err := asInt64(requested)
			if err != nil {
				return fmt.Errorf("map size: %w", err)
			}
			capacityValue = capacityInt
			values = values[:valueCount]
		}
		_, capacity, err := vm.checkCollectionSize(0, capacityValue)
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, err := newMapValueWithCapacityBatch(frame.module, typ, values, capacity, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMakeStruct:
		payload := inst.makeStruct
		values, err := frame.popN(len(payload.Fields))
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		schema := inst.structSchema
		if schema == nil {
			schema, _ = frame.module.structSchema(typ)
		}
		out, err := newStructValueWithSchema(frame.module, typ, schema, payload.Fields, values, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMakeSlice:
		payload := inst.makeSlice
		count := 1
		if payload.HasCapacity {
			count = 2
		}
		values, err := frame.popN(count)
		if err != nil {
			return err
		}
		capacity := vmValue{}
		if payload.HasCapacity {
			capacity = values[1]
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, err := makeSliceValue(frame.module, typ, values[0], capacity, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMakeWaitable:
		payload := inst.makeWaitable
		capacity, err := frame.pop()
		if err != nil {
			return err
		}
		typ := inst.runtimeType
		if !typ.Valid() {
			typ = frame.module.runtimeType(payload.Type)
		}
		out, err := makeWaitableValueWithBatch(frame.module, typ, capacity, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedLoadIndex:
		object, index, err := frame.pop2()
		if err != nil {
			return err
		}
		out, err := indexValue(frame.module, object, index)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedLoadIndexOK:
		object, index, err := frame.pop2()
		if err != nil {
			return err
		}
		out, ok, err := mapIndexOKValues(frame.module, object, index)
		if err != nil {
			return err
		}
		frame.push(out)
		frame.push(ok)
	case preparedSlice:
		values, err := frame.popN(4)
		if err != nil {
			return err
		}
		out, err := sliceValue(frame.module, values[0], values[1], values[2], values[3])
		if err != nil {
			return newGuestPanic(err)
		}
		frame.push(out)
	case preparedLen:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		out, err := lenValue(frame.module, value)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedCap:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		out, err := capValue(frame.module, value)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedMapIterInit:
		values, err := frame.popN(1)
		if err != nil {
			return err
		}
		return frame.initMapIteratorAt(inst.localIndex, inst.local.Local, values[0])
	case preparedMapIterNext:
		return frame.nextMapIteratorAt(inst.localIndex, inst.local.Local)
	case preparedMapIterClose:
		var iterator *mapIterator
		if inst.localIndex >= 0 && inst.localIndex < len(frame.mapIteratorSlots) {
			iterator = frame.mapIteratorSlots[inst.localIndex]
		}
		if iterator != nil {
			iterator.release(vm)
		}
		if inst.localIndex >= 0 && inst.localIndex < len(frame.mapIteratorSlots) {
			frame.mapIteratorSlots[inst.localIndex] = nil
		}
	case preparedAppend:
		payload := inst.count
		values, err := frame.popN(payload.Count + 1)
		if err != nil {
			return err
		}
		out, err := appendValueWithBatch(frame.module, values[0], values[1:], payload.Expand, frame.allocationBatch)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedDelete:
		object, key, err := frame.pop2()
		if err != nil {
			return err
		}
		if err := deleteValueWithBatch(frame.module, object, key, frame.allocationBatch); err != nil {
			return err
		}
	case preparedClear:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		if err := clearValueWithBatch(frame.module, value, frame.allocationBatch); err != nil {
			return err
		}
	case preparedCopy:
		destination, source, err := frame.pop2()
		if err != nil {
			return err
		}
		out, err := copyValue(frame.module, destination, source)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedStoreIndex:
		values, err := frame.popN(3)
		if err != nil {
			return err
		}
		_, err = setIndexValueWithBatch(frame.module, values[0], values[1], values[2], frame.allocationBatch)
		if err != nil {
			return err
		}
	case preparedGetPath:
		object, err := frame.pop()
		if err != nil {
			return err
		}
		for _, step := range inst.path {
			if step.indirect {
				object, err = derefPointer(object)
				if err != nil {
					return err
				}
			}
			storage, ok := object.payload().(*vmStruct)
			if !ok || storage == nil {
				return fmt.Errorf("field path requires a struct, got %s", object.Type)
			}
			object, ok = storage.fieldAt(step.index)
			if !ok {
				object = storage.initializeField(step.index, frame.module.zeroValue(step.typ))
			}
			if !object.Type.Equal(step.typ) {
				object, err = frame.module.convertValue(object, step.typ)
				if err != nil {
					return err
				}
			}
		}
		frame.push(object)
	case preparedLoadField:
		payload := inst.field
		object, err := frame.pop()
		if err != nil {
			return err
		}
		out, err := loadFieldValue(frame.module, object, payload.Field)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedStoreField:
		payload := inst.field
		object, value, err := frame.pop2()
		if err != nil {
			return err
		}
		_, err = storeFieldValue(frame.module, object, payload.Field, value)
		if err != nil {
			return err
		}
	case preparedAddressOf:
		payload := inst.address
		value, err := frame.address(*payload)
		if err != nil {
			return err
		}
		frame.push(value)
	case preparedLoadIndirect:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		out, err := derefPointer(value)
		if err != nil {
			return err
		}
		frame.push(out)
	case preparedStoreIndirect:
		pointer, value, err := frame.pop2()
		if err != nil {
			return err
		}
		if err := storePointer(pointer, value); err != nil {
			return err
		}
	case preparedWaitableClose:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		return waitableCloseValue(frame.module, value)
	case preparedLoadLocal:
		payload := inst.local
		if inst.localIndex < 0 || inst.localIndex >= len(frame.localCells) {
			return fmt.Errorf("unknown local %q", payload.Local)
		}
		if copied, err := frame.copyCellToOutput(frame.localCells[inst.localIndex], true); copied {
			return err
		}
		slot := frame.localCells[inst.localIndex]
		frame.push(slot.load())
	case preparedStoreLocal:
		payload := inst.local
		if !payload.Rebind || inst.localIndex >= len(frame.function.LocalEscapes) || !frame.function.LocalEscapes[inst.localIndex] {
			if copied, err := frame.copyOperandToCell(inst.operands.Inputs[0], frame.localCells[inst.localIndex]); copied {
				frame.slotInput = 0
				return err
			}
		}
		value, err := frame.pop()
		if err != nil {
			return err
		}
		if inst.localIndex < 0 || inst.localIndex >= len(frame.localCells) {
			return fmt.Errorf("unknown local %q", payload.Local)
		}
		cell := frame.localCells[inst.localIndex]
		if payload.Rebind && inst.localIndex < len(frame.function.LocalEscapes) && frame.function.LocalEscapes[inst.localIndex] {
			cell = newSlot(cell.typ, cell.module, cell.variadic)
			if cell.module != nil && cell.module.vm != nil && cell.module.vm.heap != nil {
				if _, err := cell.ensureManagedCell(); err != nil {
					return err
				}
			}
			frame.localCells[inst.localIndex] = cell
		}
		if err := cell.store(value); err != nil {
			return fmt.Errorf("store local %s: %w", payload.Local, err)
		}
	case preparedLoadUpvalue:
		payload := inst.upvalue
		if inst.upvalueIndex < 0 || inst.upvalueIndex >= len(frame.upvalueCells) || frame.upvalueCells[inst.upvalueIndex] == nil {
			return fmt.Errorf("unknown upvalue %q", payload.Upvalue)
		}
		slot := frame.upvalueCells[inst.upvalueIndex]
		if copied, err := frame.copyCellToOutput(slot, false); copied {
			return err
		}
		frame.push(slot.load())
	case preparedStoreUpvalue:
		payload := inst.upvalue
		if copied, err := frame.copyOperandToCell(inst.operands.Inputs[0], frame.upvalueCells[inst.upvalueIndex]); copied {
			frame.slotInput = 0
			return err
		}
		value, err := frame.pop()
		if err != nil {
			return err
		}
		if inst.upvalueIndex < 0 || inst.upvalueIndex >= len(frame.upvalueCells) || frame.upvalueCells[inst.upvalueIndex] == nil {
			return fmt.Errorf("unknown upvalue %q", payload.Upvalue)
		}
		slot := frame.upvalueCells[inst.upvalueIndex]
		if err := slot.store(value); err != nil {
			return fmt.Errorf("store upvalue %s: %w", payload.Upvalue, err)
		}
	case preparedLoadGlobal:
		payload := inst.global
		if inst.globalIndex < 0 || inst.globalIndex >= len(frame.module.globalCells) {
			return fmt.Errorf("unknown global %q", payload.Global)
		}
		slot := frame.module.globalCells[inst.globalIndex]
		if copied, err := frame.copyCellToOutput(slot, false); copied {
			return err
		}
		frame.push(slot.load())
	case preparedStoreGlobal:
		payload := inst.global
		if copied, err := frame.copyOperandToCell(inst.operands.Inputs[0], frame.module.globalCells[inst.globalIndex]); copied {
			frame.slotInput = 0
			return err
		}
		value, err := frame.pop()
		if err != nil {
			return err
		}
		if inst.globalIndex < 0 || inst.globalIndex >= len(frame.module.globalCells) {
			return fmt.Errorf("unknown global %q", payload.Global)
		}
		slot := frame.module.globalCells[inst.globalIndex]
		if err := slot.store(value); err != nil {
			return fmt.Errorf("store global %s: %w", payload.Global, err)
		}
	case preparedJump:
		frame.pc = inst.jumpPC
		return nil
	case preparedJumpIf:
		condition, err := frame.pop()
		if err != nil {
			return err
		}
		ok, err := truthy(condition)
		if err != nil {
			return err
		}
		if ok != inst.jump.Negate {
			frame.pc = inst.jumpPC
		}
	case preparedMakeClosure:
		payload := inst.closure
		if payload.Function == "" {
			return errors.New("make_closure missing function")
		}
		targetModule, err := vm.directCallModule(frame.module, payload.ModulePath)
		if err != nil {
			return err
		}
		target, ok := targetModule.executable.Functions[payload.Function]
		if !ok {
			return fmt.Errorf("unknown function %q", payload.Function)
		}
		if len(payload.Captures) != len(target.Decl.Upvalues) {
			return fmt.Errorf("closure %s capture count mismatch: got %d, want %d", payload.Function, len(payload.Captures), len(target.Decl.Upvalues))
		}
		captureSlots := make([]*slot, len(payload.Captures))
		for i, capture := range payload.Captures {
			slot, err := frame.capture(capture)
			if err != nil {
				return err
			}
			captureSlots[i] = slot
		}
		frame.push(newVMValue("Function", functionRef{
			ModulePath:   targetModule.executable.Artifact.Module.Path,
			FunctionID:   payload.Function,
			exact:        targetModule,
			captureSlots: captureSlots,
		}))
	case preparedCollectionSize:
		capacity, err := frame.pop()
		if err != nil {
			return err
		}
		box, err := frame.pop()
		if err != nil {
			return err
		}
		object, _, err := reflectDynamicValue(intrinsicContext{module: frame.module}, box)
		if err != nil {
			return err
		}
		wantCap, _ := capacity.boolValue()
		if !frame.module.isWaitableTypeName(object.Type) && (wantCap || !frame.module.isMapType(object.Type)) {
			return newGuestPanic(errors.New("expected map length or channel size"))
		}
		var size vmValue
		if wantCap {
			size, err = capValue(frame.module, object)
		} else {
			size, err = lenValue(frame.module, object)
		}
		if err != nil {
			return err
		}
		frame.push(size)
	case preparedMapLookupDynamic, preparedMapEntryIDs, preparedMapReadEntry:
		var arg vmValue
		var err error
		if inst.op == preparedMapLookupDynamic || inst.op == preparedMapReadEntry {
			arg, err = frame.pop()
			if err != nil {
				return err
			}
		}
		box, err := frame.pop()
		if err != nil {
			return err
		}
		object, ok, err := reflectDynamicValue(intrinsicContext{module: frame.module}, box)
		if err != nil {
			return err
		}
		if !ok || !frame.module.isMapType(object.Type) {
			return newGuestPanic(errors.New("expected map"))
		}
		storage, _ := object.payload().(*vmMap)
		switch inst.op {
		case preparedMapLookupDynamic:
			key, valid, err := reflectDynamicValue(intrinsicContext{module: frame.module}, arg)
			if err != nil {
				return err
			}
			if !valid {
				key = arg
			}
			value, found, err := mapIndexOKValues(frame.module, object, key)
			if err != nil {
				return newGuestPanic(err)
			}
			boxed, err := frame.module.coerceAssignableValue(value, "Any")
			if err != nil {
				return err
			}
			frame.push(boxed)
			frame.push(found)
		case preparedMapEntryIDs:
			ids := storage.entryIdentities()
			items := make([]vmValue, len(ids))
			for i, id := range ids {
				items[i] = newVMValue("Uint64", id)
			}
			frame.push(newSliceValue("Slice<Uint64>", items))
		case preparedMapReadEntry:
			var entry vmMapEntry
			found := false
			if storage != nil {
				entry, found = storage.loadIdentity(arg.scalar)
			}
			for _, v := range []vmValue{entry.Key, entry.Value} {
				boxed := frame.module.zeroValue("Any")
				if found {
					boxed, err = frame.module.coerceAssignableValue(v, "Any")
					if err != nil {
						return err
					}
				}
				frame.push(boxed)
			}
			frame.push(newBoolValue(found))
		}
	case preparedReinterpret:
		value, err := frame.pop()
		if err != nil {
			return err
		}
		switch {
		case value.Type.Primitive(types.PrimitiveFloat32):
			frame.push(newVMValue("Uint32", uint64(math.Float32bits(float32(math.Float64frombits(value.scalar))))))
		case value.Type.Primitive(types.PrimitiveFloat64):
			frame.push(newVMValue("Uint64", value.scalar))
		case value.Type.Primitive(types.PrimitiveUint32):
			frame.push(newVMValue("Float32", float64(math.Float32frombits(uint32(value.scalar)))))
		case value.Type.Primitive(types.PrimitiveUint64):
			frame.push(newVMValue("Float64", math.Float64frombits(value.scalar)))
		default:
			return errors.New("invalid reinterpret operand")
		}
	case preparedTimerArm:
		args, err := frame.popN(3)
		if err != nil {
			return err
		}
		return vm.startTimer(task.scope, frame.module, args[0], time.Duration(int64(args[1].scalar)), time.Duration(int64(args[2].scalar)))
	case preparedTimerDisarm:
		signal, err := frame.pop()
		if err != nil {
			return err
		}
		stopped, err := vm.stopTimer(frame.module, signal)
		if err != nil {
			return err
		}
		frame.push(newBoolValue(stopped))
	case preparedMutexLock, preparedMutexTryLock, preparedMutexUnlock:
		address, err := frame.pop()
		if err != nil {
			return err
		}
		ctx := intrinsicContext{vm: vm, module: frame.module, task: task, batch: task.allocationBatch}
		switch inst.op {
		case preparedMutexLock:
			err = mutexLock(ctx, address)
		case preparedMutexUnlock:
			err = mutexUnlock(ctx, address)
		case preparedMutexTryLock:
			acquired, err := mutexTryLock(ctx, address)
			if err != nil {
				return err
			}
			frame.push(newBoolValue(acquired))
		}
		return err
	case preparedCallIntrinsic:
		payload := inst.primitive
		args, err := frame.popN(payload.ArgCount)
		if err != nil {
			return err
		}
		values, err := inst.implementation(intrinsicContext{vm: vm, module: frame.module, task: task, batch: task.allocationBatch}, args)
		task.preparingSelection = nil
		if err != nil {
			var request *artifactCallbackRequest
			if errors.As(err, &request) {
				request.resumeResults = payload.ResultCount
				return request
			}
			return err
		}
		if len(values) != payload.ResultCount {
			return fmt.Errorf("intrinsic %q returned %d values, want %d", payload.ID, len(values), payload.ResultCount)
		}
		for _, value := range values {
			frame.push(value)
		}
	default:
		return fmt.Errorf("unsupported opcode %q", inst.opcodeText())
	}
	return nil
}
