package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/d7z-team/mini-go/ffi"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func startThreeStepExecution(t *testing.T, limits Limits) *Execution {
	t.Helper()
	artifact := ir.NewArtifact("scheduler/poll-steps", "main")
	artifact.Functions = []ir.Function{{
		ID: "fn.entry", Signature: testSignature("function() Void"),
		Code: testMicroCode([]string{"Bool"}, []ir.Instruction{
			{Op: ir.OpZero, Payload: testTypePayload("Bool")},
			{Op: ir.OpJump, Payload: ir.JumpPayload{Target: 2}},
			{Op: ir.OpReturn, Payload: ir.ReturnPayload{}},
		}, [][2][]uint32{{nil, {0}}, {{testReleaseOperand(0)}, nil}, {nil, nil}}),
	}}
	instance, err := patchTestProgram(t, artifact, "poll-steps").Instantiate(t.Context(), InstanceOptions{Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	return execution
}

func TestExecutionPollStepsUsesExactSliceBudget(t *testing.T) {
	execution := startThreeStepExecution(t, Limits{})
	vm := execution.instance.vm
	if err := vm.enterOwnerContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, executed, pollErr := execution.PollSteps(1)
	vm.leaveOwner()
	if !errors.Is(pollErr, ErrBusy) || executed != 0 || state != ExecutionRunning || execution.State() != ExecutionRunning {
		t.Fatalf("busy PollSteps = %s, %d, %v", state, executed, pollErr)
	}
	for _, invalid := range []int{0, -1} {
		state, executed, pollErr := execution.PollSteps(invalid)
		if pollErr == nil || state != ExecutionRunning || executed != 0 {
			t.Fatalf("PollSteps(%d) = %s, %d, %v", invalid, state, executed, pollErr)
		}
	}
	for call := 1; call <= 3; call++ {
		state, executed, pollErr := execution.PollSteps(1)
		want := ExecutionRunning
		if call == 3 {
			want = ExecutionCompleted
		}
		if pollErr != nil || state != want || executed != 1 {
			t.Fatalf("slice %d = %s, %d, %v; want %s, 1, nil", call, state, executed, pollErr, want)
		}
	}
	scope, err := execution.ScopeStats(t.Context())
	if err != nil || scope.Steps != 3 {
		t.Fatalf("scope after slices = %#v, %v", scope, err)
	}
}

func TestExecutionPollStepsReportsProgressBeforeControlHandoff(t *testing.T) {
	program := patchTestProgram(t, microcodeLoopArtifact(t, taskInstructionQuantum/4), "poll-handoff")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	var request *controlRequest
	instance.vm.taskObserver = func(_ int64, entering bool, _ []int64) {
		if !entering && request == nil {
			request = instance.vm.requestControl()
		}
	}
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	state, executed, err := execution.PollSteps(taskInstructionQuantum + 1)
	if request == nil {
		t.Fatal("worker never returned a slice")
	}
	request.cancel()
	if err != nil || state != ExecutionRunning || executed != taskInstructionQuantum {
		t.Fatalf("interrupted poll = %s, %d, %v", state, executed, err)
	}
	if state, steps, err := execution.PollSteps(1); err != nil || state != ExecutionCompleted || steps != 1 {
		t.Fatalf("resumed poll = %s, %d, %v", state, steps, err)
	}
}

func TestExecutionPollStepsPreservesCumulativeScopeLimit(t *testing.T) {
	execution := startThreeStepExecution(t, Limits{MaxSteps: 2})
	for range 2 {
		if state, executed, err := execution.PollSteps(1); err != nil || state != ExecutionRunning || executed != 1 {
			t.Fatalf("limited slice = %s, %d, %v", state, executed, err)
		}
	}
	state, executed, err := execution.PollSteps(1)
	var limit StepLimitError
	if state != ExecutionFailed || executed != 0 || !errors.As(err, &limit) || limit.MaxSteps != 2 {
		t.Fatalf("limit slice = %s, %d, %T %v", state, executed, err, err)
	}
}

func TestExecutionPollStepsPendingFFIReturnsZeroSteps(t *testing.T) {
	bridge := ffi.CallFunc(func(context.Context, ffi.Request, ffi.Completion) (ffi.Call, error) {
		return ffi.CancelFunc(func() {}), nil
	})
	instance, err := patchTestProgram(t, patchFFIArtifact(), "poll-ffi").Instantiate(t.Context(), InstanceOptions{FFI: bridge})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	state, executed, err := execution.PollSteps(3)
	if err != nil || state != ExecutionPending || executed != 3 {
		t.Fatalf("FFI blocking slice = %s, %d, %v", state, executed, err)
	}
	state, executed, err = execution.PollSteps(1)
	if err != nil || state != ExecutionPending || executed != 0 {
		t.Fatalf("FFI pending slice = %s, %d, %v", state, executed, err)
	}
}
