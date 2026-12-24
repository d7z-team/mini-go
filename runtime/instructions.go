package runtime

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// InstructionSpec is generated from a trusted source package, independently of
// the image requesting the instruction.
type InstructionSpec struct{ Key, Fingerprint string }

// InstructionBinding installs a synchronous, bounded native instruction.
// Execute may run concurrently. All borrowed storage expires on return.
type InstructionBinding struct {
	Spec    InstructionSpec
	Execute func(OpFrame)
}

// InstructionSet is immutable and may be shared by multiple instances.
type InstructionSet struct{ bindings map[string]InstructionBinding }

func NewInstructionSet(bindings ...InstructionBinding) (*InstructionSet, error) {
	set := &InstructionSet{bindings: make(map[string]InstructionBinding, len(bindings))}
	for _, b := range bindings {
		key, fp := b.Spec.Key, b.Spec.Fingerprint
		_, _, ok := ir.SplitInstructionKey(key)
		if _, err := hex.DecodeString(fp); err != nil || len(fp) != 64 || fp != strings.ToLower(fp) || !ok || b.Execute == nil {
			return nil, fmt.Errorf("invalid instruction binding %q", key)
		}
		if _, dup := set.bindings[key]; dup {
			return nil, fmt.Errorf("duplicate instruction %q", key)
		}
		set.bindings[key] = b
	}
	return set, nil
}

func (set *InstructionSet) handler(spec InstructionSpec) (func(OpFrame), error) {
	if set == nil {
		return nil, nil
	}
	binding, ok := set.bindings[spec.Key]
	if !ok {
		return nil, nil
	}
	if binding.Spec != spec {
		return nil, PatchError{Code: "instruction_mismatch", Message: "instruction contract mismatch: " + spec.Key}
	}
	return binding.Execute, nil
}

type instructionPlan struct {
	id       int
	key      string
	snapshot bool
	inputs   []instructionLane
	resident uint64
}

type instructionLane struct {
	spec            *ir.InstructionInput
	writable        bool
	typ, item       vmType
	layout, element preparedValueLayout
}

// OpFrame borrows an instruction's inputs and results for the duration of Execute.
// Input, result and field indexes are zero-based and emitted by asm generate.
type OpFrame struct{ call *instructionCall }

type instructionCall struct {
	inputs  []instructionOperand
	results []instructionResult
	live    bool
}

type instructionOperand struct {
	lane        *instructionLane
	header, raw []byte
	inline      [16]byte
	ref         guestRef
	entry       *managedObject
	offset      uint64
	count       int
	nilValue    bool
	snapshot    []byte
}

type instructionResult struct {
	typ         vmType
	layout      *preparedValueLayout
	raw         []byte
	inline      [16]byte
	reservation *managedReservation
	ready       bool
}

// OpView addresses a single input or an authorized field of each element.
type OpView struct {
	call     *instructionCall
	input    *instructionOperand
	typ      vmType
	layout   *preparedValueLayout
	offset   int
	fields   []ir.InstructionField
	stride   uint32
	depth    uint8
	writable bool
}

func (f OpFrame) View(i int) OpView {
	if !f.call.live {
		panic("expired instruction frame")
	}
	in := &f.call.inputs[i]
	return OpView{call: f.call, input: in, typ: in.lane.item, layout: &in.lane.element, stride: in.lane.element.Stride, writable: in.lane.spec.Write, fields: in.lane.spec.Fields}
}

func (v OpView) Len() int {
	if !v.call.live {
		panic("expired instruction view")
	}
	return v.input.count
}

func (v OpView) Field(index int) OpView {
	if !v.call.live || v.layout.StructPlan == nil {
		panic("expected struct view")
	}
	if len(v.fields) != 0 {
		start, end := -1, 0
		for i, f := range v.fields {
			if int(f.Path[v.depth]) != index {
				continue
			}
			if start < 0 {
				start = i
			}
			end = i + 1
			if len(f.Path) == int(v.depth)+1 {
				v.writable = f.Write
				v.fields = nil
				break
			}
		}
		if start < 0 {
			panic("field not authorized")
		}
		if v.fields != nil {
			v.fields = v.fields[start:end]
			v.depth++
		}
	}
	field := &v.layout.StructPlan.fields[index]
	v.typ, v.layout = field.typ, &field.layout
	v.offset += int(field.offset)
	return v
}

func (v OpView) at(i int, write bool) []byte {
	if !v.call.live || uint(i) >= uint(v.input.count) || len(v.fields) != 0 || write && !v.writable {
		panic("invalid instruction view access")
	}
	start := i*int(v.stride) + v.offset
	end := start + int(v.layout.Stride)
	return v.input.raw[start:end:end]
}

func (v OpView) Uint32(i int) uint32 {
	if v.layout.Primitive != types.PrimitiveUint32 {
		panic("expected uint32")
	}
	return binary.LittleEndian.Uint32(v.at(i, false))
}

func (v OpView) SetUint32(i int, x uint32) {
	if v.layout.Primitive != types.PrimitiveUint32 {
		panic("expected uint32")
	}
	binary.LittleEndian.PutUint32(v.at(i, true), x)
}

func (v OpView) Byte(i int) byte {
	if v.layout.Primitive != types.PrimitiveUint8 {
		panic("expected byte")
	}
	return v.at(i, false)[0]
}

func (v OpView) SetByte(i int, x byte) {
	if v.layout.Primitive != types.PrimitiveUint8 {
		panic("expected byte")
	}
	v.at(i, true)[0] = x
}

// Bytes borrows a writable byte range capped at its authorized length.
// Read-only inputs, including strings, use OpView.Byte.
func (f OpFrame) Bytes(i int) []byte {
	v := f.View(i)
	if v.layout.Primitive != types.PrimitiveUint8 || !v.writable {
		panic("expected writable byte sequence")
	}
	raw := v.input.raw
	return raw[:len(raw):len(raw)]
}

