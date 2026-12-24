package bytecode

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type (
	capabilityPredicate struct{ yes, no Extensions }
	capabilityFacts     struct {
		known      Extensions
		predicates map[Operand]capabilityPredicate
	}
)

const (
	maxOperationSets    = 1 << 16
	maxOperationMembers = 1 << 20
)

// GuardError identifies the first unproven operation at a logical PC.
type GuardError struct {
	Module, Function     string
	PC                   int
	Missing              []string
	Target               string
	calleeModule, callee string
	Via                  []string
}

func (e *GuardError) Error() string {
	path := e.Target
	if len(e.Via) > 0 {
		path = strings.Join(e.Via, " -> ")
	}
	return fmt.Sprintf("%s.%s instruction %d requires guard for %v (%s)", e.Module, e.Function, e.PC, e.Missing, path)
}

// ValidatePackageAssembly checks full frozen code before backend preparation.
func ValidatePackageAssembly(packages map[string]Package, entries []Entry) error {
	modules := make(map[string]*Artifact, len(packages))
	for path, p := range packages {
		if p.data == nil {
			return errors.New("missing package")
		}
		modules[path] = &p.data.artifact
	}
	return ValidateAssembly(modules, entries)
}

// ValidateAssembly checks entry assumptions after artifact operand and reference validation.
func ValidateAssembly(modules map[string]*Artifact, entries []Entry) error {
	type target struct{ module, id string }
	needs := map[target]Extensions{}
	exports := map[target]Extensions{}
	contracts := map[string]string{}
	var sets, members int
	moduleOrder := slices.Sorted(maps.Keys(modules))
	for _, module := range moduleOrder {
		a := modules[module]
		for _, c := range a.Instructions {
			if old := contracts[c.Key]; old != "" && old != c.Fingerprint {
				return fmt.Errorf("conflicting instruction contract %s", c.Key)
			}
			contracts[c.Key] = c.Fingerprint
			if len(contracts) > 4096 {
				return errors.New("instruction contract limit exceeded")
			}
			if len(entries) != 0 {
				owner, _, _ := SplitInstructionKey(c.Key)
				def := modules[owner]
				if def == nil {
					return fmt.Errorf("missing instruction package %s", owner)
				}
				i, ok := slices.BinarySearchFunc(def.Instructions, c.Key, func(c InstructionContract, k string) int { return strings.Compare(c.Key, k) })
				if !ok || def.Instructions[i].Fingerprint != c.Fingerprint {
					return fmt.Errorf("missing matching definition for %s", c.Key)
				}
			}
		}
		for _, fn := range a.Functions {
			members += len(fn.RequiredOps)
			if fn.Code != nil {
				sets += len(fn.Code.Descriptors.OpSet)
				for _, set := range fn.Code.Descriptors.OpSet {
					members += len(set.Ops)
					if err := ValidateOperationSet(set.Ops); err != nil {
						return err
					}
				}
			}
			if sets > maxOperationSets || members > maxOperationMembers {
				return errors.New("operation set limit exceeded")
			}
			set, err := OperationExtensions(fn.RequiredOps)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", module, fn.ID, err)
			}
			if !set.Empty() {
				if fn.ID == "fn.init" {
					return fmt.Errorf("package initializer %s requires optional instructions", module)
				}
				needs[target{module, fn.ID}] = set
			}
		}
		for _, e := range a.Exports {
			if v := needs[target{module, e.ID}]; !v.Empty() {
				exports[target{module, e.Name}] = v
			}
		}
	}
	for _, e := range entries {
		if !needs[target{e.ModulePath, e.FunctionID}].Empty() {
			return fmt.Errorf("entry %s requires optional operations", e.Name)
		}
	}
	for _, module := range moduleOrder {
		a := modules[module]
		for _, t := range a.TypeTable.Nodes {
			for _, m := range t.Methods {
				owner := m.ModulePath
				if owner == "" {
					owner = module
				}
				if !needs[target{owner, m.FunctionID}].Empty() {
					return fmt.Errorf("method %s requires optional operations", m.Name)
				}
			}
		}
		for _, fn := range a.Functions {
			if fn.Code == nil {
				continue
			}
			var demands map[int]Extensions
			for pc, inst := range fn.Code.Instructions {
				var required Extensions
				switch inst.Op {
				case OpExtension:
					key := a.Instructions[fn.Code.Descriptors.Extension[inst.Descriptor].Index].Key
					required = Extensions{keys: key}
				case OpCallDirect, OpTailCallDirect, OpSpawn:
					call := fn.Code.Descriptors.Call[inst.Descriptor]
					owner := call.ModulePath
					if owner == "" {
						owner = module
					}
					required = needs[target{owner, call.Function}]
					if inst.Op == OpSpawn && !required.Empty() {
						return fmt.Errorf("guarded spawn %s", call.Function)
					}
				case OpMakeClosure:
					capture := fn.Code.Descriptors.Closure[inst.Descriptor]
					owner := capture.ModulePath
					if owner == "" {
						owner = module
					}
					if !needs[target{owner, capture.Function}].Empty() {
						return fmt.Errorf("%s.%s references guarded function %s", module, fn.ID, capture.Function)
					}
				case OpLoadExport:
					e := fn.Code.Descriptors.Export[inst.Descriptor]
					if !exports[target{e.ModulePath, e.Export}].Empty() {
						return fmt.Errorf("guarded function value %s.%s", e.ModulePath, e.Export)
					}
				default:
					if spec, ok := OpcodeSpecFor(inst.Op); ok && spec.Extension != "" {
						required = optionalBit(inst.Op)
					}
				}
				if !required.Empty() {
					if demands == nil {
						demands = map[int]Extensions{}
					}
					demands[pc] = required
				}
			}
			if len(demands) > 0 {
				if err := verifyCapabilityFlow(&fn, needs[target{module, fn.ID}], demands); err != nil {
					var guard *GuardError
					if errors.As(err, &guard) {
						guard.Module = module
						if guard.callee != "" {
							owner := guard.calleeModule
							if owner == "" {
								owner = module
							}
							guard.Via = assemblyRequirementPath(modules, owner, guard.callee, guard.Missing[0])
						}
						return guard
					}
					return fmt.Errorf("%s.%s: %w", module, fn.ID, err)
				}
			}
		}
	}
	return nil
}

