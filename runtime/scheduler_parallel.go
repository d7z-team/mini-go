package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// taskBatch is one owner-selected group of independent task quanta. The owner
// publishes all execution leases at once and does not wait on a pool worker;
// the final worker merely wakes whichever external or supervisor driver will
// merge the results.
type taskBatch struct {
	instance *Instance
	machine  *executionMachine
	runs     []taskRun
	pending  atomic.Int64
	done     chan struct{}
	doneOnce sync.Once
}

type taskRun struct {
	task   *executionTask
	slice  taskSlice
	yield  taskYield
	values []vmValue
	err    error
}

func (machine *executionMachine) prepareTaskBatch(parallelism, budget int) (*taskBatch, runOutcome) {
	if machine.vm.heap != nil && machine.vm.heap.collectionRequested.Load() {
		if err := machine.vm.collectManagedAtSafepoint(); err != nil {
			return nil, failedRun(err)
		}
	}
	if parallelism < 1 {
		parallelism = 1
	}
	if budget <= 0 {
		return nil, failedRun(errors.New("execution poll step budget must be positive"))
	}
	if machine.paused != nil {
		machine.pushRunnableFront(machine.paused)
		machine.paused = nil
	}
	if err := machine.wakeBlocked(); err != nil {
		return nil, failedRun(err)
	}
	count := min(parallelism, budget, machine.runnableCount())
	if count == 0 {
		return nil, machine.idleOutcome()
	}
	runs := make([]taskRun, 0, count)
	remaining := budget
	for len(runs) < count && machine.runnableCount() != 0 {
		task := machine.popRunnable()
		if task == nil || !task.ownership.acquire() {
			continue
		}
		left := count - len(runs)
		limit := remaining / left
		if remaining%left != 0 {
			limit++
		}
		limit = min(limit, taskInstructionQuantum)
		runs = append(runs, taskRun{task: task, slice: taskSlice{limit: limit}})
		remaining -= limit
	}
	if len(runs) == 0 {
		return nil, machine.idleOutcome()
	}
	return &taskBatch{machine: machine, runs: runs, done: make(chan struct{})}, runOutcome{state: ExecutionRunning}
}

func (batch *taskBatch) launch() {
	batch.pending.Store(int64(len(batch.runs)))
	executor := defaultExecutor()
	if batch.instance.executor != nil {
		executor = batch.instance.executor
	}
	observer := batch.instance.vm.taskObserver
	var taskIDs []int64
	if observer != nil {
		taskIDs = make([]int64, len(batch.runs))
		for index := range batch.runs {
			taskIDs[index] = batch.runs[index].task.id
		}
	}
	for index := range batch.runs {
		index := index
		job := executor.pool.job(func() bool {
			run := &batch.runs[index]
			// A lease is scoped to one task slice. It is flushed before the
			// slice is published to the owner, which keeps collection free of
			// worker-owned nursery pages and unfinished directory tickets.
			var allocationBatch *managedAllocationBatch
			if batch.machine.vm.heap != nil {
				heap := batch.machine.vm.heap
				heap.mu.Lock()
				used := heap.counters.occupiedBytes + heap.counters.reservedBytes
				canLease := heap.maxGuestBytes == 0 || used <= heap.maxGuestBytes && heap.maxGuestBytes-used >= managedBatchCredit
				heap.mu.Unlock()
				if canLease {
					allocationBatch, _ = heap.acquireBatch(managedBatchCredit, 0)
				}
				// A batch is an optional fast path. Its admission failure is not
				// itself a guest allocation failure: scalar instructions can still
				// complete without a lease, while a real payload failure records
				// pressure through recordAllocationFailure.
			}
			run.task.allocationBatch = allocationBatch
			if observer != nil {
				observer(run.task.id, true, taskIDs)
			}
			run.yield, run.values, run.err = batch.machine.runTask(run.task, &run.slice)
			if run.err != nil || run.yield.kind == taskYieldCooperate {
				allocationBatch.abortUnfinished()
			}
			// Return the lease before relinquishing task ownership. A task can be
			// scheduled again as soon as ownership is released, so clearing frame
			// state in a deferred cleanup would race the next slice.
			if allocationBatch != nil {
				if err := allocationBatch.flush(); err != nil && run.err == nil {
					run.err = err
				}
			}
			run.task.retainedFrames(func(_ int, frame *executionFrame) bool {
				if frame != nil {
					frame.frame.allocationBatch = nil
					frame.frame.controlBatch = nil
				}
				return true
			})
			run.task.allocationBatch = nil
			run.task.sliceValues = run.values
			if observer != nil {
				observer(run.task.id, false, taskIDs)
			}
			run.task.ownership.relinquish()
			batch.instance.vm.releaseSlice()
			if batch.pending.Add(-1) == 0 {
				batch.doneOnce.Do(func() { close(batch.done) })
				batch.instance.vm.signalPollWake()
				batch.instance.signalSupervisor()
			}
			return false
		})
		job.wake()
	}
}

