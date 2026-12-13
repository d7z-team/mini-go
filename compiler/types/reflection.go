package types

import (
	"math"
	"math/bits"
	"strings"

	"github.com/d7z-team/mini-go/compiler/token"
)

// LogicalLayout describes the reflection ABI independently of backend storage.
type LogicalLayout struct {
	Size         uint64
	Align        int
	Bits         int
	ChanDir      int
	FieldOffsets []uint64
}

// AppendField places a field at its required alignment and finishes the
// struct on the last field. A trailing zero-sized field of a nonempty
// struct must have an address inside the struct, before final padding.
func (l *LogicalLayout) AppendField(size uint64, align int, last bool) bool {
	if align < 1 || l.Size > math.MaxUint64-uint64(align-1) {
		return false
	}
	offset := (l.Size + uint64(align-1)) &^ uint64(align-1)
	if last && offset != 0 && size == 0 {
		size = 1
	}
	if size > math.MaxUint64-offset {
		return false
	}
	end := offset + size
	alignment := max(l.Align, align)
	if last {
		mask := uint64(alignment - 1)
		if end > math.MaxUint64-mask {
			return false
		}
		end = (end + mask) &^ mask
	}
	l.FieldOffsets = append(l.FieldOffsets, offset)
	l.Size, l.Align = end, alignment
	return true
}

// ReflectionLayouts computes layouts from a single artifact type graph. A named
// reference that is not defined in this graph is resolved by its owning module.
type ReflectionLayouts struct {
	Table *TypeTable
	// Resolve handles source declarations and type arguments before
	// specialization. Runtime tables contain only concrete types.
	Resolve  func(TypeNode) (TypeRef, bool)
	memo     map[TypeRef]LogicalLayout
	visiting map[TypeRef]bool
}

func (r *ReflectionLayouts) Layout(ref TypeRef) (LogicalLayout, bool) {
	layout := LogicalLayout{Align: 8, Size: 8}
	switch ref.Kind {
	case Void:
		return LogicalLayout{Align: 1}, true
	case Any, Interface:
		layout.Size = 16
		return layout, true
	case Slice:
		layout.Size = 24
		return layout, true
	case Pointer, Map, Function:
		return layout, true
	case Primitive:
		switch ref.Primitive {
		case PrimitiveBool:
			layout.Align, layout.Size = 1, 1
		case PrimitiveString, PrimitiveError:
			layout.Size = 16
		case PrimitiveInt8, PrimitiveUint8:
			layout.Align, layout.Size, layout.Bits = 1, 1, 8
		case PrimitiveInt16, PrimitiveUint16:
			layout.Align, layout.Size, layout.Bits = 2, 2, 16
		case PrimitiveInt32, PrimitiveUint32, PrimitiveFloat32:
			layout.Align, layout.Size, layout.Bits = 4, 4, 32
		case PrimitiveInt, PrimitiveUint, PrimitiveInt64, PrimitiveUint64, PrimitiveUintptr, PrimitiveFloat64:
			layout.Bits = 64
		case PrimitiveComplex64:
			layout.Align, layout.Bits = 4, 64
		case PrimitiveComplex128:
			layout.Size, layout.Bits = 16, 128
		case PrimitiveFunction:
		default:
			return LogicalLayout{}, false
		}
		return layout, true
	}
	if result, ok := r.memo[ref]; ok {
		return result, true
	}
	if r.Table == nil || r.visiting[ref] {
		return LogicalLayout{}, false
	}
	n, ok := r.Table.nodeForRef(ref)
	if !ok {
		return LogicalLayout{}, false
	}
	if r.memo == nil {
		r.memo = make(map[TypeRef]LogicalLayout)
		r.visiting = make(map[TypeRef]bool)
	}
	r.visiting[ref] = true
	defer delete(r.visiting, ref)
	switch n.Kind {
	case Named, Instance, TypeParameter:
		child := n.Underlying
		if n.Alias {
			child = n.AliasTarget
		}
		if r.Resolve != nil {
			// A recursive generic can produce a new instance ID at every step.
			// Bound expansion as in generic inference, even for malformed input.
			if n.Kind == Instance && len(r.visiting) > 128 {
				return LogicalLayout{}, false
			}
			child, ok = r.Resolve(n)
			if !ok {
				return LogicalLayout{}, false
			}
		} else if n.Kind != Named {
			return LogicalLayout{}, false
		}
		layout, ok = r.Layout(child)
	case Waitable:
		switch n.Direction {
		case ChannelReceive:
			layout.ChanDir = 1
		case ChannelSend:
			layout.ChanDir = 2
		default:
			layout.ChanDir = 3
		}
	case Array:
		layout, ok = r.Layout(n.Elem)
		if ok {
			high, size := bits.Mul64(layout.Size, uint64(n.Length))
			if n.Length < 0 || high != 0 {
				return LogicalLayout{}, false
			}
			layout.Size = size
			layout.FieldOffsets = nil
		}
	case Struct:
		layout = LogicalLayout{Align: 1, FieldOffsets: make([]uint64, 0, len(n.Fields))}
		for i, field := range n.Fields {
			child, ok := r.Layout(field.Type)
			if !ok || !layout.AppendField(child.Size, child.Align, i == len(n.Fields)-1) {
				return LogicalLayout{}, false
			}
		}
	default:
		return LogicalLayout{}, false
	}
	if ok {
		r.memo[ref] = layout
	}
	return layout, ok
}

// FieldRecords encodes a relative index and variable-length field records in
// a byte string. Index digits use seven bits, offset digits use six bits and
// a continuation flag. The name terminator leaves the full remaining tag intact.
func FieldRecords(fields []Field, offsets []uint64) ByteString {
	if len(fields) == 0 {
		return ""
	}
	positions := make([]int, len(fields)+1)
	for i, field := range fields {
		offsetWidth := max(1, (bits.Len64(offsets[i])+5)/6)
		positions[i+1] = positions[i] + offsetWidth + 2 + len(field.Name) + len(field.Tag)
	}
	bodySize := positions[len(fields)]
	width := (bits.Len(uint(bodySize)) + 6) / 7
	var out strings.Builder
	out.Grow(1 + len(positions)*width + bodySize)
	out.WriteByte(byte(width))
	for _, pos := range positions {
		for range width {
			out.WriteByte(byte(pos & 127))
			pos >>= 7
		}
	}
	for i, f := range fields {
		n := offsets[i]
		for n >= 64 {
			out.WriteByte(byte(n&63) | 64)
			n >>= 6
		}
		out.WriteByte(byte(n))
		var flags byte
		if f.Embedded {
			flags = 1
		}
		if !token.IsExportedName(f.Name) {
			flags |= 2
		}
		out.WriteByte(flags)
		out.WriteString(f.Name)
		out.WriteByte(0)
		out.WriteString(string(f.Tag))
	}
	return ByteString(out.String())
}
