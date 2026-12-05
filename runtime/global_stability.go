package runtime

import (
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// Facts belong to the validated prepared graph. Executable.Artifact contains
// declarations only; the low-level instruction bodies live in Functions.
func prepareStableGlobals(modules map[string]*executable, entries []ir.Entry) {
	stable := make(map[string]map[string]bool, len(modules))
	for path, module := range modules {
		stable[path] = make(map[string]bool, len(module.Artifact.Globals))
		for _, global := range module.Artifact.Globals {
			shape := types.View(&module.Artifact.TypeTable, global.Type).Underlying()
			if shape.Kind == types.Slice || shape.Kind == types.Primitive && shape.Primitive >= types.PrimitiveBool && shape.Primitive <= types.PrimitiveFloat64 {
				stable[path][global.ID] = true
			}
		}
	}
	escape := func(module string, address ir.AddressPayload) {
		id := address.Global
		if address.Kind == "export" {
			if owner := modules[address.ModulePath]; owner != nil {
				if export, ok := owner.Exports[address.Export]; ok && export.Kind == "global" {
					module, id = address.ModulePath, export.ID
				}
			}
		}
		if address.Kind != "global" && address.Kind != "export" {
			return
		}
		// Indexing a slice resolves to its backing storage, never its header.
		if len(address.Path) > 0 && address.Path[0].Kind == "index" {
			if owner := modules[module]; owner != nil {
				if index, found := owner.Globals[id]; found && types.View(&owner.Artifact.TypeTable, owner.Artifact.Globals[index].Type).Underlying().Kind == types.Slice {
					return
				}
			}
		}
		delete(stable[module], id)
	}
	calledInit := make(map[string]bool)
	for _, entry := range entries {
		if entry.FunctionID == moduleInitFunctionID {
			calledInit[entry.ModulePath] = true
		}
	}
	for path, module := range modules {
		for _, export := range module.Exports {
			if export.Kind == "function" && export.ID == moduleInitFunctionID {
				calledInit[path] = true
			}
		}
		for _, fn := range module.FunctionOrder {
			for _, inst := range fn.Instructions {
				switch inst.op {
				case preparedAddressOf:
					escape(path, *inst.address)
				case preparedMakeClosure:
					for _, capture := range inst.closure.Captures {
						escape(path, capture)
					}
					if inst.closure.Function == moduleInitFunctionID {
						target := inst.closure.ModulePath
						if target == "" {
							target = path
						}
						calledInit[target] = true
					}
				case preparedCallDirect, preparedTailCallDirect, preparedSpawn:
					if inst.call.Function == moduleInitFunctionID {
						target := inst.call.ModulePath
						if target == "" {
							target = path
						}
						calledInit[target] = true
					}
				}
			}
		}
	}
	for path, module := range modules {
		for _, fn := range module.FunctionOrder {
			if fn.Decl.ID == moduleInitFunctionID && !calledInit[path] {
				continue
			}
			for _, inst := range fn.Instructions {
				if inst.op == preparedStoreGlobal {
					delete(stable[path], inst.global.Global)
				}
			}
		}
		module.StableGlobals = stable[path]
		for _, fn := range module.FunctionOrder {
			changed := false
			for i := range fn.Instructions {
				inst := &fn.Instructions[i]
				if inst.op != preparedLoadGlobal || !stable[path][inst.global.Global] {
					continue
				}
				inst.private = true
				inst.effects &^= ir.EffectAllocate | ir.EffectTrap
				changed = true
			}
			if changed {
				fn.prepareOperations()
			}
		}
	}
}
