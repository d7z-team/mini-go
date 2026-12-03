package runtime

import (
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/ffi"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type preparedOpcode uint8

const (
	preparedConst preparedOpcode = iota
	preparedZero
	preparedHasOps
	preparedPop
	preparedUnary
	preparedBinary
	preparedMinMax
	preparedLoadLocal
	preparedStoreLocal
	preparedLoadUpvalue
	preparedStoreUpvalue
	preparedLoadGlobal
	preparedStoreGlobal
	preparedJump
	preparedJumpIf
	preparedReturn
	preparedPanic
	preparedRecover
	preparedDeferPush
	preparedCallValue
	preparedCallDirect
	preparedTailCallDirect
	preparedCallInterface
	preparedMakeClosure
	preparedMakeSequence
	preparedMakeMap
	preparedMakeStruct
	preparedMakeSlice
	preparedMakeWaitable
	preparedLoadIndex
	preparedLoadIndexOK
	preparedStringRuneAt
	preparedStringNextRuneIndex
	preparedSlice
	preparedLen
	preparedCap
	preparedAppend
	preparedDelete
	preparedClear
	preparedCopy
	preparedMapKeys
	preparedMapIterInit
	preparedMapIterNext
	preparedMapIterClose
	preparedLoadField
	preparedStoreIndex
	preparedStoreField
	preparedTypeAssert
	preparedTypeAssertOK
	preparedConvert
	preparedAddressOf
	preparedLoadIndirect
	preparedStoreIndirect
	preparedWaitableSend
	preparedWaitableRecv
	preparedWaitableRecvOK
	preparedWaitableCanRecv
	preparedWaitableTryRecv
	preparedWaitableTrySend
	preparedWaitableCanSend
	preparedWaitableClose
	preparedInitModule
	preparedLoadExport
	preparedSpawn
	preparedCallFFI
	preparedReadEntropy
	preparedCallIntrinsic
	preparedSelect
	preparedTypeDispatch
	preparedGetPath
	preparedReinterpret
	preparedTimerArm
	preparedTimerDisarm
	preparedMutexLock
	preparedMutexTryLock
	preparedMutexUnlock
	preparedMapLookupDynamic
	preparedMapEntryIDs
	preparedMapReadEntry
	preparedCollectionSize
)

var preparedOpcodes = map[ir.Opcode]preparedOpcode{
	ir.OpHasOps:       preparedHasOps,
	ir.OpReinterpret:  preparedReinterpret,
	ir.OpTimerArm:     preparedTimerArm,
	ir.OpTimerDisarm:  preparedTimerDisarm,
	ir.OpMutexLock:    preparedMutexLock,
	ir.OpMutexTryLock: preparedMutexTryLock,
	ir.OpMutexUnlock:  preparedMutexUnlock,
	ir.OpGetPath:      preparedGetPath,

	ir.OpTypeDispatch:        preparedTypeDispatch,
	ir.OpSelect:              preparedSelect,
	ir.OpMapIterInit:         preparedMapIterInit,
	ir.OpMapIterNext:         preparedMapIterNext,
	ir.OpMapIterClose:        preparedMapIterClose,
	ir.OpConst:               preparedConst,
	ir.OpZero:                preparedZero,
	ir.OpPop:                 preparedPop,
	ir.OpUnary:               preparedUnary,
	ir.OpBinary:              preparedBinary,
	ir.OpMinMax:              preparedMinMax,
	ir.OpLoadLocal:           preparedLoadLocal,
	ir.OpStoreLocal:          preparedStoreLocal,
	ir.OpLoadUpvalue:         preparedLoadUpvalue,
	ir.OpStoreUpvalue:        preparedStoreUpvalue,
	ir.OpLoadGlobal:          preparedLoadGlobal,
	ir.OpStoreGlobal:         preparedStoreGlobal,
	ir.OpJump:                preparedJump,
	ir.OpJumpIf:              preparedJumpIf,
	ir.OpReturn:              preparedReturn,
	ir.OpPanic:               preparedPanic,
	ir.OpRecover:             preparedRecover,
	ir.OpDeferPush:           preparedDeferPush,
	ir.OpCallValue:           preparedCallValue,
	ir.OpCallDirect:          preparedCallDirect,
	ir.OpCallInterface:       preparedCallInterface,
	ir.OpTailCallDirect:      preparedTailCallDirect,
	ir.OpMakeClosure:         preparedMakeClosure,
	ir.OpMakeSequence:        preparedMakeSequence,
	ir.OpMakeMap:             preparedMakeMap,
	ir.OpMakeStruct:          preparedMakeStruct,
	ir.OpMakeSlice:           preparedMakeSlice,
	ir.OpMakeWaitable:        preparedMakeWaitable,
	ir.OpLoadIndex:           preparedLoadIndex,
	ir.OpLoadIndexOK:         preparedLoadIndexOK,
	ir.OpStringRuneAt:        preparedStringRuneAt,
	ir.OpStringNextRuneIndex: preparedStringNextRuneIndex,
	ir.OpSlice:               preparedSlice,
	ir.OpLen:                 preparedLen,
	ir.OpCap:                 preparedCap,
	ir.OpAppend:              preparedAppend,
	ir.OpDelete:              preparedDelete,
	ir.OpClear:               preparedClear,
	ir.OpCopy:                preparedCopy,
	ir.OpMapKeys:             preparedMapKeys,
	ir.OpLoadField:           preparedLoadField,
	ir.OpStoreIndex:          preparedStoreIndex,
	ir.OpStoreField:          preparedStoreField,
	ir.OpTypeAssert:          preparedTypeAssert,
	ir.OpTypeAssertOK:        preparedTypeAssertOK,
	ir.OpConvert:             preparedConvert,
	ir.OpAddressOf:           preparedAddressOf,
	ir.OpLoadIndirect:        preparedLoadIndirect,
	ir.OpStoreIndirect:       preparedStoreIndirect,
	ir.OpWaitableSend:        preparedWaitableSend,
	ir.OpWaitableRecv:        preparedWaitableRecv,
	ir.OpWaitableRecvOK:      preparedWaitableRecvOK,
	ir.OpWaitableCanRecv:     preparedWaitableCanRecv,
	ir.OpWaitableTryRecv:     preparedWaitableTryRecv,
	ir.OpWaitableTrySend:     preparedWaitableTrySend,
	ir.OpWaitableCanSend:     preparedWaitableCanSend,
	ir.OpWaitableClose:       preparedWaitableClose,
	ir.OpInitModule:          preparedInitModule,
	ir.OpLoadExport:          preparedLoadExport,
	ir.OpSpawn:               preparedSpawn,
	ir.OpCallImport:          preparedCallIntrinsic,
}

type preparedOperator uint8

const (
	operatorInvalid preparedOperator = iota
	operatorNot
	operatorAdd
	operatorSub
	operatorMul
	operatorDiv
	operatorMod
	operatorBitAnd
	operatorBitOr
	operatorBitXor
	operatorBitClear
	operatorShiftLeft
	operatorShiftRight
	operatorComplex
	operatorReal
	operatorImag
	operatorEqual
	operatorNotEqual
	operatorLess
	operatorGreater
	operatorLessEqual
	operatorGreaterEqual
	operatorAnd
	operatorOr
)

func parsePreparedOperator(value string) (preparedOperator, bool) {
	switch value {
	case "!":
		return operatorNot, true
	case "+":
		return operatorAdd, true
	case "-":
		return operatorSub, true
	case "*":
		return operatorMul, true
	case "/":
		return operatorDiv, true
	case "%":
		return operatorMod, true
	case "&":
		return operatorBitAnd, true
	case "|":
		return operatorBitOr, true
	case "^":
		return operatorBitXor, true
	case "&^":
		return operatorBitClear, true
	case "<<":
		return operatorShiftLeft, true
	case ">>":
		return operatorShiftRight, true
	case "complex":
		return operatorComplex, true
	case "real":
		return operatorReal, true
	case "imag":
		return operatorImag, true
	case "==":
		return operatorEqual, true
	case "!=":
		return operatorNotEqual, true
	case "<":
		return operatorLess, true
	case ">":
		return operatorGreater, true
	case "<=":
		return operatorLessEqual, true
	case ">=":
		return operatorGreaterEqual, true
	case "&&":
		return operatorAnd, true
	case "||":
		return operatorOr, true
	default:
		return operatorInvalid, false
	}
}

func (operator preparedOperator) String() string {
	return [...]string{"", "!", "+", "-", "*", "/", "%", "&", "|", "^", "&^", "<<", ">>", "complex", "real", "imag", "==", "!=", "<", ">", "<=", ">=", "&&", "||"}[operator]
}

type preparedInstruction struct {
	*preparedInstructionData
	operands       *ir.RegisterFlow
	op             preparedOpcode
	wireOpcode     ir.Opcode
	kernel         scalarKernel
	operator       preparedOperator
	inputKinds     [3]types.PrimitiveKind
	inputShape     types.Kind
	outputKind     types.PrimitiveKind
	logicalCost    uint32
	queryID        uint32
	effects        ir.Effects
	control        bool
	private        bool
	indexInRange   bool
	scalarReleases bool
}

type preparedInstructionData struct {
	*preparedInstructionAux
	scalarInputs  [2]preparedScalarOperand
	scalarOutput  int32
	arrayLength   uint64
	fieldOffset   uint32
	fieldLayout   *preparedValueLayout
	position      *positionPlan
	constant      *ir.ConstPayload
	local         *ir.LocalPayload
	jump          *ir.JumpPayload
	constantIndex int
	localIndex    int
	upvalueIndex  int
	globalIndex   int
	jumpPC        int
	runtimeType   vmType
}

// Variable-arity and dynamic descriptors are absent from ordinary scalar ops.
type preparedInstructionAux struct {
	opset              *ir.OpSetPayload
	place              *preparedPlace
	addressPlan        *preparedAddress
	arguments          []preparedArgument
	typeOperand        *ir.TypePayload
	makeSequence       *ir.MakeSequencePayload
	makeMap            *ir.MakeMapPayload
	makeStruct         *ir.MakeStructPayload
	makeSlice          *ir.MakeSlicePayload
	makeWaitable       *ir.MakeWaitablePayload
	count              *ir.CountPayload
	field              *ir.FieldPayload
	export             *ir.ExportPayload
	initModule         *ir.InitModulePayload
	upvalue            *ir.UpvaluePayload
	global             *ir.GlobalPayload
	address            *ir.AddressPayload
	call               *ir.CallPayload
	interfaceCall      *ir.CallInterfacePayload
	interfaceCallIndex int
	closure            *ir.ClosurePayload
	returnValue        *ir.ReturnPayload
	deferValue         *ir.DeferPayload
	binding            *ffi.Import
	primitive          *ir.IntrinsicDescriptor
	reflectRead        bool
	reflectWrite       bool
	implementation     intrinsicFunc
	selection          *ir.SelectPayload
	typeDispatch       *ir.TypeDispatchPayload
	dispatch           *preparedTypeSwitch
	minMax             *ir.MinMaxPayload
	fieldPath          *ir.FieldPathPayload
	path               []preparedField
	typeVariadic       bool
	structSchema       *structSchema
	callModule         string
	callModuleIndex    int
	callFunctionIndex  int
	conversion         conversionMetadata
	minMaxKind         minMaxValueKind
}

// A negative register denotes immutable bits prepared by the loader. Frame
// registers use physical offsets shared by local and temporary scalar banks.
type preparedScalarOperand struct {
	bits     uint64
	register int32
}

type preparedArgument struct {
	typ       vmType
	primitive types.PrimitiveKind
	copy      bool
}

func (inst *preparedInstruction) classifyPrivate(localTypes []vmType, localEscapes []bool) bool {
	if inst == nil || inst.control || inst.logicalCost == 0 {
		return false
	}
	if inst.effects&(ir.EffectCall|ir.EffectSuspend|ir.EffectHost|ir.EffectControl) != 0 {
		return false
	}
	for index, operand := range inst.operands.Inputs {
		if operand.Kind == ir.OperandLocal && localEscapes[operand.Index] {
			return false
		}
		if operand.Kind == ir.OperandConstant && index < len(inst.inputKinds) &&
			(inst.inputKinds[index] == types.PrimitiveString || inst.inputKinds[index] == types.PrimitiveComplex64 || inst.inputKinds[index] == types.PrimitiveComplex128) {
			return false
		}
	}
	for _, output := range inst.operands.Outputs {
		if output&ir.LocalOutput != 0 && localEscapes[output&^ir.LocalOutput] {
			return false
		}
	}
	inputPrimitive, outputPrimitive := inst.inputKinds[0], inst.outputKind
	scalar := func(primitive types.PrimitiveKind) bool {
		return primitive >= types.PrimitiveBool && primitive <= types.PrimitiveComplex128 && primitive != types.PrimitiveString
	}
	switch inst.op {
	case preparedZero, preparedConst:
		return scalar(outputPrimitive)
	case preparedTypeAssert:
		return scalar(outputPrimitive) && outputPrimitive <= types.PrimitiveFloat64
	case preparedConvert:
		return scalar(inputPrimitive) && scalar(outputPrimitive) &&
			(inputPrimitive == types.PrimitiveBool) == (outputPrimitive == types.PrimitiveBool)
	case preparedUnary:
		return scalar(inputPrimitive) && scalar(outputPrimitive)
	case preparedBinary:
		return scalar(inputPrimitive) && scalar(inst.inputKinds[1]) && scalar(outputPrimitive)
	case preparedLoadLocal, preparedStoreLocal:
		return inst.localIndex >= 0 && inst.localIndex < len(localTypes) &&
			inst.localIndex < len(localEscapes) && !localEscapes[inst.localIndex] &&
			directFrameLocal(localTypes[inst.localIndex])
	case preparedJump:
		return true
	case preparedJumpIf:
		return inputPrimitive == types.PrimitiveBool
	case preparedPop:
		return scalar(inputPrimitive)
	case preparedLoadIndex, preparedStringRuneAt, preparedStringNextRuneIndex:
		return (inputPrimitive == types.PrimitiveString || (inst.arrayLength != 0 || inst.inputShape == types.Slice) && scalar(outputPrimitive)) && inst.inputKinds[1] >= types.PrimitiveInt && inst.inputKinds[1] <= types.PrimitiveUintptr
	case preparedLen, preparedCap:
		// Descriptor reads touch frame-owned headers. Channel state still uses
		// the owner path; a slice's backing need not be read for len/cap.
		return inst.inputShape == types.Array || inst.inputShape == types.Slice || inputPrimitive == types.PrimitiveString && inst.op == preparedLen
	case preparedLoadField, preparedGetPath:
		return inst.fieldLayout != nil && scalar(outputPrimitive)
	default:
		return false
	}
}

func (inst preparedInstruction) opcodeText() string {
	if inst.wireOpcode == ir.OpReflect && inst.preparedInstructionAux != nil && inst.primitive != nil {
		return inst.primitive.ReflectName()
	}
	return inst.wireOpcode.String()
}

func decodePreparedPayload[T any](inst ir.Instruction) (*T, error) {
	if payload, ok := inst.Payload.(T); ok {
		return &payload, nil
	}
	var payload T
	return nil, fmt.Errorf("instruction payload %T does not match %T", inst.Payload, payload)
}

func prepareInstruction(inst ir.Instruction, cold ...*preparedInstructionData) (preparedInstruction, error) {
	op, ok := preparedOpcodes[inst.Op]
	descriptor, dynamic := inst.OperationContract()
	if dynamic {
		switch descriptor.ID {
		case "reflect.map_lookup":
			op = preparedMapLookupDynamic
		case "reflect.map_entry_ids":
			op = preparedMapEntryIDs
		case "reflect.map_read_entry":
			op = preparedMapReadEntry
		case "reflect.collection_size":
			op = preparedCollectionSize
		default:
			op = preparedCallIntrinsic
		}
	} else if !ok {
		return preparedInstruction{}, fmt.Errorf("unknown opcode %q", inst.Op)
	}
	data := &preparedInstructionData{}
	if len(cold) != 0 {
		data = cold[0]
	}
	data.scalarOutput = -1
	for index := range data.scalarInputs {
		data.scalarInputs[index].register = -2
	}
	data.constantIndex, data.localIndex, data.upvalueIndex, data.globalIndex, data.jumpPC = -1, -1, -1, -1, -1
	switch op {
	case preparedUnary, preparedBinary, preparedConst, preparedLoadLocal, preparedStoreLocal,
		preparedJump, preparedJumpIf, preparedPop, preparedLoadIndex, preparedLen, preparedCap:
	default:
		data.preparedInstructionAux = &preparedInstructionAux{callModuleIndex: -1, callFunctionIndex: -1}
	}
	out := preparedInstruction{preparedInstructionData: data, op: op, wireOpcode: inst.Op, control: preparedControlOpcode(op), effects: inst.Effects()}

	var err error
	switch op {
	case preparedHasOps:
		out.opset, err = decodePreparedPayload[ir.OpSetPayload](inst)
	case preparedSelect:
		out.selection, err = decodePreparedPayload[ir.SelectPayload](inst)
	case preparedTypeDispatch:
		out.typeDispatch, err = decodePreparedPayload[ir.TypeDispatchPayload](inst)
	case preparedConst:
		out.constant, err = decodePreparedPayload[ir.ConstPayload](inst)
	case preparedZero, preparedTypeAssert, preparedTypeAssertOK, preparedConvert:
		out.typeOperand, err = decodePreparedPayload[ir.TypePayload](inst)
	case preparedUnary, preparedBinary:
		var payload *ir.OperatorPayload
		payload, err = decodePreparedPayload[ir.OperatorPayload](inst)
		if err == nil {
			var ok bool
			out.operator, ok = parsePreparedOperator(payload.Operator)
			if !ok {
				err = fmt.Errorf("unknown operator %q", payload.Operator)
			}
		}
	case preparedMinMax:
		out.minMax, err = decodePreparedPayload[ir.MinMaxPayload](inst)
	case preparedMakeSequence:
		out.makeSequence, err = decodePreparedPayload[ir.MakeSequencePayload](inst)
	case preparedMakeMap:
		out.makeMap, err = decodePreparedPayload[ir.MakeMapPayload](inst)
	case preparedMakeStruct:
		out.makeStruct, err = decodePreparedPayload[ir.MakeStructPayload](inst)
	case preparedMakeSlice:
		out.makeSlice, err = decodePreparedPayload[ir.MakeSlicePayload](inst)
	case preparedMakeWaitable:
		out.makeWaitable, err = decodePreparedPayload[ir.MakeWaitablePayload](inst)
	case preparedAppend:
		out.count, err = decodePreparedPayload[ir.CountPayload](inst)
	case preparedGetPath:
		out.fieldPath, err = decodePreparedPayload[ir.FieldPathPayload](inst)
	case preparedLoadField, preparedStoreField:
		out.field, err = decodePreparedPayload[ir.FieldPayload](inst)
	case preparedLoadExport:
		out.export, err = decodePreparedPayload[ir.ExportPayload](inst)
	case preparedInitModule:
		out.initModule, err = decodePreparedPayload[ir.InitModulePayload](inst)
	case preparedLoadLocal, preparedStoreLocal, preparedMapIterInit, preparedMapIterNext, preparedMapIterClose:
		out.local, err = decodePreparedPayload[ir.LocalPayload](inst)
	case preparedLoadUpvalue, preparedStoreUpvalue:
		out.upvalue, err = decodePreparedPayload[ir.UpvaluePayload](inst)
	case preparedLoadGlobal, preparedStoreGlobal:
		out.global, err = decodePreparedPayload[ir.GlobalPayload](inst)
	case preparedAddressOf:
		out.address, err = decodePreparedPayload[ir.AddressPayload](inst)
		if err == nil && out.address.Kind == "export" {
			out.control = true
		}
	case preparedJump, preparedJumpIf:
		out.jump, err = decodePreparedPayload[ir.JumpPayload](inst)
	case preparedCallDirect, preparedTailCallDirect, preparedCallValue, preparedSpawn:
		out.call, err = decodePreparedPayload[ir.CallPayload](inst)
	case preparedCallInterface:
		out.interfaceCall, err = decodePreparedPayload[ir.CallInterfacePayload](inst)
	case preparedMakeClosure:
		out.closure, err = decodePreparedPayload[ir.ClosurePayload](inst)
	case preparedReturn:
		out.returnValue, err = decodePreparedPayload[ir.ReturnPayload](inst)
	case preparedDeferPush:
		out.deferValue, err = decodePreparedPayload[ir.DeferPayload](inst)
	case preparedCallIntrinsic:
		if !dynamic {
			payload, err := decodePreparedPayload[ir.CallImportPayload](inst)
			if err != nil {
				return out, err
			}
			descriptor, ok = payload.Contract()
			if ok && payload.Route != "" {
				out.binding = &ffi.Import{Route: payload.Route, Name: string(payload.Name), ContractHash: payload.ContractHash, ReceiverHash: payload.ReceiverHash, Ownership: payload.Ownership}
				out.op, out.control = preparedCallFFI, true
				break
			}
			if !ok {
				return out, fmt.Errorf("unknown host import %q", payload.Name)
			}
		}
		if descriptor.ID == "host.entropy_read_v1" {
			out.op, out.control = preparedReadEntropy, true
			break
		}
		if descriptor.ID == "host.call_bytes_v1" {
			out.op, out.control = preparedCallFFI, true
			break
		}
		out.primitive = &descriptor
		out.reflectRead = strings.HasPrefix(string(descriptor.ID), "reflect.value_read_")
		out.reflectWrite = descriptor.ID == "reflect.value_write"
		out.implementation = intrinsicImplementations[descriptor.ID]
		if out.implementation == nil {
			return out, fmt.Errorf("missing implementation for %s", descriptor.ID)
		}
	}
	return out, err
}

func preparedControlOpcode(op preparedOpcode) bool {
	switch op {
	case preparedSelect:
		return true
	case preparedLoadExport, preparedInitModule,
		preparedCallDirect, preparedTailCallDirect, preparedCallValue, preparedCallInterface,
		preparedSpawn, preparedWaitableSend, preparedWaitableRecv, preparedWaitableRecvOK,
		preparedReadEntropy, preparedCallFFI, preparedDeferPush, preparedRecover,
		preparedPanic, preparedReturn:
		return true
	default:
		return false
	}
}
