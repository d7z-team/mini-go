package runtime

import (
	"bytes"
	"fmt"
	"strings"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type executable struct {
	StableGlobals      map[string]bool
	SymbolLayout       ir.SymbolLayout
	InterfaceCallSites int
	Artifact           ir.Artifact
	Hash               string
	Types              map[string]types.TypeNode
	Functions          map[string]*loadedFunction
	FunctionOrder      []*loadedFunction
	FunctionIndexes    map[string]int
	Exports            map[string]ir.Export
	Constants          map[string]int
	Globals            map[string]int
	StorageTypeKeys    []string
	runtimeTypes       map[types.TypeRef]vmType
}

func (e *executable) hasType(name string) bool {
	if e == nil {
		return false
	}
	_, ok := e.Types[strings.TrimSpace(name)]
	return ok
}

func (e *executable) typeShape(node types.TypeNode) (types.TypeNode, bool) {
	if e == nil {
		return types.TypeNode{}, false
	}
	return e.Artifact.TypeTable.Node(e.Artifact.TypeTable.Underlying(types.Ref(node)))
}

func (e *executable) typeFields(node types.TypeNode) []types.Field {
	shape, ok := e.typeShape(node)
	if !ok || shape.Kind != types.Struct {
		return nil
	}
	return shape.Fields
}

type loader struct {
	Limits ir.ValidationLimits
}

type loadedFunction struct {
	Storage          *frameStoragePlan
	Decl             ir.Function
	Instructions     []preparedInstruction
	Operations       []preparedOperation
	ScalarConstants  []uint64
	LocalIndexes     map[string]int
	UpvalueIndexes   map[string]int
	ResultTypes      []vmType
	ResultLayouts    []preparedValueLayout
	LocalTypes       []vmType
	LocalLayouts     []preparedValueLayout
	LocalVariadic    []bool
	LocalEscapes     []bool
	TemporaryTypes   []vmType
	TemporaryLayouts []preparedValueLayout
	// FrameValueBytes excludes captured cells, whose count is checked when the
	// closure is bound. All declared local, temporary and result costs are fixed.
	FrameValueBytes int64
	// These facts classify storage only. Liveness remains a property of the
	// current instruction and frame state.
	ReferenceCells []bool
	ReferenceMaps  [][]uint64
}

func newLoader() *loader {
	return &loader{Limits: ir.DefaultValidationLimits()}
}

func (l *loader) load(artifact ir.Artifact) (*executable, error) {
	pkg, err := ir.FreezePackage(artifact)
	if err != nil {
		return nil, err
	}
	return l.loadPackage(pkg)
}

func (l *loader) loadPackage(pkg ir.Package) (*executable, error) {
	if err := pkg.CheckLimits(l.validationLimits()); err != nil {
		return nil, err
	}
	artifact, hash := pkg.CopyDeclarations(), pkg.Hash()
	constantIndexes := make(map[string]int, len(artifact.Constants))
	for i, constant := range artifact.Constants {
		constantIndexes[constant.ID] = i
	}
	globalIndexes := make(map[string]int, len(artifact.Globals))
	for i, global := range artifact.Globals {
		globalIndexes[global.ID] = i
	}
	functions := make(map[string]*loadedFunction, len(artifact.Functions))
	functionOrder := make([]*loadedFunction, 0, len(artifact.Functions))
	functionIndexes := make(map[string]int, len(artifact.Functions))
	interfaceCallSites := 0
	// Every reference here belongs to the same artifact table. Reuse its
	// immutable plan across functions; the lookup itself ends with loading.
	layouts := make(map[types.TypeRef]preparedValueLayout)
	mapPlans := make(map[types.TypeRef]*preparedMapLayout)
	runtimeTypes := make(map[types.TypeRef]vmType)
	typeDirectory := newRuntimeTypeDirectory(&artifact.TypeTable)
	prepareType := func(ref types.TypeRef) vmType {
		if typ, ok := runtimeTypes[ref]; ok {
			return typ
		}
		typ, exists := typeDirectory.types[ref]
		if !exists {
			typ = runtimeTypeWithTable(ref, &artifact.TypeTable)
		}
		typ = typ.withDisplay(types.FormatWithTable(&artifact.TypeTable, ref), typ.isStandalone())
		runtimeTypes[ref] = typ
		return typ
	}
	prepareTypeLayout := func(typ vmType) preparedValueLayout {
		if layout, ok := layouts[typ.ref()]; ok {
			return layout
		}
		layout, _ := buildPreparedValueLayout(typ, map[string]bool{}, nil)
		layouts[typ.ref()] = layout
		return layout
	}
	plans := make([]instructionPlan, len(artifact.Instructions))
	for i, c := range artifact.Instructions {
		plan := &plans[i]
		plan.key, plan.snapshot = c.Key, c.Snapshot
		plan.resident = uint64(len(c.Inputs))*uint64(unsafe.Sizeof(instructionOperand{})) + uint64(len(c.Outputs))*uint64(unsafe.Sizeof(instructionResult{}))
		plan.inputs = make([]instructionLane, len(c.Inputs))
		for j := range c.Inputs {
			in := &c.Inputs[j]
			typ := prepareType(in.Type)
			item := typ
			switch typ.ShapeKind() {
			case types.Slice:
				item, _ = typ.SliceElem()
			case types.Pointer:
				item, _ = typ.PointerElem()
			case types.Array:
				_, item, _ = typ.ArrayInfo()
			}
			if typ.Primitive(types.PrimitiveString) {
				item = predeclaredRuntimeTypes["Uint8"]
			}
			layout := prepareTypeLayout(item)
			if !layout.Prepared {
				return nil, fmt.Errorf("%s: invalid input layout", c.Key)
			}
			plan.inputs[j] = instructionLane{
				spec: in, writable: in.Writable(), typ: typ, layout: prepareTypeLayout(typ),
				item: item, element: layout,
			}
		}
	}
	for functionIndex, fn := range artifact.Functions {
		code := pkg.FunctionCode(functionIndex)
		operands := code.CopyOperands()
		flow, err := pkg.CopyControlFlow(fn.ID)
		if err != nil {
			return nil, fmt.Errorf("function %s: %w", fn.ID, err)
		}
		resultTypes := make([]vmType, len(fn.Signature.Results))
		for i, result := range fn.Signature.Results {
			resultTypes[i] = prepareType(result)
		}
		localIndexes := make(map[string]int, len(fn.Locals))
		localTypes := make([]vmType, len(fn.Locals))
		localVariadic := make([]bool, len(fn.Locals))
		localEscapes := make([]bool, len(fn.Locals))
		localReferences := make([]bool, len(fn.Locals))
		localLayouts := make([]preparedValueLayout, len(fn.Locals))
		for i, local := range fn.Locals {
			localIndexes[local.ID] = i
			localTypes[i] = prepareType(local.Type)
			localLayouts[i] = prepareTypeLayout(localTypes[i])
			localReferences[i] = runtimeTypeMayOwnStorage(localTypes[i])
			if signature, ok := artifact.TypeTable.IsFunction(local.Type); ok {
				localVariadic[i] = signature.Variadic
			}
		}
		upvalueIndexes := make(map[string]int, len(fn.Upvalues))
		for i, upvalue := range fn.Upvalues {
			upvalueIndexes[upvalue.ID] = i
		}
		resultLayouts := make([]preparedValueLayout, len(resultTypes))
		for index, typ := range resultTypes {
			resultLayouts[index] = prepareTypeLayout(typ)
		}
		temporaryTypes := make([]vmType, len(fn.Code.Types))
		temporaryLayouts := make([]preparedValueLayout, len(fn.Code.Types))
		for index, ref := range fn.Code.Types {
			temporaryTypes[index] = prepareType(ref)
			temporaryLayouts[index] = prepareTypeLayout(temporaryTypes[index])
		}
		instructions := make([]preparedInstruction, 0, code.InstructionCount())
		cold := make([]preparedInstructionData, code.InstructionCount())
		for i, packed := range code.Instructions() {
			payload, err := code.CopyPayload(packed.Op, packed.Descriptor)
			if err != nil {
				return nil, err
			}
			inst := ir.Instruction{Op: packed.Op, Payload: payload}
			prepared, err := prepareInstruction(inst, &cold[len(instructions)])
			if err != nil {
				return nil, fmt.Errorf("function %s instruction %d: %w", fn.ID, i, err)
			}
			prepared.bindTypes(&artifact.TypeTable, artifact.Module.Path, prepareType)
			prepared.logicalCost = packed.LogicalCost()
			if p, ok := payload.(ir.ExtensionPayload); ok {
				prepared.extension = &plans[p.Index]
			}
			prepared.operands = &operands[packed.Operands]
			if prepared.operands != nil {
				for index, input := range prepared.operands.Inputs {
					if index >= len(prepared.inputKinds) {
						break
					}
					var typ types.TypeRef
					switch input.Kind {
					case ir.OperandConstant:
						typ = artifact.Constants[input.Index].Type
					case ir.OperandLocal:
						typ = fn.Locals[input.Index].Type
					default:
						typ = fn.Code.Types[input.Index]
					}
					prepared.inputKinds[index], _ = types.View(&artifact.TypeTable, typ).Primitive()
					if index == 0 {
						inputType := prepareType(typ)
						prepared.inputShape = inputType.ShapeKind()
						if prepared.inputShape == types.Map && (prepared.op == preparedLoadIndex || prepared.op == preparedLoadIndexOK) {
							plan := mapPlans[typ]
							if plan == nil {
								key, value, _ := inputType.MapInfo()
								keyLayout, valueLayout := prepareTypeLayout(key), prepareTypeLayout(value)
								valueOffset := alignManagedOffset(managedMapMetadata + keyLayout.Stride)
								plan = &preparedMapLayout{
									keyType: key, valueType: value, keyLayout: keyLayout, valueLayout: valueLayout,
									keyIdentity: (*moduleInstance)(nil).runtimeTypeIdentity(key),
									entryStride: alignManagedOffset(valueOffset + valueLayout.Stride), valueOffset: valueOffset,
								}
								mapPlans[typ] = plan
							}
							prepared.mapLayout = plan
						}
						length, _, _ := types.View(&artifact.TypeTable, typ).Array()
						prepared.arrayLength = uint64(length)
						if prepared.op == preparedLoadField || prepared.op == preparedGetPath {
							layout := prepareTypeLayout(prepareType(typ))
							if prepared.op == preparedLoadField && layout.StructPlan != nil {
								fields, _ := types.View(&artifact.TypeTable, typ).StructFields()
								for fieldIndex, field := range fields {
									if field.Name == prepared.field.Field && fieldIndex < len(layout.StructPlan.fields) {
										member := &layout.StructPlan.fields[fieldIndex]
										prepared.fieldOffset = member.offset
										prepared.fieldLayout = &member.layout
										break
									}
								}
							} else if prepared.op == preparedGetPath {
								for stepIndex, step := range prepared.path {
									if step.indirect || layout.StructPlan == nil || step.index >= len(layout.StructPlan.fields) {
										break
									}
									member := &layout.StructPlan.fields[step.index]
									prepared.fieldOffset += member.offset
									layout = member.layout
									if stepIndex == len(prepared.path)-1 {
										prepared.fieldLayout = &member.layout
									}
								}
							}
						}
					}
					if index == 0 && prepared.op == preparedBinary {
						prepared.runtimeType = prepareType(typ)
					}
				}
			}
			if len(prepared.operands.Outputs) > 0 {
				dst := prepared.operands.Outputs[0]
				if dst&ir.LocalOutput != 0 {
					prepared.outputKind = localLayouts[dst&^ir.LocalOutput].Primitive
				} else {
					prepared.outputKind = temporaryLayouts[dst].Primitive
				}
			}
			if prepared.op == preparedMakeStruct || prepared.op == preparedMakeSequence {
				prepared.construction, err = prepareConstruction(&prepared, prepareTypeLayout)
				if err != nil {
					return nil, fmt.Errorf("function %s instruction %d: %w", fn.ID, i, err)
				}
			}
			if prepared.local != nil {
				prepared.localIndex = localIndexes[prepared.local.Local]
			}
			if prepared.jump != nil {
				prepared.jumpPC = int(prepared.jump.Target)
			}
			if prepared.preparedInstructionAux != nil {
				if prepared.op == preparedSwitchValue {
					prepared.valueSwitch, err = prepareValueSwitch(payload.(ir.SwitchValuePayload), &artifact, constantIndexes)
					if err != nil {
						return nil, fmt.Errorf("function %s: %w", fn.ID, err)
					}
				}
				if prepared.op == preparedCallInterface {
					prepared.interfaceCallIndex = interfaceCallSites
					interfaceCallSites++
				}
				if prepared.upvalue != nil {
					prepared.upvalueIndex = upvalueIndexes[prepared.upvalue.Upvalue]
				}
				if prepared.global != nil {
					prepared.globalIndex = globalIndexes[prepared.global.Global]
				}
				if payload := prepared.typeDispatch; payload != nil {
					dispatch := &preparedTypeSwitch{subject: localIndexes[payload.Subject], fallback: int(payload.DefaultTarget), fallbackLocal: -1}
					if payload.DefaultLocal != "" {
						dispatch.fallbackLocal = localIndexes[payload.DefaultLocal]
					}
					for _, match := range payload.Cases {
						entry := preparedTypeCase{typ: prepareType(match.Type), target: int(match.Target), binding: -1, original: match.Original}
						if match.Binding != "" {
							entry.binding = localIndexes[match.Binding]
						}
						if dispatch.concreteEnd == len(dispatch.cases) {
							if key, ok := typeDispatchIdentityOf(entry.typ); ok {
								if dispatch.concrete == nil {
									dispatch.concrete = make(map[typeDispatchIdentity]int)
								}
								if _, exists := dispatch.concrete[key]; !exists {
									dispatch.concrete[key] = len(dispatch.cases)
								}
								dispatch.concreteEnd++
							}
						}
						dispatch.cases = append(dispatch.cases, entry)
					}
					prepared.dispatch = dispatch
				}
				if prepared.closure != nil {
					for _, capture := range prepared.closure.Captures {
						if capture.Kind != "local" {
							continue
						}
						if index, ok := localIndexes[capture.Local]; ok {
							localEscapes[index] = true
						}
					}
				}
			}
			instructions = append(instructions, prepared)
		}
		preparePlaces(instructions, code.ExecutableBlocks(flow), localIndexes, localTypes, localLayouts, temporaryTypes)
		for index := range instructions {
			instruction := &instructions[index]
			if instruction.preparedInstructionAux != nil && instruction.address != nil && instruction.address.Kind == "local" {
				root := localIndexes[instruction.address.Local]
				instruction.addressPlan, err = prepareAddressPath(root, localTypes[root], localLayouts[root], instruction.address.Path, localIndexes)
				if err != nil {
					return nil, fmt.Errorf("function %s address: %w", fn.ID, err)
				}
			}
			if instruction.preparedInstructionAux != nil && instruction.address != nil && instruction.address.Kind == "local" && instruction.place == nil {
				localEscapes[localIndexes[instruction.address.Local]] = true
			}
		}
		loaded := &loadedFunction{
			Decl:             fn,
			Instructions:     instructions,
			LocalIndexes:     localIndexes,
			UpvalueIndexes:   upvalueIndexes,
			ResultTypes:      resultTypes,
			ResultLayouts:    resultLayouts,
			LocalTypes:       localTypes,
			LocalLayouts:     localLayouts,
			LocalVariadic:    localVariadic,
			LocalEscapes:     localEscapes,
			TemporaryTypes:   temporaryTypes,
			TemporaryLayouts: temporaryLayouts,
		}
		for index := range loaded.Instructions {
			instruction := &loaded.Instructions[index]
			instruction.scalarReleases = true
			for _, releases := range [][]uint32{instruction.operands.ReleaseBefore, instruction.operands.Release} {
				for _, slot := range releases {
					kind := temporaryLayouts[slot].Primitive
					if kind != types.PrimitiveBool && (kind < types.PrimitiveInt || kind > types.PrimitiveFloat64) {
						instruction.scalarReleases = false
					}
				}
			}
			instruction.private = instruction.classifyPrivate(localTypes, localEscapes)
			if instruction.private {
				instruction.effects &^= ir.EffectAllocate
				if instruction.op != preparedLoadIndex && instruction.op != preparedStringDecodeRune &&
					instruction.op != preparedTypeAssert &&
					instruction.operator != operatorDiv && instruction.operator != operatorMod && instruction.operator != operatorShiftLeft && instruction.operator != operatorShiftRight {
					instruction.effects &^= ir.EffectTrap
				}
			}
			for inputIndex, operand := range instruction.operands.Inputs {
				if inputIndex >= len(instruction.scalarInputs) {
					break
				}
				kind := instruction.inputKinds[inputIndex]
				if kind != types.PrimitiveBool && (kind < types.PrimitiveInt || kind > types.PrimitiveFloat64) {
					continue
				}
				position := &instruction.scalarInputs[inputIndex]
				switch operand.Kind {
				case ir.OperandLocal:
					if !localEscapes[operand.Index] {
						position.register = int32(operand.Index)
					}
				case ir.OperandSlot:
					position.register = int32(len(localTypes)) + int32(operand.Index)
				case ir.OperandConstant:
					constant := artifact.Constants[operand.Index]
					value, numeric, err := decodeNumericConstant(prepareType(constant.Type), constant.Value)
					if err != nil {
						return nil, fmt.Errorf("constant %s: %w", constant.ID, err)
					}
					if numeric {
						position.bits, position.register = value.scalar, -1
					} else if kind == types.PrimitiveBool {
						position.register = -1
						if bytes.Equal(bytes.TrimSpace(constant.Value), []byte("true")) {
							position.bits = 1
						}
					}
				}
			}
			if len(instruction.operands.Outputs) != 0 {
				output := instruction.operands.Outputs[0]
				kind := instruction.outputKind
				if kind == types.PrimitiveBool || kind >= types.PrimitiveInt && kind <= types.PrimitiveFloat64 {
					if output&ir.LocalOutput == 0 {
						instruction.scalarOutput = int32(len(localTypes)) + int32(output)
					} else if !localEscapes[output&^ir.LocalOutput] {
						instruction.scalarOutput = int32(output &^ ir.LocalOutput)
					}
				}
			}
			if instruction.op == preparedLoadIndex && instruction.arrayLength != 0 && len(instruction.operands.Inputs) == 2 {
				index := instruction.scalarInputs[1]
				instruction.indexInRange = index.register == -1 && index.bits < instruction.arrayLength
			}
			if instruction.private && instruction.op == preparedLoadLocal && instruction.scalarOutput >= 0 {
				instruction.scalarInputs[0].register = int32(instruction.localIndex)
			}
			if instruction.private && instruction.op == preparedStoreLocal && directFrameLocal(localTypes[instruction.localIndex]) {
				instruction.scalarOutput = int32(instruction.localIndex)
				instruction.outputKind = localLayouts[instruction.localIndex].Primitive
			}
			instruction.prepareKernel()
			if instruction.op == preparedCallValue || instruction.op == preparedCallInterface {
				instruction.arguments = make([]preparedArgument, len(instruction.operands.Inputs))
				for i, input := range instruction.operands.Inputs {
					var typ vmType
					switch input.Kind {
					case ir.OperandLocal:
						typ = localTypes[input.Index]
					case ir.OperandSlot:
						typ = temporaryTypes[input.Index]
					case ir.OperandConstant:
						typ = prepareType(artifact.Constants[input.Index].Type)
					}
					instruction.arguments[i] = preparedArgument{typ: typ, primitive: typ.Underlying().ref().Primitive, copy: input.Kind != ir.OperandConstant}
				}
			}
		}
		loaded.FrameValueBytes = preparedFrameLogicalBytes(nil, loaded, 0)
		if err := prepareFrameStorage(loaded, nil); err != nil {
			return nil, fmt.Errorf("function %s storage: %w", fn.ID, err)
		}
		loaded.prepareOperations()
		storageCells := make([]bool, len(localTypes))
		for index := range localTypes {
			if directFrameLocal(localTypes[index]) {
				continue
			}
			storageCells[index] = localLayouts[index].Stride == 0 || !inlineFrameLayout(localLayouts[index])
		}
		references, err := code.PrepareReferences(localReferences, runtimeTypeReferenceMask(fn.Code.Types, &artifact.TypeTable), storageCells, flow)
		if err != nil {
			return nil, fmt.Errorf("function %s reference plan: %w", fn.ID, err)
		}
		loaded.ReferenceCells = references.Cells
		loaded.ReferenceMaps = make([][]uint64, len(instructions)+1)
		// The end PC retains named results while completion and defers run.
		for pc := range loaded.ReferenceMaps {
			loaded.ReferenceMaps[pc] = references.Maps[references.AtPC[pc]]
		}
		functions[fn.ID] = loaded
		functionIndexes[fn.ID] = len(functionOrder)
		functionOrder = append(functionOrder, loaded)
	}
	namedTypes := artifact.TypeTable.DeclaredNamed(artifact.Module.Path)
	typeIndex := make(map[string]types.TypeNode, len(namedTypes))
	for _, typ := range namedTypes {
		typeIndex[string(typ.Identity.DeclID)] = typ
	}
	for _, typ := range artifact.TypeTable.MaterializedInstances(artifact.Module.Path) {
		typeIndex[string(typ.Identity.DeclID)] = typ
	}
	exports := make(map[string]ir.Export, len(artifact.Exports))
	for _, export := range artifact.Exports {
		exports[export.Name] = export
	}
	loaded := &executable{
		SymbolLayout:       pkg.SymbolLayout(),
		InterfaceCallSites: interfaceCallSites,
		Artifact:           artifact,
		Hash:               hash,
		Types:              typeIndex,
		Functions:          functions, FunctionOrder: functionOrder, FunctionIndexes: functionIndexes,
		Exports:      exports,
		Constants:    constantIndexes,
		Globals:      globalIndexes,
		runtimeTypes: runtimeTypes,
	}
	// Code owns the static type descriptors it can use in future activations.
	// Resolve those keys once here; collection only marks existing registry
	// entries and never rebuilds or formats the executable's type graph.
	seenStorageTypes := make(map[string]bool)
	addStorageType := func(ref types.TypeRef) {
		if !ref.Valid() {
			return
		}
		key := types.FormatWithTable(&loaded.Artifact.TypeTable, ref)
		if !seenStorageTypes[key] {
			seenStorageTypes[key] = true
			loaded.StorageTypeKeys = append(loaded.StorageTypeKeys, key)
		}
	}
	for _, node := range artifact.TypeTable.Nodes {
		addStorageType(types.Ref(node))
	}
	for _, constant := range artifact.Constants {
		addStorageType(constant.Type)
	}
	for _, global := range artifact.Globals {
		addStorageType(global.Type)
	}
	for _, fn := range functionOrder {
		for _, typ := range fn.LocalTypes {
			addStorageType(typ.ref())
		}
		for _, typ := range fn.TemporaryTypes {
			addStorageType(typ.ref())
		}
		for _, typ := range fn.ResultTypes {
			addStorageType(typ.ref())
		}
		for _, upvalue := range fn.Decl.Upvalues {
			addStorageType(upvalue.Type)
		}
		for _, instruction := range fn.Instructions {
			addStorageType(instruction.runtimeType.ref())
		}
	}
	return loaded, nil
}

func (inst *preparedInstruction) bindTypes(table *types.TypeTable, modulePath string, prepared ...func(types.TypeRef) vmType) {
	if inst == nil || table == nil || inst.preparedInstructionAux == nil {
		return
	}
	typeFor := func(ref types.TypeRef) vmType {
		typ := runtimeTypeWithTable(ref, table)
		return typ.withDisplay(types.FormatWithTable(table, ref), typ.isStandalone())
	}
	if len(prepared) != 0 {
		typeFor = prepared[0]
	}
	var ref types.TypeRef
	switch {
	case inst.typeOperand != nil:
		ref = inst.typeOperand.Type
	case inst.minMax != nil:
		ref = inst.minMax.Type
	case inst.makeSequence != nil:
		ref = inst.makeSequence.Type
	case inst.makeMap != nil:
		ref = inst.makeMap.Type
	case inst.makeStruct != nil:
		ref = inst.makeStruct.Type
	case inst.makeSlice != nil:
		ref = inst.makeSlice.Type
	case inst.makeWaitable != nil:
		ref = inst.makeWaitable.Type
	}
	if ref.Valid() {
		inst.runtimeType = typeFor(ref)
		if inst.op == preparedConvert {
			inst.conversion = conversionMetadataFor(inst.runtimeType)
		}
		if signature, ok := table.IsFunction(ref); ok {
			inst.typeVariadic = signature.Variadic
		}
		if inst.runtimeType.ShapeKind() == types.Struct {
			inst.structSchema = standaloneStructSchema(inst.runtimeType)
		}
		if inst.minMax != nil {
			if inst.runtimeType.Primitive(types.PrimitiveString) {
				inst.minMaxKind = minMaxString
			} else if numeric, ok := inst.runtimeType.NumericInfo(); ok {
				switch numeric.Kind {
				case types.NumericSigned:
					inst.minMaxKind = minMaxSigned
				case types.NumericUnsigned:
					inst.minMaxKind = minMaxUnsigned
				case types.NumericFloat:
					inst.minMaxKind = minMaxFloat
				}
			}
		}
	}
	if inst.call != nil {
		inst.callModule = strings.TrimSpace(inst.call.ModulePath)
		if inst.callModule == "" {
			inst.callModule = strings.TrimSpace(modulePath)
		}
	}
	if inst.fieldPath != nil {
		current := inst.fieldPath.Type
		for _, index := range inst.fieldPath.Fields {
			view := types.View(table, current)
			step := preparedField{}
			if view.Shape() == types.Pointer {
				step.indirect = true
				element, _ := view.Elem()
				view = types.View(table, element)
			}
			fields, _ := view.StructFields()
			for i := uint32(0); i < index; i++ {
				if fields[i].Name != "_" && fields[i].Name != "" {
					step.index++
				}
			}
			current = fields[index].Type
			step.typ = typeFor(current)
			inst.path = append(inst.path, step)
		}
	}
}

func (l *loader) validationLimits() ir.ValidationLimits {
	if l == nil {
		return ir.DefaultValidationLimits()
	}
	return l.Limits
}
