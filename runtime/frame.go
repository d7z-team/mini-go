package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type frame struct {
	task               *executionTask
	execution          executionFrame
	allocationBatch    *managedAllocationBatch
	controlBatch       *managedAllocationBatch
	revision           *instanceRevision
	module             *moduleInstance
	function           *loadedFunction
	shape              frameShapeIdentity
	executionContextID int64
	pc                 int
	typeDispatchIndex  int
	typeDispatchValue  vmValue
	typeDispatchActive bool
	localCells         []*slot
	localStorage       []slot
	// Non-addressable locals and temporaries share payloadStorage. Their bytes
	// include reference and dynamic lanes; escaped cells retain managed identities.
	payloadStorage    []byte
	inlineOffsets     []uint32
	inlineLayouts     []preparedValueLayout
	inlineInitialized []bool
	// Large aggregate temporaries retain a managed handle in sparse slotValues.
	tempOffsets     []uint32
	tempLayouts     []preparedValueLayout
	tempTypes       []vmType
	tempInitialized []bool
	tempHeap        []bool
	// Scalar locals use typed lanes owned by the frame. Address-taken locals
	// continue to use stable cells; aggregate locals never enter this bank.
	directTypes        []vmType
	directScalars      []uint64
	directKinds        []vmScalarKind
	registers          []uint64
	tempScalars        []uint64
	upvalueCells       []*slot
	slotValues         []vmValue
	slotOperands       *ir.RegisterFlow
	slotScalarReleases bool
	slotPC             int
	slotInput          int
	slotOutput         int
	popValues          []vmValue
	returnValues       []vmValue
	returnTransfers    []registerTransfer
	defers             []deferredCall
	// Prepared local indexes are the sole iterator owner. Diagnostics project
	// the local name from function metadata instead of maintaining a second
	// string keyed map in every activation.
	mapIteratorSlots   []*mapIterator
	idlePhysicalBytes  int64
	residentBytes      uint64
	residentHeap       *managedHeap
	allocationAdmitted bool
	frameLogicalBytes  int64
	admittedBytes      int64
}

// frameShapeIdentity identifies the immutable prepared slices. The
// backing pointers distinguish revisions and synthetic loaded functions while
// keeping the idle-pool compatibility check constant time.
type frameShapeIdentity struct {
	code             *ir.MicroCode
	localTypes       *vmType
	localLayouts     *preparedValueLayout
	localVariadic    *bool
	localEscapes     *bool
	temporaryTypes   *vmType
	temporaryLayouts *preparedValueLayout
	temporaryCount   int
	localCount       int
	upvalueCount     int
	resultCount      int
}

func preparedFrameShape(function *loadedFunction) frameShapeIdentity {
	shape := frameShapeIdentity{
		code:           function.Decl.Code,
		localCount:     len(function.LocalTypes),
		upvalueCount:   len(function.Decl.Upvalues),
		temporaryCount: len(function.TemporaryTypes),
		resultCount:    len(function.ResultTypes),
	}
	if len(function.LocalTypes) != 0 {
		shape.localTypes = &function.LocalTypes[0]
	}
	if len(function.LocalLayouts) != 0 {
		shape.localLayouts = &function.LocalLayouts[0]
	}
	if len(function.LocalVariadic) != 0 {
		shape.localVariadic = &function.LocalVariadic[0]
	}
	if len(function.LocalEscapes) != 0 {
		shape.localEscapes = &function.LocalEscapes[0]
	}
	if len(function.TemporaryTypes) != 0 {
		shape.temporaryTypes = &function.TemporaryTypes[0]
	}
	if len(function.TemporaryLayouts) != 0 {
		shape.temporaryLayouts = &function.TemporaryLayouts[0]
	}
	return shape
}

type slot struct {
	mu          *sync.Mutex
	typ         vmType
	variadic    bool
	module      *moduleInstance
	value       vmValue
	initialized bool
	managedCell *managedCellStorage
	directOwner *frame
	directIndex int
	inlineOwner *frame
	inlineIndex int
}

const (
	maxIdleFramesPerFunction   = 8
	maxIdleFrameBytesPerModule = 8 << 20
	maxPhysicalFrameCacheBytes = 8 << 20
	maxInlineAggregateBytes    = 128
)

func newSlot(typ vmType, module *moduleInstance, variadic bool) *slot {
	return &slot{mu: new(sync.Mutex), typ: typ, variadic: variadic, module: module}
}

// snapshot does not materialize a zero value, so tracing never creates roots.
func (s *slot) snapshot() (vmValue, bool) {
	if s == nil {
		return vmValue{}, false
	}
	if owner := s.inlineOwner; owner != nil && s.inlineIndex >= 0 && s.inlineIndex < len(owner.inlineInitialized) {
		if !owner.inlineInitialized[s.inlineIndex] {
			return vmValue{}, false
		}
		value := owner.readInlineLocal(s.inlineIndex)
		if shape := owner.inlineLayouts[s.inlineIndex].Shape; shape != types.Any && shape != types.Interface {
			value.inlineOwner, value.inlineIndex = owner, s.inlineIndex
		}
		return value, true
	}
	if s.managedCell != nil {
		value, err := s.managedCell.read()
		if err != nil {
			return vmValue{}, false
		}
		return value, true
	}
	if owner := s.directOwner; owner != nil && s.directIndex >= 0 && s.directIndex < len(owner.directTypes) {
		value := vmValue{
			Type: owner.directTypes[s.directIndex], Data: vmScalarData,
			scalar: owner.directScalars[s.directIndex], scalarKind: owner.directKinds[s.directIndex],
		}
		if value.Type.Primitive(types.PrimitiveBool) {
			value.Data = value.scalar != 0
		}
		return value, true
	}
	if s.mu == nil {
		return s.value, s.initialized
	}
	s.mu.Lock()
	value, initialized := s.value, s.initialized
	s.mu.Unlock()
	return value, initialized
}

func (s *slot) publish(value vmValue) {
	if owner := s.inlineOwner; owner != nil && s.inlineIndex >= 0 && s.inlineIndex < len(owner.inlineInitialized) {
		if err := owner.writeInlineLocal(s.inlineIndex, value); err != nil {
			owner.recordStorageFailure(fmt.Errorf("publish inline local: %w", err))
		}
		return
	}
	module := s.module
	if module == nil && s.directOwner != nil {
		module = s.directOwner.module
	}
	if s.managedCell != nil {
		if err := s.managedCell.write(value); err != nil {
			module.vm.recordAllocationFailure(fmt.Errorf("publish managed cell: %w", err))
			return
		}
		// The managed page is the cell's canonical storage. Do not retain a
		// second guest value in slot.value after publication.
		s.value = vmValue{}
		s.initialized = false
		return
	}
	if owner := s.directOwner; owner != nil && s.directIndex >= 0 && s.directIndex < len(owner.directTypes) {
		owner.directScalars[s.directIndex] = value.scalar
		return
	}
	if module != nil {
		value = module.adoptValue(value)
	}
	if s.mu == nil {
		s.value, s.initialized = value, true
		return
	}
	s.mu.Lock()
	s.value, s.initialized = value, true
	s.mu.Unlock()
}

func (s *slot) load() vmValue {
	if s == nil {
		return vmValue{}
	}
	if value, initialized := s.snapshot(); initialized {
		return value
	}
	zero := vmValue{Type: s.typ}
	shape := types.Invalid
	if s.inlineOwner != nil && s.inlineIndex >= 0 && s.inlineIndex < len(s.inlineOwner.inlineLayouts) {
		shape = s.inlineOwner.inlineLayouts[s.inlineIndex].Shape
	}
	if shape == types.Invalid && s.managedCell != nil {
		shape = s.managedCell.layout.Shape
	}
	if shape == types.Invalid {
		shape = s.typ.ShapeKind()
	}
	if s.inlineOwner == nil && s.managedCell == nil || shape != types.Array && shape != types.Struct {
		zero = s.module.zeroValue(s.typ)
	}
	if s.inlineOwner != nil {
		s.publish(zero)
		return s.inlineOwner.readInlineLocal(s.inlineIndex)
	}
	if s.managedCell != nil {
		if err := s.managedCell.write(zero); err != nil {
			s.module.vm.recordAllocationFailure(fmt.Errorf("initialize managed cell: %w", err))
			return vmValue{}
		}
		return zero
	}
	if s.mu == nil {
		s.value, s.initialized = zero, true
		return zero
	}
	s.mu.Lock()
	if !s.initialized {
		s.value, s.initialized = zero, true
	}
	value := s.value
	s.mu.Unlock()
	return value
}

