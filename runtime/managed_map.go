package runtime

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

const (
	managedMapSlabEntries   = uint32(64)
	managedMapMetadata      = uint32(16)
	managedMapIdentityBytes = uint32(32)
)

// Entry metadata is occupied/generation/hash/next. Bucket heads and next links
// are entry indexes; only the slab directory and typed key/value lanes are GC edges.
type vmMap struct {
	heap     *managedHeap
	identity guestRef
	*preparedMapLayout
	layouts *preparedLayoutRegistry
	owner   *vm
}

type preparedMapLayout struct {
	keyType, valueType       vmType
	keyIdentity              string
	keyLayout, valueLayout   preparedValueLayout
	entryStride, valueOffset uint32
	marked                   uint64
}

func newPreparedMapLayout(module *moduleInstance, key, value vmType, keyLayout, valueLayout preparedValueLayout) *preparedMapLayout {
	// Both the key and the value are padded to the next word. Check the
	// entire slab before narrowing any field or entry offset to uint32.
	valueOffset := (uint64(managedMapMetadata) + uint64(keyLayout.Stride) + 7) &^ 7
	stride := (valueOffset + uint64(valueLayout.Stride) + 7) &^ 7
	if stride*uint64(managedMapSlabEntries) > math.MaxUint32 {
		return nil
	}
	return &preparedMapLayout{
		keyType: key, valueType: value, keyIdentity: module.runtimeTypeIdentity(key),
		keyLayout: keyLayout, valueLayout: valueLayout,
		entryStride: uint32(stride), valueOffset: uint32(valueOffset),
	}
}

type managedMapHeader struct {
	directory, buckets             guestRef
	count, created, capacity, free uint32
}

type managedMapSeed struct {
	key   vmMapKey
	entry vmMapEntry
}

type vmMapEntry struct {
	identity uint64
	Key      vmValue
	Value    vmValue
}

func managedMapFieldOffsets(key, value []uint32, valueBase uint32) []uint32 {
	offsets := make([]uint32, 0, len(key)+len(value))
	for _, offset := range key {
		offsets = append(offsets, managedMapMetadata+offset)
	}
	for _, offset := range value {
		offsets = append(offsets, valueBase+offset)
	}
	return offsets
}

func resolveManagedMap(value vmValue) (vmMap, error) {
	if value.heap == nil || value.layouts == nil || value.owner == nil {
		return vmMap{}, errors.New("managed map has no owner")
	}
	registry := value.layouts
	typeLayout, err := registry.layoutFor(value.Type)
	if err != nil {
		return vmMap{}, err
	}
	storage := vmMap{heap: value.heap, identity: value.ref, layouts: registry, owner: value.owner}
	registry.mu.RLock()
	storage.preparedMapLayout = registry.mapLayouts[typeLayout.ID]
	registry.mu.RUnlock()
	if storage.preparedMapLayout != nil {
		return storage, nil
	}
	ownedType, _ := registry.typeByID(typeLayout.ID)
	keyType, valueType, ok := ownedType.MapInfo()
	if !ok {
		return vmMap{}, fmt.Errorf("map type %s has no key/value layout", value.Type)
	}
	keyLayout, err := registry.layoutFor(keyType)
	if err != nil {
		return vmMap{}, err
	}
	valueLayout, err := registry.layoutFor(valueType)
	if err != nil {
		return vmMap{}, err
	}
	module := value.module
	if module == nil {
		module = value.owner.runtimeModule()
	}
	prepared := newPreparedMapLayout(module, keyType, valueType, keyLayout, valueLayout)
	if prepared == nil {
		return vmMap{}, errors.New("managed map entry storage overflows")
	}
	resident := uint64(unsafe.Sizeof(preparedMapLayout{})) + uint64(len(prepared.keyIdentity))
	value.heap.mu.Lock()
	registry.mu.Lock()
	if registry.mapLayouts == nil {
		registry.mapLayouts = make(map[uint32]*preparedMapLayout)
	}
	if existing := registry.mapLayouts[typeLayout.ID]; existing != nil {
		prepared = existing
	} else {
		if !value.heap.admitResident(resident) {
			registry.mu.Unlock()
			value.heap.mu.Unlock()
			return vmMap{}, errManagedResident
		}
		registry.mapLayouts[typeLayout.ID] = prepared
		registry.resident[typeLayout.ID] += resident
	}
	registry.mu.Unlock()
	value.heap.mu.Unlock()
	storage.preparedMapLayout = prepared
	return storage, nil
}