// Build an introduction chain only on diagnostic paths. The predecessor index
// keeps recursive call graphs finite and prefers the shortest explanation.
func assemblyRequirementPath(modules map[string]*Artifact, module, id, op string) []string {
	type name struct{ module, id string }
	type node struct {
		name
		parent int
	}
	root := name{module, id}
	queue := []node{{root, -1}}
	seen := map[name]bool{root: true}
	index := map[name]*Function{}
	for path, a := range modules {
		for j := range a.Functions {
			f := &a.Functions[j]
			if f.Code != nil && slices.Contains(f.RequiredOps, op) {
				index[name{path, f.ID}] = f
			}
		}
	}
	for i := 0; i < len(queue); i++ {
		at := queue[i]
		fn := index[at.name]
		if fn == nil {
			continue
		}
		for _, word := range fn.Code.Instructions {
			if word.Op.String() == op || word.Op == OpExtension && modules[at.module].Instructions[fn.Code.Descriptors.Extension[word.Descriptor].Index].Key == op {
				chain := []string{op}
				for n := i; n >= 0; n = queue[n].parent {
					chain = append(chain, queue[n].module+"."+queue[n].id)
				}
				slices.Reverse(chain)
				return chain
			}
			if word.Op == OpCallDirect || word.Op == OpTailCallDirect {
				c := fn.Code.Descriptors.Call[word.Descriptor]
				owner := c.ModulePath
				if owner == "" {
					owner = at.module
				}
				next := name{owner, c.Function}
				if !seen[next] {
					seen[next] = true
					queue = append(queue, node{next, i})
				}
			}
		}
	}
	return []string{module + "." + id, op}
}