// refreshInlineViewBatch updates the allocation lease carried by a cached
// frame view. A frame can be resumed under a different task batch after a
// cooperative yield; the bytes and view identity remain stable, but writes
// through the view must use the current lease.
func refreshInlineViewBatch(value vmValue, batch *managedAllocationBatch) vmValue {
	switch data := value.Data.(type) {
	case *vmArray:
		if data != nil && data.inlineRaw != nil {
			data.inlineBatch = batch
		}
	case *vmStruct:
		if data != nil && data.inlineRaw != nil {
			data.inlineBatch = batch
		}
	case *vmSlice:
		if data != nil && data.inlineRaw != nil {
			data.inlineBatch = batch
		}
	}
	return value
}

func isInlineView(value vmValue) bool {
	switch data := value.Data.(type) {
	case *vmArray:
		return data != nil && data.inlineRaw != nil
	case *vmStruct:
		return data != nil && data.inlineRaw != nil
	case *vmSlice:
		return data != nil && data.inlineRaw != nil
	default:
		return false
	}
}

func (s *slot) store(value vmValue) error {
	if s == nil {
		return errors.New("nil slot")
	}
	if s.typ.ref().Kind == types.Any {
		normalized, err := s.module.coerceAssignableRuntimeValue(value, s.typ, false)
		if err != nil {
			return err
		}
		if s.inlineOwner != nil || s.managedCell != nil {
			s.publish(normalized)
		} else {
			s.publish(s.module.cloneValueForStore(normalized))
		}
		return nil
	}
	if s.typ.Equal(value.Type) {
		value.Type = s.typ
		switch s.typ.ref().Kind {
		case types.Void, types.Primitive, types.Map, types.Pointer, types.Waitable, types.Function:
			s.publish(value)
			return nil
		}
		// Prepared inline and managed destinations already own the value
		// representation. Exact aggregate arguments can be published directly;
		// coercion would only materialize a temporary that the destination
		// immediately encodes again. Escaped plain slots still take the clone
		// path below to preserve ordinary value assignment semantics.
		if s.inlineOwner != nil || s.managedCell != nil {
			s.publish(value)
			return nil
		}
	}
	normalized, err := s.module.coerceAssignableRuntimeValue(value, s.typ, s.variadic)
	if err != nil {
		return err
	}
	if s.inlineOwner != nil || s.managedCell != nil {
		s.publish(normalized)
		return nil
	}
	prepared := s.module.cloneValueForStore(normalized)
	current, _ := s.snapshot()
	s.publish(s.module.assignPreparedValue(current, prepared))
	return nil
}

type frameArgumentSource struct {
	caller      *frame
	operands    []ir.Operand
	transfers   []preparedArgument
	receiver    vmValue
	hasReceiver bool
	validated   bool
}

func newFrame(module *moduleInstance, function *loadedFunction, args []vmValue, captured []*slot, executionContextID int64, batches ...*managedAllocationBatch) (*frame, bool, error) {
	return newFrameWithArgumentSource(module, function, args, nil, captured, executionContextID, batches...)
}

