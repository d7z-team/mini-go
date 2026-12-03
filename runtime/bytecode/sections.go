package bytecode

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

// Execution sections use a version byte, a ULEB128 record count and typed
// ULEB128 u32 fields. JSON carries canonical padded base64; decoded sections
// remain owned by the artifact and retain logical instruction indexes.
type (
	InstructionSection []MicroInstruction
	BlockSection       []BasicBlock
	OperandSection     []RegisterFlow
)

func encodeSection(data []byte) ([]byte, error) {
	return json.Marshal(base64.StdEncoding.EncodeToString(data))
}

type sectionReader struct {
	data []byte
	err  error
}

func decodeSection(raw []byte) (sectionReader, uint32, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return sectionReader{}, 0, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return sectionReader{}, 0, err
	}
	if strings.ContainsAny(text, "\r\n") {
		return sectionReader{}, 0, errors.New("binary section requires canonical base64")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil {
		return sectionReader{}, 0, err
	}
	return openSection(data)
}

func openSection(data []byte) (sectionReader, uint32, error) {
	if len(data) == 0 || data[0] != 1 {
		return sectionReader{}, 0, errors.New("invalid binary section version")
	}
	r := sectionReader{data: data[1:]}
	count := r.count(4)
	return r, count, r.err
}

func (r *sectionReader) word() uint32 {
	if r.err != nil {
		return 0
	}
	value, n := binary.Uvarint(r.data)
	if n <= 0 || n > 5 || value > math.MaxUint32 || n > 1 && r.data[n-1] == 0 {
		r.err = errors.New("invalid binary section u32")
		return 0
	}
	r.data = r.data[n:]
	return uint32(value)
}

func (r *sectionReader) count(words uint32) uint32 {
	count := r.word()
	if uint64(count)*uint64(words) > uint64(len(r.data)) {
		r.err = errors.New("binary section count exceeds remaining payload")
		return 0
	}
	return count
}

func (r *sectionReader) finish() error {
	if r.err != nil {
		return r.err
	}
	if len(r.data) != 0 {
		return errors.New("unexpected trailing binary section data")
	}
	return nil
}

func (section InstructionSection) MarshalJSON() ([]byte, error) {
	return encodeSection(section.encodeBinary())
}

func (section InstructionSection) encodeBinary() []byte {
	data := binary.AppendUvarint([]byte{1}, uint64(len(section)))
	for _, inst := range section {
		for _, word := range [...]uint32{uint32(inst.Op) | uint32(inst.Mode)<<16, inst.Descriptor, inst.Operands, inst.LogicalCost()} {
			data = binary.AppendUvarint(data, uint64(word))
		}
	}
	return data
}

func (section *InstructionSection) UnmarshalJSON(raw []byte) error {
	r, count, err := decodeSection(raw)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *InstructionSection) decodeBinary(data []byte) error {
	r, count, err := openSection(data)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *InstructionSection) readBinary(r sectionReader, count uint32) error {
	decoded := make(InstructionSection, count)
	for i := range decoded {
		word := r.word()
		decoded[i] = MicroInstruction{Op: Opcode(word & 0xffff), Mode: uint16(word >> 16), Descriptor: r.word(), Operands: r.word(), Cost: r.word()}
		if decoded[i].Cost == 0 {
			r.err = errors.New("instruction cost must be positive")
		}
	}
	if err := r.finish(); err != nil {
		return err
	}
	*section = decoded
	return nil
}

func (section BlockSection) MarshalJSON() ([]byte, error) {
	return encodeSection(section.encodeBinary())
}

func (section BlockSection) encodeBinary() []byte {
	data := binary.AppendUvarint([]byte{1}, uint64(len(section)))
	for _, block := range section {
		for _, word := range [...]uint32{block.First, block.Count, block.Fallthrough, block.Cost} {
			data = binary.AppendUvarint(data, uint64(word))
		}
	}
	return data
}

func (section *BlockSection) UnmarshalJSON(raw []byte) error {
	r, count, err := decodeSection(raw)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *BlockSection) decodeBinary(data []byte) error {
	r, count, err := openSection(data)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *BlockSection) readBinary(r sectionReader, count uint32) error {
	decoded := make(BlockSection, count)
	for i := range decoded {
		decoded[i] = BasicBlock{First: r.word(), Count: r.word(), Fallthrough: r.word(), Cost: r.word()}
	}
	if err := r.finish(); err != nil {
		return err
	}
	*section = decoded
	return nil
}

func (section OperandSection) MarshalJSON() ([]byte, error) {
	return encodeSection(section.encodeBinary())
}

func (section OperandSection) encodeBinary() []byte {
	data := binary.AppendUvarint([]byte{1}, uint64(len(section)))
	for _, flow := range section {
		data = binary.AppendUvarint(data, uint64(len(flow.Inputs)))
		for _, input := range flow.Inputs {
			data = binary.AppendUvarint(data, uint64(input.Kind))
			data = binary.AppendUvarint(data, uint64(input.Index))
		}
		for _, list := range [][]uint32{flow.Outputs, flow.Release, flow.ReleaseBefore} {
			data = binary.AppendUvarint(data, uint64(len(list)))
			for _, index := range list {
				data = binary.AppendUvarint(data, uint64(index))
			}
		}
	}
	return data
}

func (section *OperandSection) UnmarshalJSON(raw []byte) error {
	r, count, err := decodeSection(raw)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *OperandSection) decodeBinary(data []byte) error {
	r, count, err := openSection(data)
	if err != nil {
		return err
	}
	return section.readBinary(r, count)
}

func (section *OperandSection) readBinary(r sectionReader, count uint32) error {
	decoded := make(OperandSection, count)
	for i := range decoded {
		flow := &decoded[i]
		if count := r.count(2); count != 0 {
			flow.Inputs = make([]Operand, count)
			for i := range flow.Inputs {
				kind := r.word()
				if kind > math.MaxUint8 {
					r.err = errors.New("invalid binary operand kind")
				}
				flow.Inputs[i] = Operand{Kind: OperandKind(kind), Index: r.word()}
			}
		}
		for _, list := range []*[]uint32{&flow.Outputs, &flow.Release, &flow.ReleaseBefore} {
			if count := r.count(1); count != 0 {
				*list = make([]uint32, count)
				for i := range *list {
					(*list)[i] = r.word()
				}
			}
		}
	}
	if err := r.finish(); err != nil {
		return err
	}
	*section = decoded
	return nil
}