func (m *moduleInstance) newManagedMapWithBatch(typ vmType, entries []managedMapSeed, capacity int, batch *managedAllocationBatch) (vmValue, error) {
	if m == nil || m.vm == nil {
		return vmValue{}, errors.New("managed map has no owner")
	}
	if m.vm.heap == nil {
		m.vm.heap = newManagedHeap()
	}
	if m.vm.valueLayouts == nil {
		m.vm.valueLayouts = newPreparedLayoutRegistry()
	}
	value := vmValue{Type: typ, heap: m.vm.heap, owner: m.vm, module: m, layouts: m.vm.valueLayouts}
	storage, err := resolveManagedMap(value)
	if err != nil {
		return vmValue{}, err
	}
	typeLayout, err := value.layouts.layoutFor(typ)
	if err != nil {
		return vmValue{}, err
	}
	identityLayout, err := value.heap.registerLayout(managedLayout{stride: managedMapIdentityBytes, typeID: typeLayout.ID, references: []uint32{0, 8}})
	if err != nil {
		return vmValue{}, err
	}
	defer value.heap.releaseLayout(identityLayout)
	reservation, err := value.heap.reserveWithBatch(batch, identityLayout, 1, ir.StorageRecordHeaderBytes+ir.StorageMapHeaderBytes)
	if err != nil {
		return vmValue{}, err
	}
	storage.identity = reservation.commit()
	value.ref = storage.identity
	complete := false
	defer func() {
		if !complete {
			storage.rollback(batch)
		}
	}()
	capacity = max(capacity, len(entries))
	if capacity < 0 || uint64(capacity) > math.MaxUint32-uint64(managedMapSlabEntries) {
		return vmValue{}, errManagedLimit
	}
	if capacity > 0 {
		if _, err := storage.ensureCapacity(managedMapHeader{}, uint32(capacity), batch); err != nil {
			return vmValue{}, err
		}
	}
	for _, entry := range entries {
		if err := storage.storeEntryWithBatch(entry.key, entry.entry, batch); err != nil {
			return vmValue{}, err
		}
	}
	complete = true
	return value, nil
}

func materializeManagedMap(value vmValue) (*vmMap, bool) {
	if !value.ref.valid() || value.Type.ShapeKind() != types.Map {
		return nil, false
	}
	storage, err := resolveManagedMap(value)
	if err != nil {
		return nil, false
	}
	return &storage, true
}

func (storage *vmMap) currentModule() *moduleInstance {
	return storage.owner.runtimeModule()
}

func (storage *vmMap) readHeader() (managedMapHeader, error) {
	// A nil map behaves like an empty map for reads, iteration, delete and clear.
	if storage == nil {
		return managedMapHeader{}, nil
	}
	var raw [managedMapIdentityBytes]byte
	if err := storage.heap.read(storage.identity, 0, raw[:]); err != nil {
		return managedMapHeader{}, err
	}
	return managedMapHeader{
		directory: decodeGuestRef(raw[:]),
		buckets:   decodeGuestRef(raw[8:]),
		count:     binary.LittleEndian.Uint32(raw[16:]),
		created:   binary.LittleEndian.Uint32(raw[20:]),
		capacity:  binary.LittleEndian.Uint32(raw[24:]),
		free:      binary.LittleEndian.Uint32(raw[28:]),
	}, nil
}