func newFrameWithArgumentSource(module *moduleInstance, function *loadedFunction, args []vmValue, source *frameArgumentSource, captured []*slot, executionContextID int64, batches ...*managedAllocationBatch) (*frame, bool, error) {
	var callFrame *frame
	allocated := true
	shape := function.Storage.shape
	if source != nil && source.caller.task != nil {
		task := source.caller.task
		for i := len(task.frameCache) - 1; i >= 0; i-- {
			candidate := task.frameCache[i]
			if candidate.module != module || candidate.shape != shape {
				continue
			}
			callFrame = candidate
			copy(task.frameCache[i:], task.frameCache[i+1:])
			task.frameCache[len(task.frameCache)-1] = nil
			task.frameCache = task.frameCache[:len(task.frameCache)-1]
			task.frameCacheBytes -= candidate.residentBytes
			allocated = false
			break
		}
	}
	if callFrame == nil {
		module.framePoolMu.Lock()
		pool := module.framePools[function.Decl.ID]
		for last := len(pool) - 1; last >= 0; last-- {
			candidate := pool[last]
			pool[last] = nil
			pool = pool[:last]
			module.framePoolBytes -= candidate.logicalBytes()
			module.framePoolPhysicalBytes -= candidate.idlePhysicalBytes
			if module.vm != nil {
				module.vm.idleFrameBytes.Add(-candidate.idlePhysicalBytes)
			}
			candidate.idlePhysicalBytes = 0
			if candidate.module == module && candidate.revision == module.revision && candidate.shape == shape {
				callFrame = candidate
				module.framePoolBytes = max(0, module.framePoolBytes)
				module.framePoolPhysicalBytes = max(0, module.framePoolPhysicalBytes)
				allocated = false
				break
			}
			candidate.discardStorage()
		}
		if cap(pool) != 0 {
			module.framePools[function.Decl.ID] = pool
		}
		module.framePoolMu.Unlock()
	}
	if callFrame == nil {
		callFrame = &frame{module: module}
		locals, upvalues, temporaries := len(function.Decl.Locals), len(function.Decl.Upvalues), len(function.Decl.Code.Types)
		popped := function.Storage.maxInputs
		physical := uint64(unsafe.Sizeof(frame{})) +
			uint64(locals)*uint64(unsafe.Sizeof(slot{})+unsafe.Sizeof((*slot)(nil))+unsafe.Sizeof(uint64(0))+unsafe.Sizeof(false)) +
			uint64(locals)*uint64(unsafe.Sizeof((*mapIterator)(nil))) +
			uint64(temporaries)*uint64(unsafe.Sizeof(uint64(0))+unsafe.Sizeof(false)) +
			uint64(len(function.Storage.valueSlots))*uint64(unsafe.Sizeof(vmValue{})) +
			uint64(upvalues)*uint64(unsafe.Sizeof((*slot)(nil))) +
			uint64(popped+len(function.ResultTypes))*uint64(unsafe.Sizeof(vmValue{})) +
			uint64(len(function.ResultTypes))*uint64(unsafe.Sizeof(registerTransfer{}))
		if err := callFrame.growResident(physical); err != nil {
			return nil, true, err
		}
		callFrame.localStorage = make([]slot, locals)
		callFrame.localCells = make([]*slot, locals)
		callFrame.registers = make([]uint64, locals+temporaries)
		callFrame.directScalars, callFrame.tempScalars = callFrame.registers[:locals], callFrame.registers[locals:]
		callFrame.directTypes = function.LocalTypes
		callFrame.directKinds = function.Storage.scalarKinds[:locals]
		callFrame.inlineOffsets = function.Storage.localOffsets
		callFrame.inlineLayouts = function.Storage.localLayouts
		callFrame.inlineInitialized = make([]bool, locals)
		callFrame.tempOffsets = function.Storage.tempOffsets
		callFrame.tempLayouts = function.Storage.tempLayouts
		callFrame.tempTypes = function.Storage.tempTypes
		callFrame.tempInitialized = make([]bool, temporaries)
		callFrame.tempHeap = function.Storage.tempHeap
		for i := range callFrame.localStorage {
			callFrame.localStorage[i] = slot{typ: function.LocalTypes[i], module: module, variadic: function.LocalVariadic[i]}
			if i >= len(function.LocalEscapes) || !function.LocalEscapes[i] {
				if function.Storage.scalarSlots[i] {
					callFrame.localStorage[i].directOwner, callFrame.localStorage[i].directIndex = callFrame, i
				} else if callFrame.inlineLayouts[i].Stride != 0 {
					callFrame.localStorage[i].inlineOwner, callFrame.localStorage[i].inlineIndex = callFrame, i
				}
			}
			callFrame.localCells[i] = &callFrame.localStorage[i]
		}
		callFrame.upvalueCells = make([]*slot, upvalues)
		callFrame.mapIteratorSlots = make([]*mapIterator, locals)
		callFrame.slotValues = make([]vmValue, len(function.Storage.valueSlots))
		callFrame.popValues = make([]vmValue, 0, popped)
		callFrame.returnValues = make([]vmValue, 0, len(function.ResultTypes))
		callFrame.returnTransfers = make([]registerTransfer, len(function.ResultTypes))
	}
	callFrame.revision = module.revision
	if source != nil {
		callFrame.task = source.caller.task
	}
	callFrame.module = module
	callFrame.function = function
	callFrame.shape = shape
	if len(batches) != 0 {
		callFrame.allocationBatch = batches[0]
	}
	callFrame.frameLogicalBytes = preparedFrameLogicalBytes(module, function, len(captured))
	callFrame.executionContextID = executionContextID
	callFrame.pc = 0
	callFrame.slotPC, callFrame.slotOperands = -1, nil
	callFrame.slotInput, callFrame.slotOutput = 0, 0
	callFrame.typeDispatchIndex = 0
	callFrame.typeDispatchValue, callFrame.typeDispatchActive = vmValue{}, false
	// A pool belongs to one function and revision. Its prepared offsets and
	// layouts remain valid; recycle already cleared all invocation payload.
	if allocated && function.Storage.payloadBytes != 0 {
		if err := callFrame.growResident(uint64(function.Storage.payloadBytes)); err != nil {
			callFrame.discardStorage()
			return nil, true, err
		}
		callFrame.payloadStorage = make([]byte, function.Storage.payloadBytes)
	}
	callFrame.defers = callFrame.defers[:0]
	argumentCount := len(args)
	if source != nil {
		argumentCount = len(source.operands)
	}
	for i, local := range function.Decl.Locals {
		cell := &callFrame.localStorage[i]
		if i < len(function.LocalEscapes) && function.LocalEscapes[i] {
			cell = newSlot(function.LocalTypes[i], module, function.LocalVariadic[i])
		} else if cell.directOwner == nil && cell.inlineOwner == nil && module != nil && module.vm != nil {
			if _, err := cell.ensureManagedCell(); err != nil {
				callFrame.recycle()
				return nil, allocated, fmt.Errorf("local %s storage: %w", local.ID, err)
			}
		}
		callFrame.localCells[i] = cell
		if i < argumentCount {
			if source != nil && i == 0 && source.hasReceiver && cell.directOwner == callFrame &&
				(source.receiver.scalarKind != 0 || function.LocalLayouts[i].Primitive == types.PrimitiveBool) {
				callFrame.directScalars[i] = normalizeRegisterBits(source.receiver.scalar, function.LocalLayouts[i].Primitive)
				continue
			}
			if source != nil && i < len(source.transfers) && !(i == 0 && source.hasReceiver) {
				transfer := source.transfers[i]
				if transfer.primitive != 0 && cell.directOwner == callFrame && function.LocalLayouts[i].Primitive == transfer.primitive {
					if bits, ready := source.caller.scalarOperand(source.operands[i], transfer.primitive); ready {
						callFrame.directScalars[i] = normalizeRegisterBits(bits, transfer.primitive)
						continue
					}
				}
				if transfer.copy && cell.inlineOwner == callFrame && (!transfer.typ.Valid() || transfer.typ.Equal(cell.typ)) {
					_, raw, ready := source.caller.operandStorage(source.operands[i])
					if ready {
						offset := callFrame.inlineOffsets[i]
						copy(callFrame.payloadStorage[offset:offset+callFrame.inlineLayouts[i].Stride], raw)
						callFrame.markInlineLocalWritten(i)
						continue
					}
				}
			}
			var value vmValue
			if source != nil {
				var err error
				if i == 0 && source.hasReceiver {
					value = source.receiver
				} else {
					value, err = source.caller.readOperand(source.operands[i])
				}
				if err != nil {
					callFrame.recycle()
					return nil, allocated, fmt.Errorf("argument %s: %w", local.ID, err)
				}
			} else {
				value = args[i]
			}
			if err := cell.store(value); err != nil {
				callFrame.recycle()
				return nil, allocated, fmt.Errorf("argument %s: %w", local.ID, err)
			}
		}
	}
	for i, upvalue := range function.Decl.Upvalues {
		capturedSlot := (*slot)(nil)
		if i < len(captured) {
			capturedSlot = captured[i]
		}
		if capturedSlot == nil {
			callFrame.recycle()
			return nil, allocated, fmt.Errorf("missing upvalue %q", upvalue.ID)
		}
		callFrame.upvalueCells[i] = capturedSlot
	}
	return callFrame, allocated, nil
}

func (f *frame) recycle() {
	if f == nil || f.module == nil {
		return
	}
	module := f.module
	if f.execution.pinnedRevision != nil {
		f.execution.pinnedRevision.release()
	}
	if f.allocationAdmitted && f.admittedBytes > 0 && module.vm != nil {
		if batch := f.controlBatch; batch != nil && !batch.finished {
			batch.controlCommitted -= uint64(f.admittedBytes)
		} else {
			module.vm.releaseAllocationBytes(f.admittedBytes)
		}
	}
	f.controlBatch = nil
	f.allocationAdmitted = false
	f.admittedBytes = 0
	f.execution = executionFrame{}
	for i := range f.localCells {
		f.localStorage[i].value = vmValue{}
		f.localStorage[i].initialized = false
		f.localStorage[i].managedCell = nil
		// Bank locations belong to this function's reusable frame shape.
		// Only activation data and escaped identities are released here.
		f.localCells[i] = &f.localStorage[i]
	}
	clear(f.registers)
	clear(f.payloadStorage)
	clear(f.inlineInitialized)
	clear(f.tempInitialized)
	for i := range f.upvalueCells {
		f.upvalueCells[i] = nil
	}
	// Every operand/defer truncation clears the released range. Only the live
	// high-water marks remain to clear here, irrespective of retained capacity.
	clear(f.slotValues)
	f.slotOperands = nil
	clear(f.popValues)
	clear(f.returnValues)
	clear(f.returnTransfers)
	for index := range f.defers {
		module.vm.releaseAllocationBytes(f.defers[index].admittedBytes)
	}
	clear(f.defers)
	for _, iterator := range f.mapIteratorSlots {
		if iterator != nil {
			iterator.release(module.vm)
		}
	}
	clear(f.mapIteratorSlots)
	f.typeDispatchValue, f.typeDispatchActive = vmValue{}, false
	f.popValues = f.popValues[:0]
	f.returnValues = f.returnValues[:0]
	f.defers = f.defers[:0]
	task := f.task
	f.task = nil
	if task != nil && len(task.frameCache) < maxIdleFramesPerFunction && f.residentBytes <= (1<<20)-task.frameCacheBytes {
		for _, active := range task.frames {
			if active.frame != nil && active.frame != f && active.frame.revision == f.revision {
				task.frameCache = append(task.frameCache, f)
				task.frameCacheBytes += f.residentBytes
				return
			}
		}
	}
	f.releaseToModulePool()
}

