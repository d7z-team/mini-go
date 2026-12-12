package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unsafe"

	"github.com/d7z-team/mini-go/compiler/types"
)

type hostSnapshotBuilder struct {
	limits     Limits
	execution  *Execution
	remaining  int64
	valueBytes int64
	nodes      int
}

// borrowedStringLength marks a value whose ref is the byte backing itself.
type borrowedStringLength uint64

func buildHostSnapshot(values []vmValue, limits Limits, execution *Execution) (RunResult, error) {
	builder := hostSnapshotBuilder{limits: limits, execution: execution, remaining: limits.MaxResultSnapshotBytes}
	if err := builder.admit(len(values), unsafe.Sizeof(HostValue{})); err != nil {
		return RunResult{}, err
	}
	var result RunResult
	if len(values) != 0 {
		result.Values = make([]HostValue, len(values))
	}
	for i, value := range values {
		builder.valueBytes = 0
		converted, err := builder.convert(value, 0)
		if err != nil {
			return RunResult{}, fmt.Errorf("host result %d: %w", i, err)
		}
		result.Values[i] = converted
	}
	return result, nil
}

func hostResult(result vmResult, limits Limits) (RunResult, error) {
	return hostResultContext(context.Background(), result, limits)
}

func hostResultContext(ctx context.Context, result vmResult, limits Limits) (RunResult, error) {
	count := len(result.Values)
	if result.snapshotReady {
		if result.snapshotErr != nil {
			return RunResult{}, result.snapshotErr
		}
		count = len(result.snapshot.Values)
	}
	if count != 0 {
		if err := ctx.Err(); err != nil {
			return RunResult{}, err
		}
	}
	if result.snapshotReady {
		return RunResult{Values: slices.Clone(result.snapshot.Values)}, nil
	}
	// Internal execution can also provide raw VM results.
	return buildHostSnapshot(result.Values, normalizeLimits(limits), nil)
}

func (b *hostSnapshotBuilder) checkCancellation() error {
	if b.execution != nil {
		return b.execution.cancellationError()
	}
	return nil
}

func (b *hostSnapshotBuilder) admit(count int, width uintptr) error {
	if err := b.checkCancellation(); err != nil {
		return err
	}
	if count < 0 || uint64(count) > uint64(b.remaining)/uint64(width) {
		return ResourceLimitError{Code: "execution.result_snapshot_limit", Message: fmt.Sprintf("host result snapshot byte limit exceeded: max %d", b.limits.MaxResultSnapshotBytes)}
	}
	b.remaining -= int64(count) * int64(width)
	return nil
}

func (b *hostSnapshotBuilder) chargeValue(bytes int) error {
	if bytes < 0 || int64(bytes) > b.limits.MaxBoundaryBytes-b.valueBytes {
		return ResourceLimitError{Code: "execution.boundary_limit", Message: fmt.Sprintf("host value byte limit exceeded: max %d", b.limits.MaxBoundaryBytes)}
	}
	b.valueBytes += int64(bytes)
	return nil
}

func (b *hostSnapshotBuilder) chargeNode(name string, depth int) error {
	if err := b.checkCancellation(); err != nil {
		return err
	}
	if depth > b.limits.MaxBoundaryDepth {
		return ResourceLimitError{Code: "execution.boundary_limit", Message: fmt.Sprintf("host value depth limit exceeded: max %d", b.limits.MaxBoundaryDepth)}
	}
	if name == "" {
		return errors.New("host value has no canonical type")
	}
	if err := b.chargeValue(len(name)); err != nil {
		return err
	}
	b.nodes++
	return nil
}