func (machine *executionMachine) mergeTaskBatch(batch *taskBatch) runOutcome {
	outcome := runOutcome{state: ExecutionRunning}
	executed := 0
	for index := range batch.runs {
		run := &batch.runs[index]
		executed += run.slice.executed
		current := machine.applyTaskRunResult(run)
		if current.state == ExecutionFailed || current.state == ExecutionCanceled {
			outcome = current
			continue
		}
		if outcome.state != ExecutionFailed && outcome.state != ExecutionCanceled {
			switch current.state {
			case ExecutionCompleted, ExecutionPaused:
				outcome = current
			case ExecutionPending:
				if outcome.state == ExecutionRunning {
					outcome.state = ExecutionPending
				}
			}
		}
	}
	// A root may complete in the same batch that finishes a module
	// initializer, channel rendezvous or other wait condition for derived
	// tasks. Deliver those handoffs before publishing the root outcome so the
	// background supervisor observes runnable work instead of sleeping with a
	// ready task stranded in the blocked queue.
	if outcome.state != ExecutionFailed && outcome.state != ExecutionCanceled {
		if err := machine.wakeBlocked(); err != nil {
			outcome = failedRun(err)
		} else if outcome.state == ExecutionRunning && machine.runnableCount() == 0 {
			outcome = machine.idleOutcome()
		}
	}
	outcome.executed = executed
	return outcome
}

func (machine *executionMachine) runControlInstruction(task *executionTask, current *executionFrame, pc int, inst *preparedInstruction) (taskYield, bool, error) {
	task.executingFrame = current.frame
	defer func() { task.executingFrame = nil }()
	private := inst.op == preparedReturn || inst.op == preparedCallInterface || inst.op == preparedCallValue
	if inst.op == preparedCallDirect || inst.op == preparedTailCallDirect {
		target, _, err := machine.directCallTarget(current.frame, inst)
		private = err == nil && (target.state == current.frame.module.state || target.state.ready.Load())
	}
	if !private {
		machine.controlMu.Lock()
		defer machine.controlMu.Unlock()
	}
	yield, handled, err := machine.executeControl(task, current, pc, inst)
	if private && err != nil {
		machine.controlMu.Lock()
		defer machine.controlMu.Unlock()
	}
	if err != nil {
		if errors.Is(err, errManagedCollection) {
			yield, retryErr := machine.retryManagedCollection(task, current.frame, pc, inst)
			return yield, handled, retryErr
		}
		var guestFault *guestPanic
		if errors.As(err, &guestFault) {
			machine.startPanic(task, current, pc, guestFault.guestValue(current.frame.module))
			return taskYield{}, true, nil
		}
		return taskYield{}, handled, machine.vm.runtimeInstructionError(current.frame, current.frame.function.Decl.ID, pc, inst, err)
	}
	task.allocationRetries = 0
	if handled && yield.kind == "" && task.blocked != nil {
		machine.blockTask(task, current, pc, inst, task.blocked)
		return taskYield{kind: taskYieldBlocked}, true, nil
	}
	return yield, handled, nil
}