func (f *frame) releaseToModulePool() {
	module := f.module
	functionID := f.function.Decl.ID
	module.framePoolMu.Lock()
	defer module.framePoolMu.Unlock()
	if module.framePools == nil {
		module.framePools = make(map[string][]*frame)
	}
	pool := module.framePools[functionID]
	logicalBytes := f.logicalBytes()
	if len(pool) < maxIdleFramesPerFunction && module.framePoolBytes <= maxIdleFrameBytesPerModule-logicalBytes {
		if len(pool) == cap(pool) {
			capacity := min(maxIdleFramesPerFunction, max(1, cap(pool)*2))
			bytes := uint64(capacity-cap(pool)) * uint64(unsafe.Sizeof((*frame)(nil)))
			if module.vm != nil && module.vm.heap != nil {
				heap := module.vm.heap
				heap.mu.Lock()
				admitted := !heap.closed && heap.admitResident(bytes)
				heap.mu.Unlock()
				if !admitted {
					f.discardStorage()
					return
				}
				module.framePoolResidentBytes += bytes
			}
			grown := make([]*frame, len(pool), capacity)
			copy(grown, pool)
			pool = grown
			module.framePools[functionID] = pool
		}
		physicalBytes := int64(f.residentBytes)
		retainPhysical := physicalBytes <= maxPhysicalFrameCacheBytes-module.framePoolPhysicalBytes
		if module.vm != nil {
			retainPhysical = false
			if module.revision == module.vm.revision.Load() {
				for {
					retained := module.vm.idleFrameBytes.Load()
					if physicalBytes > maxPhysicalFrameCacheBytes-retained {
						break
					}
					if module.vm.idleFrameBytes.CompareAndSwap(retained, retained+physicalBytes) {
						retainPhysical = true
						break
					}
				}
			}
		}
		if retainPhysical {
			f.idlePhysicalBytes = physicalBytes
			module.framePoolPhysicalBytes += physicalBytes
			module.framePools[functionID] = append(pool, f)
			module.framePoolBytes += logicalBytes
			return
		}
	}
	f.discardStorage()
}

// growResident admits actual frame backing before the corresponding host
// allocation. Cached frames remain charged until their buffers are discarded.
func (f *frame) growResident(bytes uint64) error {
	if f.module != nil && f.module.vm != nil && f.module.vm.heap != nil {
		heap := f.module.vm.heap
		admission := bytes
		if f.residentHeap == nil {
			admission += f.residentBytes
		}
		heap.mu.Lock()
		admitted := !heap.closed && heap.admitResident(admission)
		heap.mu.Unlock()
		if !admitted {
			return errManagedLimit
		}
		f.residentHeap = heap
	}
	f.residentBytes += bytes
	return nil
}

func (f *frame) discardStorage() {
	if heap := f.residentHeap; heap != nil {
		heap.mu.Lock()
		if !heap.closed {
			heap.counters.residentPageBytes -= f.residentBytes
		}
		heap.mu.Unlock()
	}
	*f = frame{}
}

func directFrameLocal(typ vmType) bool {
	if typ.Primitive(types.PrimitiveBool) {
		return true
	}
	info, numeric := typ.NumericInfo()
	return numeric && info.Kind != types.NumericComplex
}

func inlineFrameLayout(layout preparedValueLayout) bool {
	return layout.Stride != 0 && layout.Logical <= maxInlineAggregateBytes
}

func (f *frame) inlineLayout(index int) (preparedValueLayout, []byte, bool) {
	if f == nil || index < 0 || index >= len(f.inlineLayouts) || f.inlineLayouts[index].Stride == 0 {
		return preparedValueLayout{}, nil, false
	}
	offset := f.inlineOffsets[index]
	end := uint64(offset) + uint64(f.inlineLayouts[index].Stride)
	if end > uint64(len(f.payloadStorage)) {
		return preparedValueLayout{}, nil, false
	}
	return f.inlineLayouts[index], f.payloadStorage[offset:end], true
}

func (f *frame) readInlineLocal(index int) vmValue {
	layout, raw, ok := f.inlineLayout(index)
	if !ok {
		return vmValue{Type: f.localStorage[index].typ}
	}
	cached := f.localStorage[index].value
	if (layout.Shape == types.Any || layout.Shape == types.Interface) && cached.Type.Valid() {
		return cached
	}
	if layout.Primitive == types.PrimitiveString && cached.Data != nil {
		return cached
	}
	if isInlineView(cached) {
		cached = refreshInlineViewBatch(cached, f.allocationBatch)
		cached.inlineOwner, cached.inlineIndex, cached.inlineTemp = f, index, false
		f.localStorage[index].value = cached
		return cached
	}
	if layout.Shape == types.Struct || layout.Shape == types.Array {
		return vmValue{Type: f.localStorage[index].typ, inlineOwner: f, inlineIndex: index}
	}
	value := readInlineAggregateOwned(f.module, f.localStorage[index].typ, layout, raw, f.allocationBatch)
	if layout.Shape != types.Any && layout.Shape != types.Interface {
		value.inlineOwner, value.inlineIndex = f, index
	}
	if layout.Primitive == types.PrimitiveString || layout.Shape == types.Any || layout.Shape == types.Interface || isInlineView(value) {
		f.localStorage[index].value = value
	}
	return value
}

func (f *frame) tempLayout(index int) (preparedValueLayout, []byte, bool) {
	if f == nil || index < 0 || index >= len(f.tempLayouts) || f.tempLayouts[index].Stride == 0 {
		return preparedValueLayout{}, nil, false
	}
	if f.tempHeap[index] || f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
		return preparedValueLayout{}, nil, false
	}
	offset := f.tempOffsets[index]
	end := uint64(offset) + uint64(f.tempLayouts[index].Stride)
	if end > uint64(len(f.payloadStorage)) {
		return preparedValueLayout{}, nil, false
	}
	return f.tempLayouts[index], f.payloadStorage[offset:end], true
}

func (f *frame) writeTempValue(index int, value vmValue) error {
	if f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
		f.tempScalars[index] = normalizeRegisterBits(value.scalar, f.tempLayouts[index].Primitive)
		f.tempInitialized[index] = true
		return nil
	}
	if index >= 0 && index < len(f.tempHeap) && f.tempHeap[index] {
		published := f.module.adoptValueWithBatch(value, f.allocationBatch)
		f.setRawSlotValue(index, published)
		f.tempInitialized[index] = true
		return nil
	}
	_, raw, ok := f.tempLayout(index)
	if !ok {
		return fmt.Errorf("temporary %d is not prepared", index)
	}
	if value.scalarKind != 0 || value.Type.Primitive(types.PrimitiveBool) {
		if err := writeScalarBytes(raw, 0, value); err != nil {
			return err
		}
		f.setRawSlotValue(index, vmValue{})
		f.tempInitialized[index] = true
		return nil
	}
	if err := f.writeInlineBytes(raw, f.tempLayouts[index], value); err != nil {
		return err
	}
	f.setRawSlotValue(index, vmValue{})
	f.tempInitialized[index] = true
	return nil
}

func (f *frame) clearSlotValue(index int) {
	if index >= 0 && f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
		f.tempInitialized[index] = false
		return
	}
	if index < 0 {
		return
	}
	if index < len(f.tempInitialized) && f.tempLayouts[index].Stride != 0 {
		f.tempInitialized[index] = false
		f.setRawSlotValue(index, vmValue{})
		if f.tempHeap[index] {
			return
		}
		offset := f.tempOffsets[index]
		end := offset + f.tempLayouts[index].Stride
		if int(end) <= len(f.payloadStorage) {
			clear(f.payloadStorage[offset:end])
		}
		return
	}
	if f.function.Storage == nil && index < len(f.slotValues) || f.function.Storage != nil && index < len(f.tempInitialized) {
		f.setRawSlotValue(index, vmValue{})
	}
}

// readTempValue projects typed storage at the general-value boundary.
func (f *frame) readTempValue(index int) vmValue {
	if f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
		kind := f.function.Storage.scalarKinds[len(f.localCells)+index]
		if kind == 0 {
			return vmValue{Type: f.tempTypes[index], Data: f.tempScalars[index] != 0, scalar: f.tempScalars[index]}
		}
		return vmValue{Type: f.tempTypes[index], Data: vmScalarData, scalar: f.tempScalars[index], scalarKind: kind}
	}
	if index >= 0 && index < len(f.tempHeap) && f.tempHeap[index] {
		if index >= len(f.tempInitialized) || !f.tempInitialized[index] {
			return vmValue{Type: f.tempTypes[index]}
		}
		return f.rawSlotValue(index)
	}
	if index >= 0 && index < len(f.tempInitialized) && f.rawSlotValue(index).inlineOwner != nil {
		return refreshInlineViewBatch(f.rawSlotValue(index), f.allocationBatch)
	}
	layout, raw, ok := f.tempLayout(index)
	if !ok {
		return f.rawSlotValue(index)
	}
	if layout.Shape == types.Struct || layout.Shape == types.Array {
		return vmValue{Type: f.tempTypes[index], inlineOwner: f, inlineIndex: index, inlineTemp: true}
	}
	value := readInlineAggregateOwned(f.module, f.tempTypes[index], layout, raw, f.allocationBatch)
	if layout.Shape != types.Any && layout.Shape != types.Interface {
		value.inlineOwner, value.inlineIndex, value.inlineTemp = f, index, true
	}
	if isInlineView(value) {
		f.setRawSlotValue(index, value)
	}
	return value
}

