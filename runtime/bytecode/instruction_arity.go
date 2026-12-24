package bytecode

import (
	"errors"
	"fmt"
)

func instructionPayload[T any](inst *Instruction) (T, error) {
	if value, ok := inst.Payload.(T); ok {
		return value, nil
	}
	var value T
	return value, fmt.Errorf("instruction payload %T does not match %T", inst.Payload, value)
}

func instructionArity(inst *Instruction, contracts []InstructionContract) (inputs, outputs int, err error) {
	if !IsKnownOpcode(inst.Op) {
		return 0, 0, fmt.Errorf("unknown opcode %q", inst.Op)
	}
	arity := &opcodeSpecs[int(inst.Op)-1].Arity
	switch arity.Kind {
	case "fixed":
		return arity.Inputs, arity.Outputs, nil
	case "payload":
	default:
		return 0, 0, fmt.Errorf("missing operand arity for %q", inst.Op)
	}
	switch inst.Op {
	case OpExtension:
		p, err := instructionPayload[ExtensionPayload](inst)
		if err != nil || uint64(p.Index) >= uint64(len(contracts)) {
			return 0, 0, errors.New("invalid extension descriptor")
		}
		c := contracts[p.Index]
		return len(c.Inputs), len(c.Outputs), nil
	case OpReflect:
		if d, ok := inst.operationContract(); ok {
			return d.ArgCount, d.ResultCount, nil
		}
		return 0, 0, errors.New("unknown reflection operation")
	case OpAppend:
		payload, err := instructionPayload[CountPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := payload.Count + 1
		return need, 1, nil
	case OpMakeSequence:
		payload, err := instructionPayload[MakeSequencePayload](inst)
		if err != nil {
			return 0, 0, err
		}
		return payload.ElementCount, 1, nil
	case OpMakeMap:
		payload, err := instructionPayload[MakeMapPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := payload.EntryCount * 2
		if payload.HasCapacity {
			need++
		}
		return need, 1, nil
	case OpMakeStruct:
		payload, err := instructionPayload[MakeStructPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := len(payload.Fields)
		return need, 1, nil
	case OpMakeSlice:
		payload, err := instructionPayload[MakeSlicePayload](inst)
		if err != nil {
			return 0, 0, err
		}
		if payload.HasCapacity {
			return 2, 1, nil
		}
		return 1, 1, nil
	case OpReturn:
		payload, err := instructionPayload[ReturnPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		return payload.ResultCount, 0, nil
	case OpCallValue:
		payload, err := instructionPayload[CallPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := payload.ArgCount + 1
		return need, payload.ResultCount, nil
	case OpCallDirect:
		payload, err := instructionPayload[CallPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		return payload.ArgCount, payload.ResultCount, nil
	case OpTailCallDirect:
		payload, err := instructionPayload[CallPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		return payload.ArgCount, 0, nil
	case OpCallInterface:
		payload, err := instructionPayload[CallInterfacePayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := payload.ArgCount + 1
		return need, payload.ResultCount, nil
	case OpSpawn:
		payload, err := instructionPayload[CallPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		need := payload.ArgCount + 1
		return need, 0, nil
	case OpCallImport:
		payload, err := instructionPayload[CallImportPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		d, ok := payload.contract()
		if !ok {
			return 0, 0, fmt.Errorf("unknown host import or signature %q", payload.Name)
		}
		return d.ArgCount, d.ResultCount, nil
	case OpMinMax:
		payload, err := instructionPayload[MinMaxPayload](inst)
		if err != nil {
			return 0, 0, err
		}
		return payload.ArgCount, 1, nil
	default:
		return 0, 0, fmt.Errorf("unknown opcode %q", inst.Op)
	}
}