func (machine *executionMachine) runDataInstruction(task *executionTask, current *executionFrame, pc int, inst *preparedInstruction) (taskYield, error) {
	task.executingFrame = current.frame
	defer func() { task.executingFrame = nil }()
	if inst.effects&ir.EffectControl != 0 {
		machine.controlMu.Lock()
		defer machine.controlMu.Unlock()
	}
	callFrame := current.frame
	functionID := callFrame.function.Decl.ID
	if err := machine.vm.executeInstruction(task, callFrame, inst); err != nil {
		if errors.Is(err, errManagedCollection) {
			return machine.retryManagedCollection(task, callFrame, pc, inst)
		}
		var lock *mutexLockRequest
		if errors.As(err, &lock) {
			machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "mutex", mutex: lock})
			return taskYield{kind: taskYieldBlocked}, nil
		}
		var selectRequest *reflectSelectRequest
		if errors.As(err, &selectRequest) {
			machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "select", selection: selectRequest.selection, reflectSelect: selectRequest})
			return taskYield{kind: taskYieldBlocked}, nil
		}
		var send *reflectSendRequest
		var recv *reflectRecvRequest
		if errors.As(err, &send) || errors.As(err, &recv) {
			selected := channelSelectCase{}
			if send != nil {
				selected.channel, selected.value, selected.send = send.waitable, send.value, true
			} else {
				selected.channel = recv.waitable
			}
			selection, selectErr := machine.vm.prepareChannelSelection(task, callFrame.module, []channelSelectCase{selected})
			if selectErr != nil {
				if errors.Is(selectErr, errManagedCollection) {
					return machine.retryManagedCollection(task, callFrame, pc, inst)
				}
				return taskYield{}, machine.vm.runtimeInstructionError(callFrame, functionID, pc, inst, selectErr)
			}
			if !selection.tryCommit() {
				selection.register()
				machine.blockTask(task, current, pc, inst, &blockedOperation{kind: "select", selection: selection, reflectSend: send != nil, reflectRecv: recv})
				return taskYield{kind: taskYieldBlocked}, nil
			}
			if selection.err != nil {
				if errors.Is(selection.err, errManagedCollection) {
					return machine.retryManagedCollection(task, callFrame, pc, inst)
				}
				machine.startPanic(task, current, pc, newVMValue("String", selection.err.Error()))
				return taskYield{}, nil
			}
			if send != nil {
				callFrame.push(newVMValue("String", ""))
				callFrame.push(newVMValue("Bool", true))
			} else {
				values, receiveErr := recv.complete(selection.value, selection.ok)
				if receiveErr != nil {
					return taskYield{}, machine.vm.runtimeInstructionError(callFrame, functionID, pc, inst, receiveErr)
				}
				for _, value := range values {
					callFrame.push(value)
				}
			}
			return taskYield{}, nil
		}
		var request *artifactCallbackRequest
		if errors.As(err, &request) {
			callee, frameErr := machine.vm.newExecutionFrame(request.module, request.functionID, request.args, request.captureSlots, task.id, request.resultCount, 0, task.allocationBatch)
			if frameErr != nil {
				return taskYield{}, machine.vm.runtimeInstructionError(callFrame, functionID, pc, inst, frameErr)
			}
			callee.resume = machine.reflectCallCompletion(request.result, request.resumeResults, "artifact callback "+request.functionID+" resumed with")
			task.frames = append(task.frames, callee)
			return taskYield{}, nil
		}
		return machine.dataInstructionFailure(task, current, pc, inst, err)
	}
	if task.allocationBatch != nil && task.allocationBatch.failure != nil {
		err := task.allocationBatch.failure
		task.allocationBatch.failure = nil
		if errors.Is(err, errManagedCollection) {
			return machine.retryManagedCollection(task, callFrame, pc, inst)
		}
		return taskYield{}, machine.vm.runtimeInstructionError(callFrame, functionID, pc, inst, err)
	}
	// Extension preparation returns its own allocation errors. A completed
	// handler has published writes and must never consume another task's GC
	// request and replay this PC.
	if inst.effects&ir.EffectAllocate == 0 || inst.op == preparedExtension {
		task.allocationRetries = 0
		return taskYield{}, nil
	}
	if err := machine.vm.takeAllocationFailure(); err != nil {
		if errors.Is(err, errManagedCollection) {
			return machine.retryManagedCollection(task, callFrame, pc, inst)
		}
		return taskYield{}, machine.vm.runtimeInstructionError(callFrame, functionID, pc, inst, err)
	}
	task.allocationRetries = 0
	return taskYield{}, nil
}