func (f *frame) slotValue(index int) vmValue {
	if index >= 0 && f.function.Storage != nil && f.function.Storage.scalarSlots[len(f.localCells)+index] {
		return f.readTempValue(index)
	}
	if index >= 0 && index < len(f.tempInitialized) && f.tempLayouts[index].Stride != 0 {
		if f.tempHeap[index] {
			return f.rawSlotValue(index)
		}
		if index < len(f.tempInitialized) && f.rawSlotValue(index).inlineOwner != nil {
			return refreshInlineViewBatch(f.rawSlotValue(index), f.allocationBatch)
		}
		if !f.tempInitialized[index] {
			return vmValue{Type: f.tempTypes[index]}
		}
		return f.readTempValue(index)
	}
	return f.rawSlotValue(index)
}

func (f *frame) storeSlotValue(index int, value vmValue) {
	if index >= 0 && index < len(f.tempLayouts) && f.tempLayouts[index].Stride != 0 {
		if index < len(f.tempHeap) && f.tempHeap[index] {
			if err := f.writeTempValue(index, value); err != nil {
				f.recordStorageFailure(fmt.Errorf("store temporary %d: %w", index, err))
			}
			return
		}
		// A local aggregate loaded into an operand remains a borrow of the
		// addressable local for field/index mutation. Temporary-to-temporary
		// transfers, below, use a byte copy so ordinary value assignment does
		// not create an alias.
		if value.inlineOwner == f && !value.inlineTemp {
			f.setRawSlotValue(index, value)
			f.tempInitialized[index] = false
			return
		}
		if err := f.writeTempValue(index, value); err != nil {
			f.recordStorageFailure(fmt.Errorf("store temporary %d: %w", index, err))
		}
		return
	}
	if value.inlineOwner == nil {
		value = f.module.adoptValueWithBatch(value, f.allocationBatch)
	}
	f.setRawSlotValue(index, value)
}

func (f *frame) writeInlineLocal(index int, value vmValue) error {
	layout, raw, ok := f.inlineLayout(index)
	if !ok {
		return fmt.Errorf("inline local %d is not prepared", index)
	}
	if err := f.writeInlineBytes(raw, layout, value); err != nil {
		return err
	}
	f.markInlineLocalWritten(index)
	return nil
}

func (f *frame) markInlineLocalWritten(index int) {
	f.inlineInitialized[index] = true
	// Aggregate views follow the frame bytes. A decoded Go string owns its
	// bytes and is valid only until the next publication to this local.
	layout := f.inlineLayouts[index]
	if layout.Primitive == types.PrimitiveString || layout.Shape == types.Any || layout.Shape == types.Interface {
		f.localStorage[index].value = vmValue{}
	}
}

func (f *frame) writeInlineBytes(raw []byte, layout preparedValueLayout, value vmValue) error {
	if f.copyInlineValue(raw, layout, value) {
		return nil
	}
	if value.inlineOwner != f {
		return f.module.writeInlineValueWithLayout(raw, 0, value, layout, map[uintptr]guestRef{}, f.allocationBatch)
	}
	var scratch [maxInlineAggregateBytes]byte
	prepared := scratch[:min(len(scratch), len(raw))]
	if len(raw) > len(scratch) {
		prepared = make([]byte, len(raw))
	}
	if err := f.module.writeInlineValueWithLayout(prepared, 0, value, layout, map[uintptr]guestRef{}, f.allocationBatch); err != nil {
		return err
	}
	copy(raw, prepared)
	return nil
}

// copyInlineValue copies a prepared aggregate directly between frame banks.
// The source may belong to this activation or to a callee that is still
// completing. The scheduler recycles that source only after the destination
// has published the result; values retained past that point are converted to
// an owned managed value by the result boundary.
func (f *frame) copyInlineValue(dst []byte, layout preparedValueLayout, value vmValue) bool {
	if f == nil || value.inlineOwner == nil {
		return false
	}
	owner := value.inlineOwner
	var sourceLayout preparedValueLayout
	var source []byte
	var ok bool
	if value.inlineTemp {
		sourceLayout, source, ok = owner.tempLayout(value.inlineIndex)
	} else {
		sourceLayout, source, ok = owner.inlineLayout(value.inlineIndex)
	}
	if !ok || sourceLayout.Fingerprint != layout.Fingerprint || sourceLayout.Stride != layout.Stride || len(source) != len(dst) {
		return false
	}
	// A field or element view may retain the same frame owner/index while its
	// inline bytes begin at an offset inside the parent aggregate. Only the
	// exact frame-bank view can be copied as a whole; otherwise the operation
	// would silently replace a destination with the parent's first bytes.
	if view, ok := inlineValueBytes(value); ok {
		if len(view) != len(source) || len(view) == 0 || unsafe.Pointer(&view[0]) != unsafe.Pointer(&source[0]) {
			return false
		}
	}
	copy(dst, source)
	return true
}

func inlineValueBytes(value vmValue) ([]byte, bool) {
	switch data := value.Data.(type) {
	case *vmArray:
		if data != nil && data.inlineRaw != nil {
			return data.inlineRaw, true
		}
	case *vmStruct:
		if data != nil && data.inlineRaw != nil {
			return data.inlineRaw, true
		}
	case *vmSlice:
		if data != nil && data.inlineRaw != nil {
			return data.inlineRaw, true
		}
	}
	return nil, false
}

func (f *frame) recordStorageFailure(err error) {
	if f.allocationBatch != nil {
		f.allocationBatch.failure = err
	} else {
		f.module.vm.recordAllocationFailure(err)
	}
}

