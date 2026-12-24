package runtime

import (
	"fmt"
	"slices"
	"sort"

	"github.com/d7z-team/mini-go/compiler/types"
)

func buildPatchPlan(current *instanceRevision, next *Program) (*PatchPlan, error) {
	if current == nil || current.code == nil || next == nil || next.code == nil {
		return nil, PatchError{Code: "invalid_program", Message: "current and target programs are required"}
	}
	if current.code.image.Hash == next.code.image.Hash && current.symbolsHash() == next.SymbolsHash() {
		return nil, PatchError{Code: "unchanged", Message: "target program is already current"}
	}
	if current.code.image.Hash == next.code.image.Hash {
		return &PatchPlan{base: &Program{code: current.code, symbols: current.symbols}, baseHash: current.code.image.Hash, target: next}, nil
	}
	previous := current.code.instructions
	for _, spec := range next.code.instructions {
		if current.owner != nil {
			if _, err := current.owner.instructions.handler(spec); err != nil {
				return nil, err
			}
		}
		// Both revisions store one spec per key in lexical order.
		for len(previous) > 0 && previous[0].Key < spec.Key {
			previous = previous[1:]
		}
		if len(previous) > 0 && previous[0].Key == spec.Key && previous[0] != spec {
			return nil, PatchError{Code: "instruction_mismatch", Message: "instruction contract changed: " + spec.Key}
		}
	}
	if current.code.image.Root != next.code.image.Root {
		return nil, PatchError{Code: "root_changed", Message: "root module changed"}
	}
	if !slices.Equal(current.code.image.Target.Tags, next.code.image.Target.Tags) {
		return nil, PatchError{Code: "target_changed", Message: "build target changed"}
	}
	for key, old := range current.code.genericTypes {
		candidate := next.code.genericTypes[key]
		if candidate == nil || old.Hash != candidate.Hash && !sameGenericType(old, candidate, key) {
			return nil, PatchError{Code: "type_shape_changed", Message: fmt.Sprintf("generic declaration %s.%s changed shape", key.ModulePath, key.DeclID)}
		}
	}
	changed := make([]string, 0, len(next.code.modules))
	for path, newModule := range next.code.modules {
		oldModule := current.code.modules[path]
		if oldModule != nil && oldModule.Hash == newModule.Hash {
			continue
		}
		changed = append(changed, path)
		if oldModule == nil {
			continue
		}
		for name, old := range oldModule.Types {
			candidate, exists := newModule.Types[name]
			if !exists {
				continue
			}
			before, after := old.Underlying, candidate.Underlying
			if old.Alias {
				before = old.AliasTarget
			}
			if candidate.Alias {
				after = candidate.AliasTarget
			}
			// Existing values retain their field metadata along with their slots.
			if old.Alias != candidate.Alias ||
				types.FormatWithTable(&oldModule.Artifact.TypeTable, before) != types.FormatWithTable(&newModule.Artifact.TypeTable, after) {
				return nil, PatchError{Code: "type_shape_changed", Message: fmt.Sprintf("named declaration %s.%s changed shape", path, name)}
			}
		}
	}
	for path := range current.code.modules {
		if _, exists := next.code.modules[path]; !exists {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return &PatchPlan{
		base:           &Program{code: current.code, symbols: current.symbols},
		baseHash:       current.code.image.Hash,
		target:         next,
		changedModules: changed,
	}, nil
}