func (storage *vmMap) writeHeader(header managedMapHeader) error {
	var raw [managedMapIdentityBytes]byte
	for index, word := range [...]uint32{header.directory.slot, header.directory.generation, header.buckets.slot, header.buckets.generation, header.count, header.created, header.capacity, header.free} {
		binary.LittleEndian.PutUint32(raw[index*4:], word)
	}
	return storage.heap.write(storage.identity, 0, raw[:])
}

func (storage *vmMap) word(ref guestRef, offset uint32) (uint32, error) {
	var raw [4]byte
	err := storage.heap.read(ref, offset, raw[:])
	return binary.LittleEndian.Uint32(raw[:]), err
}

func (storage *vmMap) writeWord(ref guestRef, offset, word uint32) error {
	var raw [4]byte
	binary.LittleEndian.PutUint32(raw[:], word)
	return storage.heap.write(ref, offset, raw[:])
}

func (storage *vmMap) location(header managedMapHeader, index uint32) (guestRef, uint32, error) {
	if index == 0 || index > header.capacity {
		return guestRef{}, 0, errors.New("managed map index outside entries")
	}
	slab, err := storage.heap.readReference(header.directory, (index-1)/managedMapSlabEntries*8)
	return slab, (index - 1) % managedMapSlabEntries * storage.entryStride, err
}

func (storage *vmMap) rollback(batch *managedAllocationBatch) {
	header, err := storage.readHeader()
	refs := []guestRef{storage.identity}
	if err == nil {
		for slabIndex := uint32(0); slabIndex < header.capacity/managedMapSlabEntries; slabIndex++ {
			slab, readErr := storage.heap.readReference(header.directory, slabIndex*8)
			if readErr == nil {
				refs = append(refs, slab)
			}
		}
		refs = append(refs, header.directory, header.buckets)
	}
	storage.heap.rollbackPublications(batch, refs...)
}