func readInlineAggregateOwned(module *moduleInstance, typ vmType, layout preparedValueLayout, src []byte, batch *managedAllocationBatch) vmValue {
	shape := layout.Shape
	primitive := layout.Primitive
	numericKind, numericBits := layout.NumericKind, layout.NumericBits
	if shape == types.Invalid {
		// Values crossing an API boundary may not carry a prepared descriptor.
		// Keep that slow fallback while all frame-owned layouts use the cached
		// classification above.
		shape = typ.ShapeKind()
		if underlying := typ.Underlying(); underlying.ref().Kind == types.Primitive {
			primitive = underlying.ref().Primitive
		}
		if info, ok := typ.NumericInfo(); ok {
			numericKind, numericBits = info.Kind, uint16(info.Bits)
		}
	}
	if numericKind != types.NumericInvalid {
		return decodeScalarBytesWithInfo(typ, src, types.NumericInfo{
			Primitive: primitive,
			Kind:      numericKind,
			Bits:      int(numericBits),
		}, true)
	}
	if primitive == types.PrimitiveBool {
		return newVMValue(typ, len(src) != 0 && src[0] != 0)
	}
	switch shape {
	case types.Array:
		length, element, ok := typ.ArrayInfo()
		if !ok {
			return vmValue{Type: typ}
		}
		var elementLayout preparedValueLayout
		if layout.ArrayElement != nil {
			elementLayout = *layout.ArrayElement
		} else {
			var err error
			elementLayout, err = module.vm.valueLayouts.layoutFor(element)
			if err != nil {
				return vmValue{Type: typ}
			}
		}
		stride := elementLayout.Stride
		if stride == 0 && length != 0 {
			stride = ir.StorageScalarBytes
		}
		if length*uint64(stride) > uint64(len(src)) {
			return vmValue{Type: typ}
		}
		return vmValue{Type: typ, Data: &vmArray{vmSlice: vmSlice{
			Start: 0, Len: int(length), Cap: int(length), inlineRaw: src,
			inlineType: typ, inlineElemType: element, inlineElem: elementLayout,
			inlineModule: module, inlineBatch: batch,
		}}}
	case types.Struct:
		plan := layout.StructPlan
		if plan == nil {
			var err error
			plan, err = module.vm.valueLayouts.structLayout(typ)
			if err != nil {
				return vmValue{Type: typ}
			}
		}
		if plan == nil {
			return vmValue{Type: typ}
		}
		return vmValue{Type: typ, Data: &vmStruct{
			schema: plan.schema, managedFields: plan.fields, inlineRaw: src, inlineType: typ, inlineLayout: layout,
			inlineModule: module, inlineBatch: batch,
		}}
	case types.Any, types.Interface:
		if module == nil || module.vm == nil {
			return vmValue{Type: typ}
		}
		encoded, err := decodeManagedDynamicWithRegistry(src, typ, module.vm.heap, module.vm.valueLayouts)
		if err != nil || encoded.representation == managedValueEmpty {
			return vmValue{Type: typ}
		}
		if encoded.typePointer == nil {
			return vmValue{Type: typ}
		}
		return vmValue{
			Type: typ, dynamicType: *encoded.typePointer, dynamicKind: encoded.representation, scalar: encoded.lo,
			ref: encoded.ref, offset: uint32(encoded.hi), dynamicHi: encoded.hi,
			module: module, heap: module.vm.heap, owner: module.vm, layouts: module.vm.valueLayouts,
		}
	case types.Primitive:
		if primitive != types.PrimitiveString {
			break
		}
		if len(src) < 24 || module == nil || module.vm == nil {
			return vmValue{Type: typ}
		}
		backing := guestRef{slot: binary.LittleEndian.Uint32(src), generation: binary.LittleEndian.Uint32(src[4:])}
		start := binary.LittleEndian.Uint64(src[8:])
		length := binary.LittleEndian.Uint64(src[16:])
		if !backing.valid() {
			return newVMValue(typ, "")
		}
		if start > uint64(^uint32(0)) || length > uint64(^uint(0)>>1) {
			return vmValue{Type: typ}
		}
		text, err := module.vm.heap.readString(backing, start, length)
		if err != nil {
			return vmValue{Type: typ}
		}
		return newVMValue(typ, text)
	case types.Slice:
		if len(src) < 32 || module == nil || module.vm == nil {
			return vmValue{Type: typ}
		}
		backing := guestRef{slot: binary.LittleEndian.Uint32(src), generation: binary.LittleEndian.Uint32(src[4:])}
		start, length, capacity := binary.LittleEndian.Uint64(src[8:]), binary.LittleEndian.Uint64(src[16:]), binary.LittleEndian.Uint64(src[24:])
		if !backing.valid() {
			return newVMValue(typ, (*vmSlice)(nil))
		}
		if start > uint64(^uint32(0)) || length > uint64(^uint(0)>>1) || capacity > uint64(^uint(0)>>1) {
			return vmValue{Type: typ}
		}
		element, ok := typ.SliceElem()
		if !ok {
			return vmValue{Type: typ}
		}
		var elementLayout preparedValueLayout
		if layout.SliceElement != nil {
			elementLayout = *layout.SliceElement
		} else {
			var err error
			elementLayout, err = module.vm.valueLayouts.layoutFor(element)
			if err != nil {
				return vmValue{Type: typ}
			}
		}
		return newVMValue(typ, &vmSlice{managedHeap: module.vm.heap, managedRef: backing, managedBase: uint32(start), Len: int(length), Cap: int(capacity), managedType: element, managedElem: elementLayout, managedByte: element.Primitive(types.PrimitiveUint8), managedLayouts: module.vm.valueLayouts, managedOwner: module.vm})
	case types.Pointer:
		if len(src) < ir.StoragePointerBytes || module == nil || module.vm == nil {
			return vmValue{Type: typ}
		}
		target := guestRef{slot: binary.LittleEndian.Uint32(src), generation: binary.LittleEndian.Uint32(src[4:])}
		location := binary.LittleEndian.Uint64(src[8:])
		if !target.valid() || location > uint64(^uint32(0)) {
			return vmValue{Type: typ}
		}
		return vmValue{Type: typ, ref: target, offset: uint32(location), heap: module.vm.heap, owner: module.vm, module: module, layouts: module.vm.valueLayouts}
	}
	if shape == types.Map || shape == types.Waitable || shape == types.Function || primitive == types.PrimitiveFunction {
		if len(src) < 8 || module == nil || module.vm == nil {
			return vmValue{Type: typ}
		}
		ref := guestRef{slot: binary.LittleEndian.Uint32(src), generation: binary.LittleEndian.Uint32(src[4:])}
		if !ref.valid() {
			return vmValue{Type: typ}
		}
		return vmValue{Type: typ, ref: ref, heap: module.vm.heap, owner: module.vm, module: module, layouts: module.vm.valueLayouts}
	}
	if len(layout.References) != 0 && len(src) >= 8 {
		child := guestRef{slot: binary.LittleEndian.Uint32(src), generation: binary.LittleEndian.Uint32(src[4:])}
		return vmValue{Type: typ, ref: child, heap: module.vm.heap, owner: module.vm, module: module, layouts: module.vm.valueLayouts}
	}
	return decodeScalarBytes(typ, src)
}

func (f *frame) referenceLive(pc, index int) bool {
	if f == nil {
		return false
	}
	if len(f.function.ReferenceMaps) == 0 {
		return true
	}
	if pc < 0 {
		pc = 0
	}
	if pc >= len(f.function.ReferenceMaps) {
		pc = len(f.function.ReferenceMaps) - 1
	}
	bitmap := f.function.ReferenceMaps[pc]
	word := index / 64
	return word >= 0 && word < len(bitmap) && bitmap[word]&(uint64(1)<<uint(index%64)) != 0
}

func (f *frame) logicalBytes() int64 {
	if f == nil {
		return 0
	}
	if f.frameLogicalBytes != 0 {
		return f.frameLogicalBytes
	}
	return ir.StorageFrameHeaderBytes + int64(cap(f.localStorage)+cap(f.upvalueCells)+cap(f.slotValues)+cap(f.popValues)+cap(f.returnValues)+cap(f.defers))*ir.StorageReferenceBytes
}

func preparedFrameLogicalBytes(module *moduleInstance, function *loadedFunction, upvalues int) int64 {
	if function.FrameValueBytes != 0 {
		return function.FrameValueBytes + int64(upvalues)*ir.StorageReferenceBytes
	}
	total := int64(ir.StorageFrameHeaderBytes)
	addLayout := func(layout preparedValueLayout) {
		if layout.Stride == 0 || layout.Logical > maxInlineAggregateBytes {
			total += ir.StorageReferenceBytes
			return
		}
		total += int64(layout.Logical)
	}
	addType := func(typ vmType) {
		if module == nil || module.vm == nil || module.vm.valueLayouts == nil {
			total += ir.StorageReferenceBytes
			return
		}
		layout, err := module.vm.valueLayouts.layoutFor(typ)
		if err != nil {
			total += ir.StorageReferenceBytes
			return
		}
		addLayout(layout)
	}
	for index, typ := range function.LocalTypes {
		if index < len(function.LocalEscapes) && function.LocalEscapes[index] {
			total += ir.StorageReferenceBytes
		} else if index < len(function.LocalLayouts) {
			addLayout(function.LocalLayouts[index])
		} else {
			addType(typ)
		}
	}
	for index, ref := range function.Decl.Code.Types {
		if index < len(function.TemporaryLayouts) {
			addLayout(function.TemporaryLayouts[index])
		} else if module != nil {
			addType(module.runtimeType(ref))
		} else {
			total += ir.StorageReferenceBytes
		}
	}
	total += int64(upvalues) * ir.StorageReferenceBytes
	for index := range function.ResultTypes {
		if index < len(function.ResultLayouts) {
			addLayout(function.ResultLayouts[index])
		} else {
			addType(function.ResultTypes[index])
		}
	}
	return total
}

