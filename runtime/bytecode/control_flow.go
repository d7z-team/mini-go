package bytecode

import (
	"errors"
	"fmt"
	"sort"
)

// ControlFlow is the decoded graph used by allocation, validation and loading.
// Ranges and successors use wire PCs. Executable maps omit labels.
type ControlFlow struct {
	Labels           map[string]int
	WireToExecutable []int
	Blocks           []ControlBlock
}

// ControlBlock is a half-open wire instruction range with successor block indexes.
type ControlBlock struct {
	First, End int
	Successors []int
}

// AnalyzeControlFlow decodes the control graph and validates branch labels.
func AnalyzeControlFlow(code *MicroCode) (*ControlFlow, error) {
	if code == nil {
		return nil, errors.New("missing microcode")
	}
	operations := code.Instructions
	graph := &ControlFlow{Labels: make(map[string]int), WireToExecutable: make([]int, len(operations)+1)}
	leaders := map[int]bool{0: true}
	executable := 0
	for pc, inst := range operations {
		graph.WireToExecutable[pc] = executable
		if inst.Op == OpLabel {
			payload, err := code.Descriptors.Payload(inst.Op, inst.Descriptor)
			if err != nil {
				return nil, err
			}
			name := payload.(LabelPayload).Label
			if _, found := graph.Labels[name]; found {
				return nil, fmt.Errorf("duplicate label %q", name)
			}
			graph.Labels[name] = pc
			leaders[pc] = true
		} else {
			executable++
		}
		switch inst.Op {
		case OpJump, OpJumpIf, OpTypeDispatch, OpReturn, OpPanic, OpTailCallDirect:
			if pc+1 < len(operations) {
				leaders[pc+1] = true
			}
		}
	}
	graph.WireToExecutable[len(operations)] = executable
	starts := make([]int, 0, len(leaders))
	for pc := range leaders {
		if pc < len(operations) {
			starts = append(starts, pc)
		}
	}
	sort.Ints(starts)
	owners := make([]int, len(operations))
	for i, first := range starts {
		end := len(operations)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		graph.Blocks = append(graph.Blocks, ControlBlock{First: first, End: end})
		for pc := first; pc < end; pc++ {
			owners[pc] = i
		}
	}
	for i := range graph.Blocks {
		block := &graph.Blocks[i]
		inst := operations[block.End-1]
		fallsThrough := true
		var targets []string
		switch inst.Op {
		case OpJump, OpJumpIf:
			payload, err := code.Descriptors.Payload(inst.Op, inst.Descriptor)
			if err != nil {
				return nil, err
			}
			targets = []string{payload.(JumpPayload).Label}
			fallsThrough = inst.Op == OpJumpIf
		case OpTypeDispatch:
			payload, err := code.Descriptors.Payload(inst.Op, inst.Descriptor)
			if err != nil {
				return nil, err
			}
			p := payload.(TypeDispatchPayload)
			targets = append(targets, p.Default)
			for _, c := range p.Cases {
				targets = append(targets, c.Label)
			}
			fallsThrough = false
		case OpReturn, OpPanic, OpTailCallDirect:
			fallsThrough = false
		}
		if fallsThrough && i+1 < len(graph.Blocks) {
			block.Successors = append(block.Successors, i+1)
		}
		for _, name := range targets {
			pc, found := graph.Labels[name]
			if !found {
				return nil, fmt.Errorf("branch target %q not found", name)
			}
			block.Successors = append(block.Successors, owners[pc])
		}
	}
	return graph, nil
}

// ExecutableBlocks projects the graph after register allocation without decoding
// descriptors again. Costs are read from the final instruction stream.
func (graph *ControlFlow) ExecutableBlocks(code *MicroCode) []BasicBlock {
	var out []BasicBlock
	for i, block := range graph.Blocks {
		first, end := graph.WireToExecutable[block.First], graph.WireToExecutable[block.End]
		if first == end {
			continue
		}
		p := BasicBlock{First: uint32(first), Count: uint32(end - first), Fallthrough: NoBlock}
		for pc := block.First; pc < block.End; pc++ {
			if code.Instructions[pc].Op != OpLabel {
				p.Cost += code.Instructions[pc].LogicalCost()
			}
		}
		last := code.Instructions[block.End-1].Op
		if i+1 < len(graph.Blocks) && last != OpJump && last != OpReturn && last != OpPanic && last != OpTailCallDirect && last != OpTypeDispatch {
			p.Fallthrough = uint32(len(out) + 1)
		}
		out = append(out, p)
	}
	if len(out) > 0 && out[len(out)-1].Fallthrough >= uint32(len(out)) {
		out[len(out)-1].Fallthrough = NoBlock
	}
	return out
}
