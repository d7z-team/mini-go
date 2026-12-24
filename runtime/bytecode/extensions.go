package bytecode

import (
	"fmt"
	"slices"
	"strings"
)

// Extensions combines optional built-in operations and versioned library instruction keys.
type Extensions struct {
	keys  string // sorted NUL-separated keys keep queries comparable for interning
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
	set.keys = combineKeys(set.keys, other.keys, keyUnion)
	return set
}

func (set Extensions) Intersection(other Extensions) Extensions {
	for i := range set.words {
		set.words[i] &= other.words[i]
	}
	set.keys = combineKeys(set.keys, other.keys, keyIntersection)
	return set
}

func (set Extensions) difference(other Extensions) Extensions {
	for i := range set.words {
		set.words[i] &^= other.words[i]
	}
	set.keys = combineKeys(set.keys, other.keys, keyDifference)
	return set
}

func (set Extensions) Empty() bool { return set == Extensions{} }

type keyOperation uint8

const (
	keyUnion keyOperation = iota
	keyIntersection
	keyDifference
)

func combineKeys(a, b string, op keyOperation) string {
	if a == b {
		if op != keyDifference {
			return a
		}
		return ""
	}
	if b == "" {
		if op != keyIntersection {
			return a
		}
		return ""
	}
	if a == "" {
		if op == keyUnion {
			return b
		}
		return ""
	}
	var out strings.Builder
	for a != "" || b != "" {
		x, ax, _ := strings.Cut(a, "\x00")
		y, by, _ := strings.Cut(b, "\x00")
		var key string
		switch {
		case x == y:
			if op != keyDifference {
				key = x
			}
			a, b = ax, by
		case b == "" || a != "" && x < y:
			if op != keyIntersection {
				key = x
			}
			a = ax
		default:
			if op == keyUnion {
				key = y
			}
			b = by
		}
		if key != "" {
			if out.Len() != 0 {
				out.WriteByte(0)
			}
			out.WriteString(key)
		}
	}
	return out.String()
}

func ParseExtensions(names []string) (Extensions, error) {
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	return OperationExtensions(slices.Compact(sorted))
}

func (set Extensions) Names() []string {
	var names []string
	if set.keys != "" {
		names = strings.Split(set.keys, "\x00")
	}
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
	var external []string
	for i, name := range ops {
		if i > 0 && ops[i-1] >= name {
			return Extensions{}, fmt.Errorf("invalid optional operation set at %q", name)
		}
		if op, ok := ParseOpcode(name); ok && opcodeSpecs[op-1].Extension != "" {
			set = set.Union(optionalBit(op))
		} else if _, _, ok := SplitInstructionKey(name); ok {
			external = append(external, name)
		} else {
			return Extensions{}, fmt.Errorf("unknown optional operation %q", name)
		}
	}
	set.keys = strings.Join(external, "\x00")
	return set, nil
}