func (f *frame) normalizeReturnValues(values []vmValue) ([]vmValue, error) {
	values, err := f.validateReturnValues(values)
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		values[i] = f.module.cloneValueForStore(value)
	}
	return values, nil
}

// validateReturnValues performs the type boundary without detaching a frame
// owned aggregate. The scheduler publishes these values to the caller before
// recycling this frame; only an external result or continuation needs the
// owning clone performed by normalizeReturnValues.
func (f *frame) validateReturnValues(values []vmValue) ([]vmValue, error) {
	if f == nil {
		return nil, errors.New("nil frame")
	}
	if len(values) != len(f.function.ResultTypes) {
		return nil, fmt.Errorf("return value count mismatch: got %d, want %d", len(values), len(f.function.ResultTypes))
	}
	for i, value := range values {
		normalized, err := f.module.coerceAssignableRuntimeValue(value, f.function.ResultTypes[i], false)
		if err != nil {
			return nil, fmt.Errorf("return value %d: %w", i, err)
		}
		values[i] = normalized
	}
	return values, nil
}

func (f *frame) hasResultLocals() bool {
	return f != nil && len(f.function.Decl.ResultLocals) != 0
}

func (f *frame) currentResultValues() ([]vmValue, error) {
	if f == nil {
		return nil, errors.New("nil frame")
	}
	if len(f.function.ResultTypes) == 0 {
		return nil, nil
	}
	if len(f.function.Decl.ResultLocals) == 0 {
		clear(f.returnValues)
		values := f.returnValues[:0]
		for _, typ := range f.function.ResultTypes {
			values = append(values, f.module.zeroValue(typ))
		}
		f.returnValues = values
		return f.validateReturnValues(values)
	}
	if len(f.function.Decl.ResultLocals) != len(f.function.ResultTypes) {
		return nil, fmt.Errorf("result local count mismatch: got %d, want %d", len(f.function.Decl.ResultLocals), len(f.function.ResultTypes))
	}
	clear(f.returnValues)
	values := f.returnValues[:0]
	for _, local := range f.function.Decl.ResultLocals {
		index, ok := f.function.LocalIndexes[local]
		if !ok || index < 0 || index >= len(f.localCells) || f.localCells[index] == nil {
			return nil, fmt.Errorf("unknown result local %q", local)
		}
		values = append(values, f.localCells[index].load())
	}
	f.returnValues = values
	return f.validateReturnValues(values)
}

func (f *frame) push(value vmValue) {
	// The destination owns publication. Typed banks can encode the value
	// directly without allocating an intermediate heap descriptor.
	target := f.slotOperands.Outputs[f.slotOutput]
	if target&ir.LocalOutput != 0 {
		f.localCells[target&^ir.LocalOutput].publish(value)
	} else {
		f.storeSlotValue(int(target), value)
	}
	f.slotOutput++
}

// copyLocalToOutput forwards a prepared local without decoding its bytes into
// a general vmValue first. It handles the three storage pairs that can prove
// identical at load time: scalar lanes, inline frame layouts, and managed
// cells with the same heap layout. Returning false keeps dynamic and escaped
// values on the ordinary slot path.
func (f *frame) copyLocalToOutput(source int) (bool, error) {
	if f == nil || source < 0 || source >= len(f.localCells) || f.slotOperands == nil || f.slotOutput >= len(f.slotOperands.Outputs) {
		return false, nil
	}
	target := f.slotOperands.Outputs[f.slotOutput]
	// Outputs used by mutation must keep the local view so the mutation reaches
	// the addressable source. Direct forwarding is only safe between locals.
	if target&ir.LocalOutput == 0 {
		return false, nil
	}
	src := f.localCells[source]
	if src == nil {
		return false, nil
	}
	index := int(target &^ ir.LocalOutput)
	if index < 0 || index >= len(f.localCells) {
		return false, nil
	}
	dst := f.localCells[index]
	if dst == nil {
		return false, nil
	}
	if src.directOwner == f && dst.directOwner == f && src.directIndex >= 0 && dst.directIndex >= 0 {
		f.directScalars[dst.directIndex] = f.directScalars[src.directIndex]
		f.slotOutput++
		return true, nil
	}
	if src.inlineOwner == f && dst.inlineOwner == f && src.inlineIndex >= 0 && dst.inlineIndex >= 0 && src.inlineIndex < len(f.inlineInitialized) {
		destinationLayout, destinationRaw, destinationOK := f.inlineLayout(dst.inlineIndex)
		sourceLayout, sourceRaw, sourceOK := f.inlineLayout(src.inlineIndex)
		if sourceOK && destinationOK && f.inlineInitialized[src.inlineIndex] && sourceLayout.ID == destinationLayout.ID && len(sourceRaw) == len(destinationRaw) {
			copy(destinationRaw, sourceRaw)
			f.markInlineLocalWritten(dst.inlineIndex)
			f.slotOutput++
			return true, nil
		}
	}
	if src.managedCell != nil && dst.managedCell != nil && src.managedCell.heap == dst.managedCell.heap && src.managedCell.layout.ID == dst.managedCell.layout.ID {
		if err := src.managedCell.heap.copy(dst.managedCell.ref, 0, src.managedCell.ref, 0, src.managedCell.layout.Stride); err != nil {
			return true, err
		}
		f.slotOutput++
		return true, nil
	}
	return false, nil
}

// pushCopied publishes a value whose source is owned by another storage
// location. It is used by map iteration and direct result producers: the
// destination performs the language-mandated copy once instead of the
// producer first materializing a detached value and the destination copying
// it again. Scalar and reference values retain their existing alias rules.
func (f *frame) pushCopied(value vmValue) error {
	target := f.slotOperands.Outputs[f.slotOutput]
	if target&ir.LocalOutput != 0 {
		if err := f.localCells[target&^ir.LocalOutput].store(value); err != nil {
			return err
		}
	} else {
		f.storeSlotValue(int(target), value)
	}
	f.slotOutput++
	return nil
}

func (f *frame) pop() (vmValue, error) {
	if f.slotInput == 0 {
		return vmValue{}, errors.New("operand underflow")
	}
	f.slotInput--
	return f.readOperand(f.slotOperands.Inputs[f.slotInput])
}

func (f *frame) popN(count int) ([]vmValue, error) {
	if count < 0 {
		return nil, fmt.Errorf("negative pop count %d", count)
	}
	if count > f.slotInput {
		return nil, fmt.Errorf("operand underflow: need %d values, have %d", count, f.slotInput)
	}
	start := f.slotInput - count
	clear(f.popValues)
	if cap(f.popValues) < count {
		if err := f.growResident(uint64(count-cap(f.popValues)) * uint64(unsafe.Sizeof(vmValue{}))); err != nil {
			return nil, err
		}
		f.popValues = make([]vmValue, count)
	} else {
		f.popValues = f.popValues[:count]
	}
	for index, operand := range f.slotOperands.Inputs[start:f.slotInput] {
		value, err := f.readOperand(operand)
		if err != nil {
			return nil, err
		}
		f.popValues[index] = value
	}
	f.slotInput = start
	return f.popValues, nil
}

func (f *frame) takeCallOperands(count int) ([]ir.Operand, error) {
	if f == nil || f.slotOperands == nil || count < 0 || count > f.slotInput {
		return nil, errors.New("operand underflow")
	}
	start := f.slotInput - count
	operands := f.slotOperands.Inputs[start:f.slotInput]
	f.slotInput = start
	return operands, nil
}

func (f *frame) releasePopValues() {
	clear(f.popValues)
	f.popValues = f.popValues[:0]
}

func (f *frame) retainReturnValues(values []vmValue) []vmValue {
	clear(f.returnValues)
	f.returnValues = append(f.returnValues[:0], values...)
	return f.returnValues
}

func (f *frame) pop2() (vmValue, vmValue, error) {
	right, err := f.pop()
	if err != nil {
		return vmValue{}, vmValue{}, err
	}
	left, err := f.pop()
	return left, right, err
}

func (f *frame) address(payload ir.AddressPayload) (vmValue, error) {
	slot, err := f.capture(payload)
	if err != nil {
		return vmValue{}, err
	}
	return f.slotAddress(slot, payload)
}

