package runtime

import (
	"errors"
	"math"
)

// applyTaskRunResult is the single owner-side transition from an executed
// task slice back into scheduler state. Serial and parallel drivers must use
// the same completion, cancellation, blocking and resource-limit semantics.
func (machine *executionMachine) applyTaskRunResult(run *taskRun) runOutcome {
	task := run.task
	defer func() { task.sliceValues = nil }()
	machine.vm.executedSteps += min(int64(run.slice.executed), math.MaxInt64-machine.vm.executedSteps)
	if task.ownership.terminal() {
		return runOutcome{state: ExecutionRunning}
	}
	if run.err == nil && run.yield.kind == taskYieldSpawn {
		if err := machine.admitTask(); err != nil {
			machine.abortTask(run.yield.child)
			run.err = err
		}
	}
	if run.err != nil {
		run.err = machine.vm.classifyMemoryLimit(run.err)
		scopeCanceled := task.scope != nil && task.execution != nil && task.execution.cancellationError() != nil
		scopeLimited := task.scope != nil && !task.scope.program && isScopePolicyError(run.err)
		if scopeCanceled || scopeLimited {
			scope := task.scope
			foreground := machine.foreground == scope
			machine.abortTask(task)
			machine.finishTask(task, run.err)
			machine.cancelScope(scope, run.err)
			if foreground {
				return failedRun(run.err)
			}
			return runOutcome{state: ExecutionRunning}
		}
		machine.abortTask(task)
		machine.finishTask(task, run.err)
		machine.abortTasks(run.err)
		return failedRun(run.err)
	}
	if run.yield.kind == taskYieldPoll || run.yield.kind == taskYieldBudget {
		machine.pushRunnableFront(task)
		if run.yield.kind == taskYieldBudget {
			return runOutcome{state: ExecutionPending}
		}
		return runOutcome{state: ExecutionRunning}
	}
	if run.yield.kind != taskYieldPause {
		task.quantumSteps = 0
	}
	switch run.yield.kind {
	case taskYieldComplete:
		root := machine.foreground != nil && task.id == machine.foreground.rootID
		program := root && machine.foreground.program
		result := vmResult{Values: run.values}
		if root && machine.vm.instance != nil && task.execution != nil {
			result = vmResult{snapshotReady: true}
			result.snapshot, result.snapshotErr = buildHostSnapshot(run.values, machine.vm.limits, task.execution)
			if err := task.execution.cancellationError(); err != nil {
				machine.cancelScope(task.scope, err)
				return failedRun(err)
			}
		}
		task.releaseCompletingFrame()
		machine.finishTask(task, nil)
		if root {
			if program {
				machine.abortTasks(nil)
			}
			return runOutcome{state: ExecutionCompleted, result: result}
		}
	case taskYieldSpawn:
		machine.addTask(run.yield.child)
		machine.pushRunnable(run.yield.child, task)
	case taskYieldBlocked:
		machine.blocked = append(machine.blocked, task)
	case taskYieldPause:
		machine.paused = task
		event := machine.vm.pausedEvent()
		return runOutcome{state: ExecutionPaused, pause: &event}
	case taskYieldCooperate:
		machine.pushRunnable(task)
	default:
		return failedRun(errors.New("unknown task yield " + run.yield.kind))
	}
	return runOutcome{state: ExecutionRunning}
}
