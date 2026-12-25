package bytecode

import (
	"errors"
	"fmt"
	"slices"
)

// Extensions is an immutable selection of versioned instruction keys.
type Extensions struct{ keys []string }

// ParseExtensions validates and deduplicates instruction keys in a host policy.
func ParseExtensions(names []string) (Extensions, error) {
	keys := slices.Clone(names)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if len(keys) != 0 {
		if err := ValidateOperationSet(keys); err != nil {
			return Extensions{}, err
		}
	}
	return Extensions{keys: keys}, nil
}

// Names returns the selected keys in lexical order.
func (set Extensions) Names() []string { return slices.Clone(set.keys) }

// Contains reports whether key is part of the selection.
func (set Extensions) Contains(key string) bool {
	_, found := slices.BinarySearch(set.keys, key)
	return found
}

// ValidateOperationSet checks the canonical, sorted keys of an image query.
func ValidateOperationSet(keys []string) error {
	if len(keys) == 0 {
		return errors.New("empty operation query")
	}
	for i, key := range keys {
		if _, _, valid := SplitInstructionKey(key); !valid || i > 0 && keys[i-1] >= key {
			return fmt.Errorf("invalid instruction query at %q", key)
		}
	}
	return nil
}