func scalarKind(layout *preparedValueLayout) types.PrimitiveKind {
	if layout.Primitive != types.PrimitiveBool && (layout.NumericKind == types.NumericInvalid || layout.NumericKind == types.NumericComplex) {
		panic("expected scalar")
	}
	return layout.Primitive
}

func scalarBits(layout *preparedValueLayout, raw []byte) uint64 {
	kind := scalarKind(layout)
	if kind == types.PrimitiveFloat32 {
		return uint64(binary.LittleEndian.Uint32(raw))
	}
	return readRegisterBytes(raw, kind)
}

func putScalarBits(layout *preparedValueLayout, raw []byte, x uint64) {
	kind := scalarKind(layout)
	if kind == types.PrimitiveBool && x > 1 {
		panic("invalid boolean")
	}
	if kind == types.PrimitiveFloat32 {
		binary.LittleEndian.PutUint32(raw, uint32(x))
		return
	}
	writeRegisterBytes(raw, kind, x)
}

// Bits reads a scalar input. Signed integers are sign-extended, floats keep
// their IEEE 754 bit patterns and booleans use 0 or 1.
func (f OpFrame) Bits(i int) uint64 {
	v := f.View(i)
	return scalarBits(&v.input.lane.layout, v.input.header)
}

func (v OpView) Bits(i int) uint64 { return scalarBits(v.layout, v.at(i, false)) }

func (v OpView) SetBits(i int, x uint64) { putScalarBits(v.layout, v.at(i, true), x) }

func (f OpFrame) SetBits(i int, x uint64) {
	if !f.call.live {
		panic("expired instruction frame")
	}
	r := &f.call.results[i]
	putScalarBits(r.layout, r.raw, x)
	r.ready = true
}

func (v OpView) Complex(i int) complex128 {
	raw := v.at(i, false)
	switch v.layout.Primitive {
	case types.PrimitiveComplex64:
		return complex(float64(math.Float32frombits(binary.LittleEndian.Uint32(raw))), float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[4:]))))
	case types.PrimitiveComplex128:
		return complex(math.Float64frombits(binary.LittleEndian.Uint64(raw)), math.Float64frombits(binary.LittleEndian.Uint64(raw[8:])))
	}
	panic("expected complex")
}

func putComplex(layout *preparedValueLayout, raw []byte, x complex128) {
	switch layout.Primitive {
	case types.PrimitiveComplex64:
		binary.LittleEndian.PutUint32(raw, math.Float32bits(float32(real(x))))
		binary.LittleEndian.PutUint32(raw[4:], math.Float32bits(float32(imag(x))))
	case types.PrimitiveComplex128:
		binary.LittleEndian.PutUint64(raw, math.Float64bits(real(x)))
		binary.LittleEndian.PutUint64(raw[8:], math.Float64bits(imag(x)))
	default:
		panic("expected complex")
	}
}

func (v OpView) SetComplex(i int, x complex128) { putComplex(v.layout, v.at(i, true), x) }

func (f OpFrame) SetComplex(i int, x complex128) {
	if !f.call.live {
		panic("expired instruction frame")
	}
	r := &f.call.results[i]
	putComplex(r.layout, r.raw, x)
	r.ready = true
}

// CopyFrom transfers one complete typed value. Nested references keep their
// descriptors and the VM applies the write barrier before releasing the borrow.
func (v OpView) CopyFrom(dst int, src OpView, index int) {
	if v.call != src.call || !v.typ.Equal(src.typ) || v.layout.Fingerprint != src.layout.Fingerprint {
		panic("instruction copy type mismatch")
	}
	copy(v.at(dst, true), src.at(index, false))
}

func (f OpFrame) SetFrom(result int, src OpView, index int) {
	r := &f.call.results[result]
	if src.call != f.call || !r.typ.Equal(src.typ) || r.layout.Fingerprint != src.layout.Fingerprint {
		panic("instruction result type mismatch")
	}
	copy(r.raw, src.at(index, false))
	r.ready = true
}

func (f OpFrame) CopyResult(result, input int) {
	v := f.View(input)
	r := &f.call.results[result]
	if len(v.fields) != 0 || !r.typ.Equal(v.input.lane.typ) || len(r.raw) != len(v.input.header) {
		panic("invalid instruction result copy")
	}
	copy(r.raw, v.input.header)
	r.ready = true
}

func (f OpFrame) IsNil(i int) bool { return f.View(i).input.nilValue }

func (v OpView) IsNil(i int) bool {
	raw := v.at(i, false)
	switch v.layout.Shape {
	case types.Any, types.Interface:
		return binary.LittleEndian.Uint32(raw[4:]) == 0
	case types.Slice, types.Pointer, types.Map, types.Function, types.Waitable:
		return binary.LittleEndian.Uint64(raw) == 0
	}
	panic("expected nullable operand")
}

func (v OpView) Same(i int, w OpView, j int) bool {
	if v.call != w.call || !v.typ.Equal(w.typ) || v.layout.Shape != types.Pointer && v.layout.Shape != types.Waitable {
		panic("expected comparable reference operands")
	}
	return bytes.Equal(v.at(i, false), w.at(j, false))
}

func (v OpView) SameDynamicType(i int, w OpView, j int) bool {
	if v.call != w.call || len(v.layout.Dynamics) == 0 || v.layout.Shape != types.Interface && v.layout.Shape != types.Any || w.layout.Shape != types.Interface && w.layout.Shape != types.Any {
		panic("expected interfaces")
	}
	return binary.LittleEndian.Uint32(v.at(i, false)) == binary.LittleEndian.Uint32(w.at(j, false))
}