func (b *hostSnapshotBuilder) convert(value vmValue, depth int) (HostValue, error) {
	typ := value.Type.String()
	if err := b.chargeNode(typ, depth); err != nil {
		return HostValue{}, err
	}
	if value.Type.Primitive(types.PrimitiveString) {
		if length, ok := value.Data.(borrowedStringLength); ok {
			return b.copyString(value.heap, value.ref, uint64(value.offset), uint64(length), true)
		}
		if value.ref.valid() {
			backing, start, length, valid := managedStringSpan(value.heap, value.ref, value.offset)
			return b.copyString(value.heap, backing, start, length, valid)
		}
	}
	if data, ok := value.signedValue(); ok {
		return HostInt(typ, data), nil
	}
	if data, ok := value.unsignedValue(); ok {
		return HostUint(typ, data), nil
	}
	if data, ok := value.floatValue(); ok {
		if typ == "Float32" {
			return HostFloat32(float32(data)), nil
		}
		return HostFloat64(data), nil
	}
	switch data := value.payload().(type) {
	case nil:
		return HostNil(typ), nil
	case bool:
		return HostBool(data), nil
	case int64:
		return HostInt(typ, data), nil
	case uint64:
		return HostUint(typ, data), nil
	case float64:
		if typ == "Float32" {
			return HostFloat32(float32(data)), nil
		}
		return HostFloat64(data), nil
	case complex64:
		return HostComplex64(data), nil
	case complex128:
		if typ == "Complex64" {
			return HostComplex64(complex64(data)), nil
		}
		return HostComplex128(data), nil
	case string:
		if err := b.chargeValue(len(data)); err != nil {
			return HostValue{}, err
		}
		if err := b.admit(len(data), 1); err != nil {
			return HostValue{}, err
		}
		return HostString(data), nil
	case vmValue:
		if err := b.admit(1, unsafe.Sizeof(HostValue{})); err != nil {
			return HostValue{}, err
		}
		inner, err := b.convert(data, depth+1)
		if err != nil {
			return HostValue{}, err
		}
		return HostValue{typ: "Any", kind: HostAnyKind, dynamic: &inner}, nil
	case *vmArray:
		return b.sequence(typ, HostArrayKind, &data.vmSlice, depth)
	case *vmSlice:
		if data == nil {
			return HostNil(typ), nil
		}
		if typ != "Slice<Uint8>" {
			return b.sequence(typ, HostSliceKind, data, depth)
		}
		if err := b.chargeValue(data.Len); err != nil {
			return HostValue{}, err
		}
		if err := b.admit(data.Len, 1); err != nil {
			return HostValue{}, err
		}
		if data.byteBacked() {
			return HostValue{typ: typ, kind: HostBytesKind, bytes: data.bytes()}, nil
		}
		bytes := make([]byte, data.Len)
		for i := range bytes {
			if i&255 == 0 {
				if err := b.checkCancellation(); err != nil {
					return HostValue{}, err
				}
			}
			number, ok := data.valueAt(i).unsignedValue()
			if !ok || number > 255 {
				return HostValue{}, fmt.Errorf("host byte slice item %d is not Uint8", i)
			}
			bytes[i] = byte(number)
		}
		return HostValue{typ: typ, kind: HostBytesKind, bytes: bytes}, nil
	case *vmMap:
		return b.mapValue(typ, data, depth)
	case *vmStruct:
		if data == nil || data.schema == nil {
			return HostValue{}, fmt.Errorf("invalid struct value %s", value.Type)
		}
		if err := b.admit(len(data.schema.fields), unsafe.Sizeof(HostField{})); err != nil {
			return HostValue{}, err
		}
		fields := make([]HostField, len(data.schema.fields))
		for i, info := range data.schema.fields {
			if err := b.chargeValue(len(info.Name)); err != nil {
				return HostValue{}, err
			}
			field, present := data.readField(i, true)
			var snapshot HostValue
			var err error
			if present {
				snapshot, err = b.convert(field, depth+1)
			} else {
				snapshot, err = b.zero(info.RuntimeType, depth+1)
			}
			if err != nil {
				return HostValue{}, err
			}
			fields[i] = HostField{Name: info.Name, Value: snapshot}
		}
		return HostValue{typ: typ, kind: HostStructKind, fields: fields}, nil
	default:
		return HostValue{}, fmt.Errorf("runtime-only %T cannot cross host value boundary", data)
	}
}

func (b *hostSnapshotBuilder) zero(typ vmType, depth int) (HostValue, error) {
	if scalar, ok := atomicZeroValue(typ); ok {
		return b.convert(scalar, depth)
	}
	name := typ.String()
	if err := b.chargeNode(name, depth); err != nil {
		return HostValue{}, err
	}
	if length, elem, ok := typ.ArrayInfo(); ok {
		if err := b.admit(int(length), unsafe.Sizeof(HostValue{})); err != nil {
			return HostValue{}, err
		}
		items := make([]HostValue, int(length))
		for i := range items {
			item, err := b.zero(elem, depth+1)
			if err != nil {
				return HostValue{}, err
			}
			items[i] = item
		}
		return HostValue{typ: name, kind: HostArrayKind, items: items}, nil
	}
	if fields, ok := typ.StructFields(); ok {
		if err := b.admit(len(fields), unsafe.Sizeof(HostField{})); err != nil {
			return HostValue{}, err
		}
		out := make([]HostField, 0, len(fields))
		for _, field := range fields {
			if field.Name == "" || field.Name == "_" {
				continue
			}
			if err := b.chargeValue(len(field.Name)); err != nil {
				return HostValue{}, err
			}
			value, err := b.zero(typ.Underlying().derived(field.Type), depth+1)
			if err != nil {
				return HostValue{}, err
			}
			out = append(out, HostField{Name: field.Name, Value: value})
		}
		return HostValue{typ: name, kind: HostStructKind, fields: out}, nil
	}
	return HostValue{}, fmt.Errorf("host result has invalid zero type %s", typ)
}

