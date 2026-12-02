package bytecode

// Effects describes observable exits and shared state used by an operation.
// Typed preparation can discharge allocation and trap effects for known lanes.
type Effects uint16

const (
	EffectTrap Effects = 1 << iota
	EffectAllocate
	EffectReadShared
	EffectWriteShared
	EffectCall
	EffectSuspend
	EffectHost
	EffectControl
)

// OpcodeEffects returns the conservative effects before typed preparation.
func OpcodeEffects(op Opcode) Effects {
	switch op {
	case OpLabel, OpJump, OpJumpIf, OpPop, OpHasOps:
		return 0
	case OpConst, OpZero, OpUnary, OpBinary, OpMinMax, OpConvert,
		OpLoadLocal, OpStoreLocal, OpGetPath, OpLoadField, OpLoadIndex,
		OpLen, OpCap, OpStringRuneAt, OpStringNextRuneIndex, OpReinterpret:
		return EffectTrap | EffectAllocate
	case OpLoadGlobal, OpLoadUpvalue, OpLoadIndirect, OpLoadIndexOK, OpMapKeys:
		return EffectTrap | EffectAllocate | EffectReadShared
	case OpStoreGlobal, OpStoreUpvalue, OpStoreIndirect, OpStoreField, OpStoreIndex,
		OpAppend, OpDelete, OpClear, OpCopy, OpMapIterInit, OpMapIterNext, OpMapIterClose:
		return EffectTrap | EffectAllocate | EffectWriteShared
	case OpWaitableSend, OpWaitableRecv, OpWaitableRecvOK, OpSelect:
		return EffectTrap | EffectWriteShared | EffectSuspend | EffectControl
	case OpWaitableCanRecv, OpWaitableCanSend:
		return EffectTrap | EffectReadShared | EffectControl
	case OpWaitableTryRecv, OpWaitableTrySend, OpWaitableClose,
		OpTimerArm, OpTimerDisarm, OpMutexTryLock, OpMutexUnlock:
		return EffectTrap | EffectWriteShared | EffectControl
	case OpMutexLock:
		return EffectTrap | EffectWriteShared | EffectSuspend | EffectControl
	case OpCallDirect, OpTailCallDirect, OpCallValue, OpCallInterface, OpDeferPush,
		OpSpawn, OpInitModule, OpLoadExport, OpReturn, OpPanic, OpRecover:
		return EffectTrap | EffectAllocate | EffectCall
	case OpCallImport:
		return EffectTrap | EffectAllocate | EffectSuspend | EffectHost
	case OpReflect:
		return EffectTrap | EffectAllocate | EffectReadShared | EffectWriteShared | EffectCall | EffectSuspend | EffectControl
	default:
		return EffectTrap | EffectAllocate
	}
}

// Effects refines the opcode's effects with the selected operation contract.
func (inst Instruction) Effects() Effects {
	effects := OpcodeEffects(inst.Op)
	if d, ok := inst.operationContract(); ok {
		effects = EffectTrap | EffectAllocate
		switch d.Effect {
		case IntrinsicMutatesVM:
			effects |= EffectWriteShared | EffectControl
		case IntrinsicReadsRuntime:
			effects |= EffectReadShared | EffectControl
		case IntrinsicMayCallGuest:
			effects |= EffectCall | EffectControl
		case IntrinsicMayBlock:
			effects |= EffectSuspend | EffectWriteShared | EffectControl
		}
	}
	return effects
}