// Capacity preparation allocates before touching existing chains. Once all
// fallible admission succeeds, the owner publishes a directory and bucket table.
func (storage *vmMap) ensureCapacity(header managedMapHeader, index uint32, batch *managedAllocationBatch) (managedMapHeader, error) {
	if index <= header.capacity {
		return header, nil
	}
	entryLayout, err := storage.heap.registerLayout(managedLayout{
		stride:     storage.entryStride,
		references: managedMapFieldOffsets(storage.keyLayout.References, storage.valueLayout.References, storage.valueOffset),
		dynamics:   managedMapFieldOffsets(storage.keyLayout.Dynamics, storage.valueLayout.Dynamics, storage.valueOffset),
		types:      managedMapFieldOffsets(storage.keyLayout.TypeOffsets, storage.valueLayout.TypeOffsets, storage.valueOffset),
	})
	if err != nil {
		return header, err
	}
	defer storage.heap.releaseLayout(entryLayout)
	directoryLayout, err := storage.heap.registerLayout(managedLayout{stride: 8, references: []uint32{0}})
	if err != nil {
		return header, err
	}
	defer storage.heap.releaseLayout(directoryLayout)
	bucketLayout, err := storage.heap.registerLayout(managedLayout{stride: 4})
	if err != nil {
		return header, err
	}
	defer storage.heap.releaseLayout(bucketLayout)
	if index > math.MaxUint32-managedMapSlabEntries {
		return header, errManagedLimit
	}
	capacity := (index + managedMapSlabEntries - 1) / managedMapSlabEntries * managedMapSlabEntries
	slabs := capacity / managedMapSlabEntries
	oldSlabs := header.capacity / managedMapSlabEntries
	var published []guestRef
	complete := false
	defer func() {
		if !complete {
			storage.heap.rollbackPublications(batch, published...)
		}
	}()
	allocate := func(layout, count uint32, cost uint64) (guestRef, error) {
		reservation, err := storage.heap.reserveWithBatch(batch, layout, count, cost)
		if err != nil {
			return guestRef{}, err
		}
		ref := reservation.commit()
		published = append(published, ref)
		return ref, nil
	}
	directory := header.directory
	directoryCount := uint32(0)
	if directory.valid() {
		entry, err := storage.heap.resolveObject(directory)
		if err != nil {
			return header, err
		}
		directoryCount = entry.size / 8
	}
	if slabs > directoryCount {
		grownDirectory := uint64(directoryCount) * 2
		if grownDirectory > math.MaxUint32 {
			return header, errManagedLimit
		}
		directoryCount = max(8, max(slabs, uint32(grownDirectory)))
		var err error
		directory, err = allocate(directoryLayout, directoryCount, ir.StorageRecordHeaderBytes+uint64(directoryCount)*ir.StorageReferenceBytes)
		if err != nil {
			return header, err
		}
		if oldSlabs != 0 {
			if err := storage.heap.copy(directory, 0, header.directory, 0, oldSlabs*8); err != nil {
				return header, err
			}
		}
	}
	newSlabs := make([]guestRef, 0, slabs-oldSlabs)
	for count := oldSlabs; count < slabs; count++ {
		slab, err := allocate(entryLayout, managedMapSlabEntries, ir.StorageRecordHeaderBytes+uint64(managedMapSlabEntries)*(ir.StorageMapEntryBytes+storage.keyLayout.Logical+storage.valueLayout.Logical))
		if err != nil {
			return header, err
		}
		newSlabs = append(newSlabs, slab)
	}
	buckets := header.buckets
	bucketCount := uint32(0)
	if buckets.valid() {
		entry, err := storage.heap.resolveObject(buckets)
		if err != nil {
			return header, err
		}
		bucketCount = entry.size / 4
	}
	bucketTarget := uint64(capacity) * 2
	if bucketTarget > math.MaxUint32 {
		return header, errManagedLimit
	}
	if uint64(bucketCount) < bucketTarget {
		bucketCount = 1
		for uint64(bucketCount) < bucketTarget {
			if bucketCount > math.MaxUint32/2 {
				return header, errManagedLimit
			}
			bucketCount *= 2
		}
		var err error
		buckets, err = allocate(bucketLayout, bucketCount, ir.StorageRecordHeaderBytes+uint64(bucketCount)*ir.StorageMapBucketBytes)
		if err != nil {
			return header, err
		}
	}
	if buckets != header.buckets {
		for entryIndex := uint32(1); entryIndex <= header.created; entryIndex++ {
			slab, offset, err := storage.location(header, entryIndex)
			if err != nil {
				return header, err
			}
			var raw [managedMapMetadata]byte
			if err := storage.heap.read(slab, offset, raw[:]); err != nil {
				return header, err
			}
			if binary.LittleEndian.Uint32(raw[:]) == 0 {
				continue
			}
			bucket := binary.LittleEndian.Uint32(raw[8:]) & (bucketCount - 1)
			head, err := storage.word(buckets, bucket*4)
			if err != nil {
				return header, err
			}
			if err := storage.writeWord(slab, offset+12, head); err != nil {
				return header, err
			}
			if err := storage.writeWord(buckets, bucket*4, entryIndex); err != nil {
				return header, err
			}
		}
	}
	for slabIndex, slab := range newSlabs {
		if err := storage.heap.writeReference(directory, (oldSlabs+uint32(slabIndex))*8, slab); err != nil {
			return header, err
		}
	}
	header.directory, header.buckets, header.capacity = directory, buckets, capacity
	if err := storage.writeHeader(header); err != nil {
		return header, err
	}
	complete = true
	return header, nil
}