func (b *hostSnapshotBuilder) copyString(heap *managedHeap, backing guestRef, start, length uint64, valid bool) (HostValue, error) {
	if !valid {
		return HostValue{}, errors.New("host result has invalid string storage")
	}
	if err := b.chargeValue(int(length)); err != nil {
		return HostValue{}, err
	}
	if err := b.admit(int(length), 1); err != nil {
		return HostValue{}, err
	}
	if length == 0 {
		return HostString(""), nil
	}
	text, err := heap.readString(backing, start, length)
	return HostString(text), err
}

func (b *hostSnapshotBuilder) sequence(typ string, kind HostValueKind, data *vmSlice, depth int) (HostValue, error) {
	if err := b.admit(data.Len, unsafe.Sizeof(HostValue{})); err != nil {
		return HostValue{}, err
	}
	items := make([]HostValue, data.Len)
	for i := range items {
		item, err := b.convert(data.readElement(i, true), depth+1)
		if err != nil {
			return HostValue{}, fmt.Errorf("host sequence item %d: %w", i, err)
		}
		items[i] = item
	}
	return HostValue{typ: typ, kind: kind, items: items}, nil
}

func (b *hostSnapshotBuilder) mapValue(typ string, data *vmMap, depth int) (HostValue, error) {
	type sortedEntry struct {
		key   string
		entry HostMapEntry
	}
	n := data.length()
	if err := b.admit(n, unsafe.Sizeof(sortedEntry{})+unsafe.Sizeof(HostMapEntry{})+unsafe.Sizeof(uint64(0))); err != nil {
		return HostValue{}, err
	}
	sorted := make([]sortedEntry, 0, n)
	add := func(entry vmMapEntry, mapKey vmMapKey) error {
		bytesBefore, nodesBefore := b.valueBytes, b.nodes
		key, err := b.convert(entry.Key, depth+1)
		if err != nil {
			return fmt.Errorf("host map key: %w", err)
		}
		// Include escaped text, the wire key tree, and sort-key temporaries.
		if err := b.admit(int(b.valueBytes-bytesBefore), 16); err != nil {
			return err
		}
		if err := b.admit(b.nodes-nodesBefore, 512); err != nil {
			return err
		}
		if data.managed != nil {
			mapKey, err = data.managed.currentModule().formatMapKey(entry.Key, false)
			if err != nil {
				return err
			}
			if mapKey.NonReflexive {
				mapKey.Sequence = entry.identity
			}
		}
		hostValue, err := b.convert(entry.Value, depth+1)
		if err != nil {
			return fmt.Errorf("host map value: %w", err)
		}
		sorted = append(sorted, sortedEntry{key: mapKey.String(), entry: HostMapEntry{Key: key, Value: hostValue}})
		return nil
	}
	if data != nil && data.managed != nil {
		storage := data.managed
		header, err := storage.readHeader()
		if err != nil {
			return HostValue{}, err
		}
		for index := uint32(1); index <= header.created; index++ {
			if err := b.checkCancellation(); err != nil {
				return HostValue{}, err
			}
			entry, present, err := storage.readEntryValue(header, index, 0, true)
			if err != nil {
				return HostValue{}, err
			}
			if present {
				if err := add(entry, vmMapKey{}); err != nil {
					return HostValue{}, err
				}
			}
		}
	} else {
		for _, identity := range data.entryIdentities() {
			data.mu.Lock()
			mapKey, found := data.entryKeys[identity]
			entry := data.entries[mapKey]
			data.mu.Unlock()
			if found {
				if err := add(entry, mapKey); err != nil {
					return HostValue{}, err
				}
			}
		}
	}
	if err := b.checkCancellation(); err != nil {
		return HostValue{}, err
	}
	slices.SortFunc(sorted, func(a, b sortedEntry) int { return strings.Compare(a.key, b.key) })
	if err := b.checkCancellation(); err != nil {
		return HostValue{}, err
	}
	entries := make([]HostMapEntry, len(sorted))
	for i := range sorted {
		entries[i] = sorted[i].entry
	}
	return HostValue{typ: typ, kind: HostMapKind, entries: entries}, nil
}
