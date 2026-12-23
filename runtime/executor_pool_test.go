package runtime

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutionPoolSingleWorkerResumesWithoutWaitingForPeer(t *testing.T) {
	pool, err := newExecutionPool(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.shutdown(context.Background()) })
	done := make(chan struct{})
	var ready atomic.Bool
	var waiting *executionJob
	waiting = pool.job(func() bool {
		if ready.Load() {
			waiting.stop()
			close(done)
		}
		return false
	})
	producer := pool.job(func() bool {
		ready.Store(true)
		waiting.wake()
		return false
	})
	waiting.wake()
	producer.wake()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("single worker did not resume the waiting job")
	}
}

func TestExecutionPoolRetainsWakeUntilRunningSliceReturns(t *testing.T) {
	pool, err := newExecutionPool(2)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	var calls atomic.Int32
	var active atomic.Int32
	var overlap atomic.Bool
	job := pool.job(func() bool {
		if active.Add(1) != 1 {
			overlap.Store(true)
		}
		defer active.Add(-1)
		if calls.Add(1) == 1 {
			close(entered)
			<-release // Test gate: notification deliberately precedes handoff.
		} else {
			close(done)
		}
		return false
	})
	t.Cleanup(func() {
		job.stop()
		_ = pool.shutdown(context.Background())
	})
	job.wake()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("job was not dispatched")
	}
	for range 100 {
		job.wake()
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("notification was lost during ownership handoff")
	}
	job.stop()
	if err := pool.shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if overlap.Load() || calls.Load() != 2 {
		t.Fatalf("execution lease: overlap=%v slices=%d", overlap.Load(), calls.Load())
	}
}

func TestSupervisorBusyOwnerReleasesSingleWorkerUntilOwnershipReturns(t *testing.T) {
	pool, err := newExecutionPool(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.shutdown(context.Background()) })
	machine := &vm{ownerWake: make(chan struct{}, 1)}
	instance := &Instance{vm: machine}
	machine.instance = instance
	machine.owner.Store(true)
	var attempts atomic.Int32
	resumed := make(chan struct{})
	job := pool.job(func() bool {
		again := instance.supervise()
		if attempts.Add(1) == 2 {
			close(resumed)
		}
		return again
	})
	instance.supervisor.Store(job)
	job.wake()
	pool.job(func() bool {
		machine.leaveOwner()
		return false
	}).wake()
	select {
	case <-resumed:
	case <-time.After(5 * time.Second):
		t.Fatal("busy instance occupied the only worker or lost ownership notification")
	}
	if instance.supervisorRetry.Load() {
		t.Fatal("successful owner acquisition left a pending retry")
	}
}

func TestSynchronousCancelSettlesWithoutQueuingBackgroundOwnership(t *testing.T) {
	instance, err := patchTestProgram(t, patchCallArtifact(10, 1), "synchronous-cancel").Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	pool, err := newExecutionPool(1)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(release)
		_ = pool.shutdown(context.Background())
	})
	pool.job(func() bool {
		close(entered)
		<-release
		return false
	}).wake()
	<-entered
	instance.supervisor.Load().stop()
	job := pool.job(instance.supervise)
	instance.supervisor.Store(job)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	execution.Cancel()
	if execution.State() != ExecutionCanceled {
		t.Fatal("synchronous cancellation depended on the occupied worker")
	}
	pool.mu.Lock()
	queued := job.queued
	pool.mu.Unlock()
	if queued {
		t.Fatal("completed cancellation left a background owner request racing the next host operation")
	}
}