func (storage *vmMap) readEntry(header managedMapHeader, index, generation uint32, borrowStrings bool) (vmMapEntry, bool, error) {
	if index == 0 || index > header.created {
		return vmMapEntry{}, false, nil
	}
	slab, offset, err := storage.location(header, index)
	if err != nil {
		return vmMapEntry{}, false, err
	}
	var raw [8]byte
	if err := storage.heap.read(slab, offset, raw[:]); err != nil {
		return vmMapEntry{}, false, err
	}
	current := binary.LittleEndian.Uint32(raw[4:])
	if binary.LittleEndian.Uint32(raw[:]) == 0 || generation != 0 && generation != current {
		return vmMapEntry{}, false, nil
	}
	key := decodeManagedInlineValue(storage.heap, slab, offset+managedMapMetadata, storage.keyType, storage.keyLayout, storage.layouts, storage.owner, borrowStrings)
	value := decodeManagedInlineValue(storage.heap, slab, offset+storage.valueOffset, storage.valueType, storage.valueLayout, storage.layouts, storage.owner, borrowStrings)
	module := storage.currentModule()
	key.module, value.module = module, module
	identity := uint64(current)<<32 | uint64(index)
	return vmMapEntry{identity: identity, Key: key, Value: value}, true, nil
}

func (storage *vmMap) bucketOffset(table guestRef, hash uint32) (uint32, error) {
	buckets, err := storage.heap.resolveObject(table)
	if err != nil {
		return 0, err
	}
	count := buckets.size / 4
	if count == 0 {
		return 0, errors.New("managed map has an empty bucket table")
	}
	return hash % count * 4, nil
}

// A position is valid for one operation. An allocation retry must look up
// the key again, even when the previous search missed.
type managedMapPosition struct {
	header                      managedMapHeader
	hash                        uint32
	index, previous, generation uint32
	slab                        guestRef
	offset                      uint32
}

func (storage *vmMap) findEntry(key vmMapKey, text []byte) (managedMapPosition, error) {
	header, err := storage.readHeader()
	if err != nil {
		return managedMapPosition{}, err
	}
	hash := managedMapKeyHash(key, text)
	position := managedMapPosition{header: header, hash: hash}
	if key.NonReflexive || !header.buckets.valid() {
		return position, nil
	}
	bucket, err := storage.bucketOffset(header.buckets, hash)
	if err != nil {
		return managedMapPosition{}, err
	}
	index, err := storage.word(header.buckets, bucket)
	scalarKey := key.TypeIdentity == storage.keyIdentity && (storage.keyLayout.NumericKind == types.NumericSigned || storage.keyLayout.NumericKind == types.NumericUnsigned || storage.keyLayout.Primitive == types.PrimitiveBool)
	width := managedMapMetadata
	if scalarKey {
		width += storage.keyLayout.Stride
	}
	var previous uint32
	for index != 0 && err == nil {
		slab, offset, locErr := storage.location(header, index)
		if locErr != nil {
			return managedMapPosition{}, locErr
		}
		var raw [managedMapMetadata + 8]byte
		if err := storage.heap.read(slab, offset, raw[:width]); err != nil {
			return managedMapPosition{}, err
		}
		if binary.LittleEndian.Uint32(raw[8:]) == hash {
			var match bool
			var err error
			if scalarKey {
				bits := readRegisterBytes(raw[managedMapMetadata:width], storage.keyLayout.Primitive)
				switch key.Kind {
				case vmMapKeyBool:
					match = storage.keyLayout.Primitive == types.PrimitiveBool && (bits != 0) == key.Bool
				case vmMapKeyInt:
					match = storage.keyLayout.NumericKind == types.NumericSigned && int64(bits) == key.Int64
				case vmMapKeyUint:
					match = storage.keyLayout.NumericKind == types.NumericUnsigned && bits == key.Uint64
				}
			} else {
				match, err = storage.keyMatches(slab, offset+managedMapMetadata, key, text)
			}
			if err != nil {
				return managedMapPosition{}, err
			}
			if match && binary.LittleEndian.Uint32(raw[:]) != 0 {
				position.index, position.previous = index, previous
				position.generation = binary.LittleEndian.Uint32(raw[4:])
				position.slab, position.offset = slab, offset
				return position, nil
			}
		}
		previous, index = index, binary.LittleEndian.Uint32(raw[12:])
	}
	return position, err
}

