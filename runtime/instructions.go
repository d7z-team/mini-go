package runtime

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// InstructionSpec is generated from a trusted source package, independently of
// the image requesting the instruction.
type InstructionSpec struct{ Key, Fingerprint string }

// InstructionBinding installs a synchronous native instruction.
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

// Both binding tables are immutable. Resolve them only when preparing a revision.
func (vm *vm) instructionHandler(spec InstructionSpec) (func(OpFrame), error) {
	binding, ok := vm.extraInstructions[spec.Key]
	if !ok {
		binding, ok = standardInstructions.bindings[spec.Key]
	}
	if !ok {
		return nil, nil
	}
	if binding.Spec != spec {
		return nil, PatchError{Code: "instruction_mismatch", Message: "instruction contract mismatch: " + spec.Key}
	}
	return binding.Execute, nil
}

func (vm *vm) bindInstructions(code *programCode, disabled ir.Extensions) ([]bool, []func(OpFrame), error) {
	handlers := make([]func(OpFrame), len(code.instructions))
	for i, spec := range code.instructions {
		handler, err := vm.instructionHandler(spec)
		if err != nil {
			return nil, nil, err
		}
		if !disabled.Contains(spec.Key) && !code.disabledExtensions.Contains(spec.Key) {
			handlers[i] = handler
		}
	}
	available := make([]bool, len(code.queries))
	for i, query := range code.queries {
		available[i] = true
		for _, id := range query {
			if handlers[id] == nil {
				available[i] = false
				break
			}
		}
	}
	return available, handlers, nil
}

type instructionPlan struct {
	id     int
	key    string
	inputs []instructionLane
}

type instructionLane struct {
	length          int
	item            vmType
	layout, element preparedValueLayout
}

// OpFrame borrows an instruction's inputs and results for the duration of Execute.
// Input and result indexes are zero-based and emitted by asm generate.
type OpFrame struct {
	call       *instructionCall
	generation uint64
}

type instructionCall struct {
	inputs     []instructionOperand
	results    []instructionResult
	stripes    []uint32
	generation uint64
}

type instructionOperand struct {
	lane             *instructionLane
	raw, data        []byte
	inline           [16]byte
	ref              guestRef
	entry            *managedObject
	offset           uint64
	length, capacity int
}

type instructionResult struct {
	typ         vmType
	layout      *preparedValueLayout
	raw         []byte
	inline      [16]byte
	reservation *managedReservation
	ready       bool
}

// Operand borrows one VM slot. Raw holds the value or descriptor. Data spans
// the actual elements, with the original capacity for slices. Aliases share
// storage. Strings are immutable. Never retain either range after Execute.
type Operand struct {
	Raw, Data        []byte
	Len, Cap, Stride int
	Elem             Layout
}

// Layout describes physical VM storage. Offset is relative to the root element.
type Layout struct {
	Offset, Stride int
	Type           types.TypeRef
	plan           *preparedStructLayout
}

// Field resolves a named field using this revision's physical layout.
func (l Layout) Field(name string) Layout {
	if l.plan != nil {
		if index, _, ok := l.plan.schema.field(name); ok {
			field := &l.plan.fields[index]
			return Layout{Offset: l.Offset + int(field.offset), Stride: int(field.layout.Stride), Type: field.typ.ref(), plan: field.layout.StructPlan}
		}
	}
	panic("unknown instruction field " + name)
}

func (f OpFrame) Input(i int) Operand {
	if f.call == nil || f.generation != f.call.generation {
		panic("expired instruction frame")
	}
	in := &f.call.inputs[i]
	elem := &in.lane.element
	stride := int(elem.Stride)
	return Operand{
		Raw: in.raw, Data: in.data, Len: in.length, Cap: in.capacity, Stride: stride,
		Elem: Layout{Stride: stride, Type: in.lane.item.ref(), plan: elem.StructPlan},
	}
}

// Result borrows a prepared result slot. Write a complete VM value before return.
func (f OpFrame) Result(i int) []byte {
	if f.call == nil || f.generation != f.call.generation {
		panic("expired instruction frame")
	}
	r := &f.call.results[i]
	r.ready = true
	return r.raw
}

func scalarKind(layout *preparedValueLayout) types.PrimitiveKind {
	if layout.Primitive != types.PrimitiveBool && (layout.NumericKind == types.NumericInvalid || layout.NumericKind == types.NumericComplex) {
		panic("expected scalar")
	}
	return layout.Primitive
}

// Bits reads a scalar input. Signed integers are sign-extended, floats keep
// their IEEE 754 bit patterns and booleans use 0 or 1.
func (f OpFrame) Bits(i int) uint64 {
	raw := f.Input(i).Raw
	kind := scalarKind(&f.call.inputs[i].lane.layout)
	if kind == types.PrimitiveFloat32 {
		return uint64(binary.LittleEndian.Uint32(raw))
	}
	return readRegisterBytes(raw, kind)
}

// SetBits writes a scalar result using the same representation as Bits.
func (f OpFrame) SetBits(i int, x uint64) {
	raw := f.Result(i)
	kind := scalarKind(f.call.results[i].layout)
	if kind == types.PrimitiveBool && x > 1 {
		panic("invalid boolean")
	}
	if kind == types.PrimitiveFloat32 {
		binary.LittleEndian.PutUint32(raw, uint32(x))
		return
	}
	writeRegisterBytes(raw, kind, x)
}