// Analysis runs only for bodies containing constrained instructions or calls.
// Each merge can only lose facts. A block reached from two branches retains their intersection.
func verifyCapabilityFlow(fn *Function, entry Extensions, demands map[int]Extensions) error {
	code := fn.Code
	locals := map[string]Operand{}
	for i, v := range fn.Locals {
		locals[v.ID] = Operand{Kind: OperandLocal, Index: uint32(i)}
	}
	escaped := map[Operand]bool{}
	for _, p := range code.Descriptors.Address {
		if p.Kind == "local" {
			escaped[locals[p.Local]] = true
		}
	}
	for _, p := range code.Descriptors.Closure {
		for _, c := range p.Captures {
			if c.Kind == "local" {
				escaped[locals[c.Local]] = true
			}
		}
	}
	for _, d := range code.Descriptors.TypeDispatch {
		if key, ok := locals[d.DefaultLocal]; ok {
			escaped[key] = true
		}
		for _, c := range d.Cases {
			if key, ok := locals[c.Binding]; ok {
				escaped[key] = true
			}
		}
	}
	for _, s := range code.Descriptors.Select {
		escaped[locals[s.Index]] = true
		for _, c := range s.Cases {
			if key, ok := locals[c.Value]; ok {
				escaped[key] = true
			}
			if key, ok := locals[c.OK]; ok {
				escaped[key] = true
			}
		}
	}
	states := map[int]capabilityFacts{}
	queue := []int{}
	queued := map[int]bool{}
	merge := func(pc int, in capabilityFacts) {
		if pc >= len(code.Instructions) {
			return
		}
		current, seen := states[pc]
		changed := !seen
		if !seen {
			current = capabilityFacts{in.known, maps.Clone(in.predicates)}
		} else {
			known := current.known.Intersection(in.known)
			changed = known != current.known
			current.known = known
			for k, v := range current.predicates {
				other := in.predicates[k]
				p := capabilityPredicate{v.yes.Intersection(other.yes), v.no.Intersection(other.no)}
				if p != v {
					changed = true
				}
				if p == (capabilityPredicate{}) {
					delete(current.predicates, k)
				} else {
					current.predicates[k] = p
				}
			}
		}
		if changed {
			states[pc] = current
			if !queued[pc] {
				queued[pc] = true
				queue = append(queue, pc)
			}
		}
	}
	merge(0, capabilityFacts{entry, map[Operand]capabilityPredicate{}})
	work := 0
	for len(queue) > 0 {
		pc := queue[0]
		queue = queue[1:]
		delete(queued, pc)
		s := states[pc]
		work += 1 + len(s.predicates) + len(s.known.keys)/16
		if work > 1024*1024+64*len(code.Instructions) {
			return errors.New("capability verification work limit exceeded")
		}
		if missing := demands[pc].difference(s.known); !missing.Empty() {
			inst := code.Instructions[pc]
			failure := &GuardError{Function: fn.ID, PC: pc, Missing: missing.Names()}
			target := inst.Op.String()
			if inst.Op == OpExtension {
				target = failure.Missing[0]
			}
			if inst.Op == OpCallDirect || inst.Op == OpTailCallDirect {
				call := code.Descriptors.Call[inst.Descriptor]
				failure.calleeModule, failure.callee = call.ModulePath, call.Function
				target = call.Function
				if call.ModulePath != "" {
					target = call.ModulePath + "." + target
				}
			}
			failure.Target = target
			return failure
		}
		s.predicates = maps.Clone(s.predicates)
		inst := code.Instructions[pc]
		flow := code.Operands[inst.Operands]
		var pred capabilityPredicate
		if len(flow.Inputs) > 0 {
			pred = s.predicates[flow.Inputs[0]]
		}
		var produced capabilityPredicate
		switch inst.Op {
		case OpHasOps:
			produced.yes, _ = OperationExtensions(code.Descriptors.OpSet[inst.Descriptor].Ops)
		case OpUnary:
			if code.Descriptors.Operator[inst.Descriptor].Operator == "!" {
				produced = capabilityPredicate{pred.no, pred.yes}
			}
		case OpLoadLocal:
			produced = s.predicates[locals[code.Descriptors.Local[inst.Descriptor].Local]]
		case OpStoreLocal:
			key := locals[code.Descriptors.Local[inst.Descriptor].Local]
			delete(s.predicates, key)
			if !escaped[key] && pred != (capabilityPredicate{}) {
				s.predicates[key] = pred
			}
		}
		for _, i := range flow.ReleaseBefore {
			delete(s.predicates, Operand{Kind: OperandSlot, Index: i})
		}
		for _, i := range flow.Outputs {
			k := Operand{Kind: OperandSlot, Index: i}
			if i&LocalOutput != 0 {
				k = Operand{Kind: OperandLocal, Index: i &^ LocalOutput}
			}
			delete(s.predicates, k)
			if produced != (capabilityPredicate{}) && !escaped[k] {
				s.predicates[k] = produced
			}
		}
		for _, i := range flow.Release {
			delete(s.predicates, Operand{Kind: OperandSlot, Index: i})
		}
		switch inst.Op {
		case OpJump, OpJumpIf:
			jump := code.Descriptors.Jump[inst.Descriptor]
			if inst.Op == OpJump {
				merge(int(jump.Target), s)
				continue
			}
			if jump.Negate {
				pred.yes, pred.no = pred.no, pred.yes
			}
			merge(int(jump.Target), capabilityFacts{s.known.Union(pred.yes), s.predicates})
			s.known = s.known.Union(pred.no)
		case OpTypeDispatch:
			d := code.Descriptors.TypeDispatch[inst.Descriptor]
			merge(int(d.DefaultTarget), s)
			for _, c := range d.Cases {
				merge(int(c.Target), s)
			}
			continue
		case OpSwitchValue:
			d := code.Descriptors.SwitchValue[inst.Descriptor]
			merge(int(d.Default), s)
			for _, c := range d.Cases {
				merge(int(c.Target), s)
			}
			continue
		case OpReturn, OpPanic, OpTailCallDirect:
			continue
		}
		merge(pc+1, s)
	}
	return nil
}