func (storage *vmMap) keyMatches(ref guestRef, offset uint32, key vmMapKey, text []byte) (bool, error) {
	layout := storage.keyLayout
	if key.Kind == vmMapKeyString && key.TypeIdentity == storage.keyIdentity && layout.Primitive == types.PrimitiveString {
		var raw [24]byte
		if err := storage.heap.read(ref, offset, raw[:]); err != nil {
			return false, err
		}
		backing := decodeGuestRef(raw[:])
		if !backing.valid() {
			return key.Text == "" && len(text) == 0, nil
		}
		if text == nil {
			text = []byte(key.Text)
		}
		return storage.heap.equalBytes(backing, binary.LittleEndian.Uint64(raw[8:]), binary.LittleEndian.Uint64(raw[16:]), text)
	}
	value := decodeManagedInline(storage.heap, ref, offset, storage.keyType, layout, storage.layouts, storage.owner)
	candidate, err := storage.currentModule().mapKey(value)
	return candidate == key, err
}

func (storage *vmMap) acquireMutationBatch() (*managedAllocationBatch, error) {
	credit := managedBatchCredit
	storage.heap.mu.Lock()
	if storage.heap.maxGuestBytes != 0 {
		used := storage.heap.counters.occupiedBytes + storage.heap.counters.reservedBytes
		available := uint64(0)
		if used < storage.heap.maxGuestBytes {
			available = storage.heap.maxGuestBytes - used
		}
		credit = min(credit, available)
	}
	storage.heap.mu.Unlock()
	if credit == 0 {
		return nil, errManagedCollection
	}
	batch, err := storage.heap.acquireBatch(credit, managedBatchHandles)
	if err != nil {
		return nil, err
	}
	batch.transactional = true
	return batch, nil
}

// Store preparation owns publications until the complete map mutation commits.
// Direct positions and materialized views share allocation charging and rollback.
func (storage *vmMap) storeTypedEntry(module *moduleInstance, keyValue, value vmValue, batch *managedAllocationBatch) (failure error) {
	if !keyValue.Type.Equal(storage.keyType) {
		keyValue, failure = module.coerceAssignableRuntimeValue(keyValue, storage.keyType, false)
		if failure != nil {
			return fmt.Errorf("map key: %w", failure)
		}
	}
	if !value.Type.Equal(storage.valueType) {
		value, failure = module.coerceAssignableRuntimeValue(value, storage.valueType, false)
		if failure != nil {
			return fmt.Errorf("map value: %w", failure)
		}
	}
	stringKey := storage.keyLayout.Primitive == types.PrimitiveString
	if batch == nil && (managedMapValueNeedsAllocation(value) || !stringKey && managedMapValueNeedsAllocation(keyValue)) {
		var err error
		batch, err = storage.acquireMutationBatch()
		if err != nil {
			return err
		}
		defer batch.finishMapMutation(&failure)
	}
	value = module.adoptValueWithBatch(value, batch)
	if batch != nil && batch.failure != nil {
		return batch.failure
	}
	// A string compares by content. Only a new entry needs its backing.
	if !stringKey {
		keyValue = module.adoptValueWithBatch(keyValue, batch)
		if batch != nil && batch.failure != nil {
			return batch.failure
		}
	}
	key, err := storage.mapKey(module, keyValue)
	if err != nil {
		return err
	}
	return storage.storeEntryWithBatch(key, vmMapEntry{Key: keyValue, Value: value}, batch)
}

func managedMapValueNeedsAllocation(value vmValue) bool {
	if value.scalarKind != 0 || value.ref.valid() || value.Type.Primitive(types.PrimitiveBool) {
		return false
	}
	return value.Data != nil || value.Type.ShapeKind() == types.Array || value.Type.ShapeKind() == types.Struct
}