func (f *frame) slotAddress(slot *slot, payload ir.AddressPayload) (vmValue, error) {
	if slot == nil {
		return vmValue{}, errors.New("address target has no storage")
	}
	if f.module != nil && f.module.vm != nil && f.module.vm.heap != nil && f.slotOperands != nil {
		return f.managedSlotAddress(slot, payload)
	}
	if len(payload.Path) != 0 {
		return f.pathAddress(slot, payload)
	}
	pointerType := slot.typ.String()
	if pointerType == "" {
		pointerType = slot.load().Type.String()
	}
	if slot.module != nil {
		pointerType = slot.module.qualifyLocalType(pointerType)
	}
	return newSlotPointerValue(pointerType, fmt.Sprintf("slot:%p", slot), slot), nil
}

func (f *frame) pathAddress(root *slot, payload ir.AddressPayload) (vmValue, error) {
	if root.module != nil && root.module.vm != nil && root.module.vm.heap != nil {
		if _, err := root.ensureManagedCell(); err != nil {
			return vmValue{}, err
		}
	}
	current := root.load()
	identity := fmt.Sprintf("slot:%p", root)
	path := payload.Path
	var backingRoot vmValue
	var indexes []vmValue
	for position, segment := range payload.Path {
		switch segment.Kind {
		case "indirect":
			pointer, err := pointerValue(current)
			if err != nil {
				return vmValue{}, err
			}
			if pointer.Identity != "" {
				identity = pointer.Identity
			}
			current, err = derefPointer(current)
			if err != nil {
				return vmValue{}, err
			}
		case "field":
			var err error
			current, err = loadFieldValue(root.module, current, segment.Field)
			if err != nil {
				return vmValue{}, err
			}
			identity += ".field:" + segment.Field
		case "index":
			local, ok := f.function.LocalIndexes[segment.Local]
			if !ok || local < 0 || local >= len(f.localCells) || f.localCells[local] == nil {
				return vmValue{}, fmt.Errorf("unknown address path index local %q", segment.Local)
			}
			index := f.localCells[local].load()
			var err error
			indexes = append(indexes, index)
			indexed := current
			if indexed.Type.ShapeKind() == types.Pointer {
				indexed, err = derefPointer(indexed)
				if err != nil {
					return vmValue{}, err
				}
			}
			current, err = indexValue(root.module, current, index)
			if err != nil {
				return vmValue{}, err
			}
			var slice *vmSlice
			switch data := indexed.payload().(type) {
			case *vmSlice:
				slice = data
			case *vmArray:
				slice = &data.vmSlice
			}
			if slice != nil {
				i, err := asInt64(index)
				if err != nil {
					return vmValue{}, err
				}
				identity = slice.elementIdentity(i)
				// Element addresses capture the backing, not the variable that
				// currently contains the slice header.
				backingRoot = indexed
				path = payload.Path[position:]
				indexes = []vmValue{index}
			} else {
				identity += fmt.Sprintf(".index:%v", index.materializedData())
			}
		default:
			return vmValue{}, fmt.Errorf("unsupported address path segment kind %q", segment.Kind)
		}
	}
	if backingRoot.Type.Valid() {
		return newTargetPointer(&vmPointer{
			Type: current.Type, Identity: identity, target: pointerBackingPath,
			module: root.module, parent: backingRoot, path: path, indexes: indexes,
		}), nil
	}
	return newPathPointerValue(root.module.qualifyLocalType(current.Type.String()), identity, root, path, indexes), nil
}

func loadAddressPath(module *moduleInstance, root vmValue, path []ir.AddressPathSegment, indexes []vmValue) (vmValue, error) {
	current := root
	indexPosition := 0
	for _, segment := range path {
		switch segment.Kind {
		case "indirect":
			value, err := derefPointer(current)
			if err != nil {
				return vmValue{}, err
			}
			current = value
		case "field":
			value, err := loadFieldValue(module, current, segment.Field)
			if err != nil {
				return vmValue{}, err
			}
			current = value
		case "index":
			if indexPosition >= len(indexes) {
				return vmValue{}, errors.New("address path index value is missing")
			}
			value, err := indexValue(module, current, indexes[indexPosition])
			if err != nil {
				return vmValue{}, err
			}
			indexPosition++
			current = value
		default:
			return vmValue{}, fmt.Errorf("unsupported address path segment kind %q", segment.Kind)
		}
	}
	return current, nil
}

func storeAddressPathMode(module *moduleInstance, root vmValue, path []ir.AddressPathSegment, indexes []vmValue, value vmValue, cloneLeaf bool) (vmValue, error) {
	if len(path) == 0 {
		return value, nil
	}
	segment := path[0]
	if len(path) == 1 {
		switch segment.Kind {
		case "indirect":
			var err error
			if cloneLeaf {
				err = storePointer(root, value)
			} else {
				err = commitPointerMutation(root, value)
			}
			if err != nil {
				return vmValue{}, err
			}
			return root, nil
		case "field":
			updated, err := storeFieldValueMode(module, root, segment.Field, value, cloneLeaf)
			if err != nil {
				return vmValue{}, err
			}
			return updated, nil
		case "index":
			if len(indexes) == 0 {
				return vmValue{}, errors.New("address path index value is missing")
			}
			updated, err := setIndexValueMode(module, root, indexes[0], value, cloneLeaf)
			if err != nil {
				return vmValue{}, err
			}
			return updated, nil
		default:
			return vmValue{}, fmt.Errorf("unsupported address path segment kind %q", segment.Kind)
		}
	}
	switch segment.Kind {
	case "indirect":
		child, err := derefPointer(root)
		if err != nil {
			return vmValue{}, err
		}
		updated, err := storeAddressPathMode(module, child, path[1:], indexes, value, cloneLeaf)
		if err != nil {
			return vmValue{}, err
		}
		if err := commitPointerMutation(root, updated); err != nil {
			return vmValue{}, err
		}
		return root, nil
	case "field":
		child, err := loadFieldValue(module, root, segment.Field)
		if err != nil {
			return vmValue{}, err
		}
		updated, err := storeAddressPathMode(module, child, path[1:], indexes, value, cloneLeaf)
		if err != nil {
			return vmValue{}, err
		}
		root, err = storeFieldValueMode(module, root, segment.Field, updated, false)
		if err != nil {
			return vmValue{}, err
		}
		return root, nil
	case "index":
		if len(indexes) == 0 {
			return vmValue{}, errors.New("address path index value is missing")
		}
		index := indexes[0]
		child, err := indexValue(module, root, index)
		if err != nil {
			return vmValue{}, err
		}
		updated, err := storeAddressPathMode(module, child, path[1:], indexes[1:], value, cloneLeaf)
		if err != nil {
			return vmValue{}, err
		}
		root, err = setIndexValueMode(module, root, index, updated, false)
		if err != nil {
			return vmValue{}, err
		}
		return root, nil
	default:
		return vmValue{}, fmt.Errorf("unsupported address path segment kind %q", segment.Kind)
	}
}

func (f *frame) capture(payload ir.AddressPayload) (*slot, error) {
	switch payload.Kind {
	case "local":
		index, ok := f.function.LocalIndexes[payload.Local]
		if !ok || index < 0 || index >= len(f.localCells) || f.localCells[index] == nil {
			return nil, fmt.Errorf("unknown local %q", payload.Local)
		}
		return f.localCells[index], nil
	case "upvalue":
		index, ok := f.function.UpvalueIndexes[payload.Upvalue]
		if !ok || index < 0 || index >= len(f.upvalueCells) || f.upvalueCells[index] == nil {
			return nil, fmt.Errorf("unknown upvalue slot %q", payload.Upvalue)
		}
		return f.upvalueCells[index], nil
	case "global":
		index, ok := f.module.executable.Globals[payload.Global]
		if !ok || index < 0 || index >= len(f.module.globalCells) || f.module.globalCells[index] == nil {
			return nil, fmt.Errorf("unknown global %q", payload.Global)
		}
		return f.module.globalCells[index], nil
	default:
		return nil, fmt.Errorf("unsupported address kind %q", payload.Kind)
	}
}
