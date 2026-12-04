package bytecode

import (
	"errors"
	"fmt"
	"sort"
)

// ControlFlow is the decoded graph shared by allocation, validation and loading.
// Every range and branch target uses the same executable instruction index.
type ControlFlow struct {
	Blocks []ControlBlock
}

type ControlBlock struct {
	First, End int
	Successors []int
}

func AnalyzeControlFlow(code *MicroCode) (*ControlFlow, error) {
	if code == nil {
		return nil, errors.New("missing microcode")
	}
	count := len(code.Instructions)
	leaders := map[int]bool{0: true}
	targets := make(map[int][]uint32)
	terminal := make(map[int]bool)
	for pc, instruction := range code.Instructions {
		switch instruction.Op {
		case OpJump, OpJumpIf, OpTypeDispatch, OpSwitchValue:
			payload, err := code.Descriptors.Payload(instruction.Op, instruction.Descriptor)
			if err != nil {
				return nil, err
			}
			switch p := payload.(type) {
			case JumpPayload:
				targets[pc] = []uint32{p.Target}
				terminal[pc] = instruction.Op == OpJump
			case TypeDispatchPayload:
				targets[pc] = append(targets[pc], p.DefaultTarget)
				for _, c := range p.Cases {
					targets[pc] = append(targets[pc], c.Target)
				}
				terminal[pc] = true
			case SwitchValuePayload:
				targets[pc] = append(targets[pc], p.Default)
				for _, c := range p.Cases {
					targets[pc] = append(targets[pc], c.Target)
				}
				terminal[pc] = true
			}
		case OpReturn, OpPanic, OpTailCallDirect:
			terminal[pc] = true
		default:
			continue
		}
		if pc+1 < count {
			leaders[pc+1] = true
		}
		for _, target := range targets[pc] {
			if uint64(target) > uint64(count) {
				return nil, fmt.Errorf("instruction %d: branch target %d outside function", pc, target)
			}
			if int(target) < count {
				leaders[int(target)] = true
			}
		}
	}
	starts := make([]int, 0, len(leaders))
	for pc := range leaders {
		if pc < count {
			starts = append(starts, pc)
		}
	}
	sort.Ints(starts)
	graph := &ControlFlow{}
	owners := make([]int, count)
	for i, first := range starts {
		end := count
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
		last := block.End - 1
		if !terminal[last] && i+1 < len(graph.Blocks) {
			block.Successors = append(block.Successors, i+1)
		}
		for _, target := range targets[last] {
			if int(target) < count {
				block.Successors = append(block.Successors, owners[target])
			}
		}
	}
	return graph, nil
}

func (graph *ControlFlow) ExecutableBlocks(code *MicroCode) []BasicBlock {
	out := make([]BasicBlock, len(graph.Blocks))
	for i, block := range graph.Blocks {
		p := BasicBlock{First: uint32(block.First), Count: uint32(block.End - block.First), Fallthrough: NoBlock}
		for pc := block.First; pc < block.End; pc++ {
			p.Cost += code.Instructions[pc].LogicalCost()
		}
		last := code.Instructions[block.End-1].Op
		if i+1 < len(graph.Blocks) && last != OpJump && last != OpReturn && last != OpPanic && last != OpTailCallDirect && last != OpTypeDispatch && last != OpSwitchValue {
			p.Fallthrough = uint32(i + 1)
		}
		out[i] = p
	}
	return out
}