func (batch *managedAllocationBatch) finishMapMutation(failure *error) {
	if *failure == nil {
		*failure = batch.flush()
		if *failure == nil {
			return
		}
	}
	refs := batch.publishedRefs()
	batch.abortUnfinished()
	batch.heap.rollbackPublications(batch, refs...)
	_ = batch.flush()
}

func (storage *vmMap) storeEntryWithBatch(key vmMapKey, entry vmMapEntry, batch *managedAllocationBatch) error {
	match, err := storage.findEntry(key, nil)
	if err != nil {
		return err
	}
	return storage.writeEntry(match, entry, batch)
}

func (storage *vmMap) writeEntry(match managedMapPosition, entry vmMapEntry, batch *managedAllocationBatch) (failure error) {
	header, hash, index := match.header, match.hash, match.index
	if batch == nil && (managedMapValueNeedsAllocation(entry.Value) || index == 0 && managedMapValueNeedsAllocation(entry.Key)) {
		var err error
		batch, err = storage.acquireMutationBatch()
		if err != nil {
			return err
		}
		defer batch.finishMapMutation(&failure)
	}
	// Encode while the original table is intact; nested allocation may fail.
	var scratch [128]byte
	encoded := scratch[:min(storage.entryStride, uint32(len(scratch)))]
	if storage.entryStride > uint32(len(scratch)) {
		encoded = make([]byte, storage.entryStride)
	}
	module := storage.currentModule()
	seen := make(map[uintptr]guestRef)
	if err := module.writeInlineValueWithLayout(encoded, int(storage.valueOffset), entry.Value, storage.valueLayout, seen, batch); err != nil {
		return err
	}
	if index != 0 {
		slab, offset := match.slab, match.offset
		return storage.heap.write(slab, offset+storage.valueOffset, encoded[storage.valueOffset:storage.valueOffset+storage.valueLayout.Stride])
	}
	if err := module.writeInlineValueWithLayout(encoded, int(managedMapMetadata), entry.Key, storage.keyLayout, seen, batch); err != nil {
		return err
	}
	index = header.free
	if index == 0 {
		if header.created == math.MaxUint32 {
			return errManagedLimit
		}
		index = header.created + 1
	}
	header, err := storage.ensureCapacity(header, index, batch)
	if err != nil {
		return err
	}
	slab, offset, err := storage.location(header, index)
	if err != nil {
		return err
	}
	generation, err := storage.word(slab, offset+4)
	if err != nil {
		return err
	}
	if generation == math.MaxUint32 {
		return errors.New("retired managed map entry in free list")
	}
	nextFree, err := storage.word(slab, offset+12)
	if err != nil {
		return err
	}
	bucket, err := storage.bucketOffset(header.buckets, hash)
	if err != nil {
		return err
	}
	head, err := storage.word(header.buckets, bucket)
	if err != nil {
		return err
	}
	for field, word := range [...]uint32{1, generation + 1, hash, head} {
		binary.LittleEndian.PutUint32(encoded[field*4:], word)
	}
	if err := storage.heap.write(slab, offset, encoded); err != nil {
		return err
	}
	if err := storage.writeWord(header.buckets, bucket, index); err != nil {
		return err
	}
	header.count++
	if header.free != 0 {
		header.free = nextFree
	} else {
		header.created = index
	}
	return storage.writeHeader(header)
}

func (storage *vmMap) deleteEntry(key vmMapKey) error {
	match, err := storage.findEntry(key, nil)
	if err != nil || match.index == 0 {
		return err
	}
	next, err := storage.word(match.slab, match.offset+12)
	if err != nil {
		return err
	}
	header := match.header
	link := header.buckets
	var offset uint32
	if match.previous == 0 {
		offset, err = storage.bucketOffset(link, match.hash)
	} else {
		link, offset, err = storage.location(header, match.previous)
		offset += 12
	}
	if err != nil {
		return err
	}
	if err := storage.writeWord(link, offset, next); err != nil {
		return err
	}
	if err := storage.releaseEntry(&header, match.index, match.slab, match.offset, match.generation); err != nil {
		return err
	}
	header.count--
	return storage.writeHeader(header)
}

