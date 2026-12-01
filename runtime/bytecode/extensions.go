package bytecode

import (
	"fmt"
	"slices"
)

// Extensions is a set of optional operations in the current opcode catalogue.
type Extensions struct {
	words [(opcodeLimit + 63) / 64]uint64
}

func optionalBit(op Opcode) Extensions {
	var set Extensions
	set.words[op/64] = 1 << (op % 64)
	return set
}

func (set Extensions) Union(other Extensions) Extensions {
	for i := range set.words {
		set.words[i] |= other.words[i]
	}
	return set
}

func (set Extensions) Intersection(other Extensions) Extensions {
	for i := range set.words {
		set.words[i] &= other.words[i]
	}
	return set
}

func (set Extensions) difference(other Extensions) Extensions {
	for i := range set.words {
		set.words[i] &^= other.words[i]
	}
	return set
}

func (set Extensions) Empty() bool { return set == Extensions{} }

func ParseExtensions(names []string) (Extensions, error) {
	var set Extensions
	for _, name := range names {
		op, ok := ParseOpcode(name)
		if !ok || opcodeSpecs[op-1].Extension == "" {
			return Extensions{}, fmt.Errorf("unknown optional operation %q", name)
		}
		set = set.Union(optionalBit(op))
	}
	return set, nil
}

func (set Extensions) Names() []string {
	var names []string
	for i, spec := range opcodeSpecs {
		if spec.Extension != "" && !set.Intersection(optionalBit(Opcode(i+1))).Empty() {
			names = append(names, spec.Op)
		}
	}
	slices.Sort(names)
	return names
}

// OperationGroup returns the canonical optional operations in a source-level group.
func OperationGroup(name string) []string {
	if name != "Compute" {
		return nil
	}
	var names []string
	for _, op := range opcodeSpecs {
		if op.Category == "compute" && op.Extension != "" {
			names = append(names, op.Op)
		}
	}
	slices.Sort(names)
	return names
}

// ValidateOperationSet checks the canonical, sorted names in an image capability query.
func ValidateOperationSet(ops []string) error {
	_, err := OperationExtensions(ops)
	return err
}

// OperationExtensions decodes the canonical optional operation set in an image.
func OperationExtensions(ops []string) (Extensions, error) {
	var set Extensions
	for i, name := range ops {
		op, ok := ParseOpcode(name)
		if !ok {
			return Extensions{}, fmt.Errorf("unknown VM operation %q", name)
		}
		if opcodeSpecs[op-1].Extension == "" || i > 0 && ops[i-1] >= name {
			return Extensions{}, fmt.Errorf("invalid optional operation set at %q", name)
		}
		set = set.Union(optionalBit(op))
	}
	return set, nil
}