func (machine *executionMachine) dataInstructionFailure(task *executionTask, current *executionFrame, pc int, inst *preparedInstruction, err error) (taskYield, error) {
	var guestFault *guestPanic
	if errors.As(err, &guestFault) {
		// Private blocks publish their active frame only at an allocating exit.
		task.executingFrame = current.frame
		defer func() { task.executingFrame = nil }()
		machine.startPanic(task, current, pc, guestFault.guestValue(current.frame.module))
		return taskYield{}, nil
	}
	return taskYield{}, machine.vm.runtimeInstructionError(current.frame, current.frame.function.Decl.ID, pc, inst, err)
}

// retryManagedCollection returns control to the owner so it can flush the
// current worker lease and collect. The scheduler re-enters the same PC once;
// a second failure becomes the stable allocation-limit diagnostic. All callers
// invoke it before publishing a control transition or host side effect.
func (machine *executionMachine) retryManagedCollection(task *executionTask, callFrame *frame, pc int, inst *preparedInstruction) (taskYield, error) {
	if machine.vm.heap != nil {
		machine.vm.heap.collectionRequested.Store(true)
	}
	if task.allocationRetries != 0 {
		return taskYield{}, machine.vm.runtimeInstructionError(callFrame, callFrame.function.Decl.ID, pc, inst, allocationLimitError(machine.vm.limits.MaxGuestBytes))
	}
	callFrame.pc = pc
	task.allocationRetries++
	task.retryInstruction = true
	return taskYield{kind: taskYieldCooperate}, nil
}

// driveTasks is called by an external execution handle. It may wait for task
// slices, but it never occupies an executor worker while doing so.
func (i *Instance) driveTasks(ctx context.Context, budget int, waitForOwner bool) runOutcome {
	if ctx == nil {
		ctx = context.Background()
	}
	total := 0
	for total < budget {
		i.driveMu.Lock()
		batch := i.batch
		if batch == nil {
			var err error
			if waitForOwner {
				err = i.vm.enterOwnerContext(ctx)
			} else {
				err = i.vm.enterOwner()
			}
			if err != nil {
				i.driveMu.Unlock()
				return runOutcome{state: ExecutionRunning, executed: total, err: err}
			}
			i.applyRequestedCancellationsLocked()
			if i.vm.machine == nil {
				i.vm.leaveOwner()
				i.driveMu.Unlock()
				return runOutcome{state: ExecutionPending, executed: total}
			}
			var immediate runOutcome
			if i.parallelism == 1 && i.vm.taskObserver == nil {
				immediate = i.vm.machine.run(min(budget-total, taskInstructionQuantum))
			} else {
				batch, immediate = i.vm.machine.prepareTaskBatch(i.parallelism, budget-total)
			}
			if batch == nil {
				immediate = i.vm.finishPreparedOutcome(immediate)
				i.vm.leaveOwner()
				i.driveMu.Unlock()
				progressed := immediate.executed
				total += progressed
				immediate.executed = total
				if immediate.state != ExecutionRunning || total >= budget || progressed == 0 {
					return immediate
				}
				continue
			}
			batch.instance = i
			i.batch = batch
			i.vm.publishSlices(len(batch.runs))
			batch.launch()
		}
		// The external driver may wait, but an executor worker never does. Keep
		// the drive lease while waiting so the background supervisor cannot
		// consume or replace this caller's batch.
		select {
		case <-batch.done:
		case <-ctx.Done():
			i.driveMu.Unlock()
			return runOutcome{state: ExecutionCanceled, executed: total, err: ctx.Err()}
		}
		if err := i.vm.enterOwnerContext(ctx); err != nil {
			i.driveMu.Unlock()
			return runOutcome{state: ExecutionCanceled, executed: total, err: err}
		}
		outcome := batch.machine.mergeTaskBatch(batch)
		i.batch = nil
		outcome = i.vm.finishPreparedOutcome(outcome)
		i.vm.leaveOwner()
		i.driveMu.Unlock()
		executed := outcome.executed
		total += executed
		outcome.executed = total
		// Return ownership after a non-progressing control transition so an
		// accidental repeated transition cannot trap a host PollSteps call.
		if outcome.state != ExecutionRunning || total >= budget || executed == 0 {
			return outcome
		}
	}
	return runOutcome{state: ExecutionRunning, executed: total}
}