// Preserve the generation across reuse so an iterator cannot observe a
// replacement through a saved identity. Retire the entry before wraparound.
func (storage *vmMap) releaseEntry(header *managedMapHeader, index uint32, slab guestRef, offset, generation uint32) error {
	if err := storage.heap.clear(slab, offset, storage.entryStride); err != nil {
		return err
	}
	if err := storage.writeWord(slab, offset+4, generation); err != nil {
		return err
	}
	if generation != math.MaxUint32 {
		if err := storage.writeWord(slab, offset+12, header.free); err != nil {
			return err
		}
		header.free = index
	}
	return nil
}

func (storage *vmMap) clear() error {
	header, err := storage.readHeader()
	if err != nil {
		return err
	}
	if !header.buckets.valid() {
		return nil
	}
	buckets, err := storage.heap.resolveObject(header.buckets)
	if err != nil {
		return err
	}
	if err := storage.heap.clear(header.buckets, 0, buckets.size); err != nil {
		return err
	}
	header.free = 0
	for index := header.created; index > 0; index-- {
		slab, offset, err := storage.location(header, index)
		if err != nil {
			return err
		}
		generation, err := storage.word(slab, offset+4)
		if err != nil {
			return err
		}
		if err := storage.releaseEntry(&header, index, slab, offset, generation); err != nil {
			return err
		}
	}
	header.count = 0
	return storage.writeHeader(header)
}

func (storage *vmMap) length() int {
	header, err := storage.readHeader()
	if err != nil {
		return 0
	}
	return int(header.count)
}

func (storage *vmMap) loadValue(key vmMapKey) (vmValue, bool) {
	match, err := storage.findEntry(key, nil)
	if err != nil || match.index == 0 {
		return vmValue{}, false
	}
	value := decodeManagedInline(storage.heap, match.slab, match.offset+storage.valueOffset, storage.valueType, storage.valueLayout, storage.layouts, storage.owner)
	value.module = storage.currentModule()
	return value, true
}

func (storage *vmMap) loadIdentity(identity uint64) (vmMapEntry, bool) {
	if identity == 0 {
		return vmMapEntry{}, false
	}
	header, err := storage.readHeader()
	if err != nil {
		return vmMapEntry{}, false
	}
	entry, present, err := storage.readEntry(header, uint32(identity), uint32(identity>>32), false)
	return entry, present && err == nil
}

func (storage *vmMap) entryIdentities() []uint64 {
	header, err := storage.readHeader()
	if err != nil {
		return nil
	}
	identities := make([]uint64, 0, header.count)
	for index := uint32(1); index <= header.created; index++ {
		slab, offset, err := storage.location(header, index)
		if err != nil {
			return nil
		}
		var raw [8]byte
		if err := storage.heap.read(slab, offset, raw[:]); err != nil {
			return nil
		}
		if binary.LittleEndian.Uint32(raw[:]) != 0 {
			identities = append(identities, uint64(binary.LittleEndian.Uint32(raw[4:]))<<32|uint64(index))
		}
	}
	return identities
}

func (storage *vmMap) snapshot() (map[vmMapKey]vmMapEntry, error) {
	header, err := storage.readHeader()
	if err != nil {
		return nil, err
	}
	entries := make(map[vmMapKey]vmMapEntry, header.count)
	for index := uint32(1); index <= header.created; index++ {
		entry, present, err := storage.readEntry(header, index, 0, false)
		if err != nil {
			return nil, err
		}
		if present {
			key, err := storage.currentModule().mapKey(entry.Key)
			if err != nil {
				return nil, err
			}
			if key.NonReflexive {
				key.Sequence = entry.identity
			}
			entries[key] = entry
		}
	}
	return entries, nil
}