func TestExecutorShutdownClosesAttachedInstancesAndRejectsNewOnes(t *testing.T) {
	executor, err := NewExecutor(1)
	if err != nil {
		t.Fatal(err)
	}
	program := patchTestProgram(t, patchCallArtifact(10, 1), "executor-shutdown")
	budget, err := NewServiceBudget(ServiceBudgetOptions{MaxInstances: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Shutdown may observe the registration before Instantiate returns.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		for ctx.Err() == nil {
			executor.mu.Lock()
			registered := len(executor.instances) != 0
			executor.mu.Unlock()
			if registered {
				stopped <- executor.Shutdown(ctx)
				return
			}
			goruntime.Gosched()
		}
		stopped <- ctx.Err()
	}()
	instance, err := program.Instantiate(ctx, InstanceOptions{Executor: executor, Budget: budget})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if usage := budget.Usage(); usage.Instances != 0 {
		t.Fatalf("executor shutdown retained admission: %+v", usage)
	}
	select {
	case <-instance.Done():
	default:
		t.Fatal("executor returned before its instance cleanup completed")
	}
	if instance.lifecycleState() != instanceClosed {
		t.Fatalf("instance state after executor shutdown: %v", instance.lifecycleState())
	}
	bridge := &instanceLifecycleBridge{}
	if _, err := program.Instantiate(t.Context(), InstanceOptions{Executor: executor, FFI: bridge}); !errors.Is(err, errExecutorClosing) || bridge.opened != 0 {
		t.Fatalf("closed executor: error=%v opened=%d", err, bridge.opened)
	}
}

func TestExecutorShutdownDuringInstanceSetup(t *testing.T) {
	program := patchTestProgram(t, patchCallArtifact(10, 1), "executor-setup")
	budget, err := NewServiceBudget(ServiceBudgetOptions{MaxInstances: 1})
	if err != nil {
		t.Fatal(err)
	}
	closing, err := NewExecutor(1)
	if err != nil {
		t.Fatal(err)
	}
	debugger := NewDebugger()
	bridge := &instanceLifecycleBridge{onOpen: func() {
		if err := closing.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	}}
	options := InstanceOptions{Executor: closing, Debugger: debugger, FFI: bridge, Budget: budget}
	if _, err := program.Instantiate(t.Context(), options); !errors.Is(err, errExecutorClosing) || bridge.shutdown != 1 || budget.Usage().Instances != 0 {
		t.Fatalf("rejected registration: error=%v shutdown=%d usage=%+v", err, bridge.shutdown, budget.Usage())
	}
	retry, err := program.Instantiate(t.Context(), InstanceOptions{Debugger: debugger, Budget: budget})
	if err != nil {
		t.Fatalf("retry with debugger after rejected registration: %v", err)
	}
	if err := retry.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestForegroundCompletionWakesRemainingScopeTasks(t *testing.T) {
	executor, err := NewExecutor(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = executor.Shutdown(context.Background()) })
	program := patchTestProgram(t, publicParallelArtifact(), "foreground-handoff")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{Executor: executor, Parallelism: 1})
	if err != nil {
		t.Fatal(err)
	}
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	var outcome runOutcome
	for {
		outcome = instance.driveTasks(t.Context(), defaultPollQuantum, true)
		if outcome.state != ExecutionRunning {
			break
		}
	}
	stats, err := execution.ScopeStats(t.Context())
	if outcome.state != ExecutionCompleted || err != nil || stats.Done || stats.Tasks == 0 {
		t.Fatalf("before handoff: outcome=%s scope=%+v err=%v", outcome.state, stats, err)
	}

	// Let the single worker consume any earlier notification while the host
	// still owns the foreground handle, then publish the entry result.
	drained := make(chan struct{})
	executor.pool.job(func() bool {
		close(drained)
		return false
	}).wake()
	<-drained
	execution.capture(outcome)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if stats, err := execution.WaitScope(ctx); err != nil || !stats.Done || stats.Tasks != 0 {
		t.Fatalf("after handoff: scope=%+v err=%v", stats, err)
	}
}

func TestExecutorAdvancesMultipleInstancesAcrossWorkerAndParallelismSettings(t *testing.T) {
	for _, workers := range []int{1, 4} {
		for _, parallelism := range []int{1, 4} {
			t.Run(fmt.Sprintf("workers=%d/parallelism=%d", workers, parallelism), func(t *testing.T) {
				executor, err := NewExecutor(workers)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := executor.Shutdown(context.Background()); err != nil {
						t.Error(err)
					}
				})
				artifact := publicParallelArtifact()
				// The entry spawns four children; every instruction has unit cost.
				wantSteps := int64(len(artifact.Functions[0].Code.Instructions) + 4*len(artifact.Functions[1].Code.Instructions))
				program := patchTestProgram(t, artifact, fmt.Sprintf("shared-%d-%d", workers, parallelism))
				executions := make([]*Execution, 2)
				for index := range executions {
					instance, err := program.Instantiate(t.Context(), InstanceOptions{
						Parallelism: parallelism,
						Executor:    executor,
					})
					if err != nil {
						t.Fatal(err)
					}
					executions[index], err = instance.Start("run")
					if err != nil {
						t.Fatal(err)
					}
				}
				var group sync.WaitGroup
				errorsByInstance := make([]error, len(executions))
				scopes := make([]ScopeStats, len(executions))
				for index, execution := range executions {
					group.Go(func() {
						if _, waitErr := execution.Wait(t.Context()); waitErr != nil {
							errorsByInstance[index] = waitErr
							return
						}
						scopes[index], errorsByInstance[index] = execution.WaitScope(t.Context())
					})
				}
				group.Wait()
				for index, waitErr := range errorsByInstance {
					if waitErr != nil {
						t.Fatalf("instance %d: %v", index, waitErr)
					}
					scope := scopes[index]
					if !scope.Done || scope.RootState != ExecutionCompleted || scope.Tasks != 0 || scope.Steps != wantSteps {
						t.Fatalf("instance %d scope = %+v, want completed with %d steps and no tasks", index, scope, wantSteps)
					}
				}
			})
		}
	}
}
