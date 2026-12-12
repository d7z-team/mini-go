package runtime

import (
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestDeferGroupReleasesStorageAfterInterruptedRegistration(t *testing.T) {
	artifact := ir.NewArtifact("range/defer", "main")
	artifact.Functions = []ir.Function{{
		ID: "fn.entry", Signature: testSignature("function() Void"),
		Locals: []ir.Local{{ID: "key", Type: testType("Int")}},
		Code: testMicroCode([]string{"Ptr<Int>", "function() Void"}, []ir.Instruction{
			{Op: ir.OpAddressOf, Payload: ir.AddressPayload{Kind: "local", Local: "key"}},
			{Op: ir.OpDeferGroup},
			{Op: ir.OpMakeClosure, Payload: ir.ClosurePayload{Function: "fn.cleanup"}},
			{Op: ir.OpDeferPushTo},
			{Op: ir.OpJump, Payload: ir.JumpPayload{Target: 4}},
		}, [][2][]uint32{{nil, {0}}, {{0}, nil}, {nil, {1}}, {{0, 1}, nil}, {nil, nil}}),
	}, {
		ID: "fn.cleanup", Signature: testSignature("function() Void"),
		Code: testMicroCode(nil, []ir.Instruction{{Op: ir.OpReturn, Payload: ir.ReturnPayload{}}}, [][2][]uint32{{nil, nil}}),
	}}
	code := artifact.Functions[0].Code
	code.Operands[1].Release = nil
	program := patchTestProgram(t, artifact, "range-defer")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Close() })
	instance.supervisor.Load().stop()
	for _, trial := range []struct {
		steps      int
		denyRecord bool
	}{{2, false}, {4, false}, {3, true}, {4, false}} {
		execution, err := instance.Start("run")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := execution.PollSteps(trial.steps); err != nil {
			t.Fatal(err)
		}
		if len(instance.vm.deferGroups) != 1 {
			t.Fatalf("after %d steps, expected the active frame's group", trial.steps)
		}
		if trial.denyRecord {
			heap := instance.vm.heap
			originalLimit := heap.maxResidentBytes
			heap.maxResidentBytes = heap.stats().residentPageBytes
			_, _, err = execution.PollSteps(1)
			heap.maxResidentBytes = originalLimit
		} else {
			execution.Cancel()
			_, _, err = execution.PollSteps(1)
		}
		if err == nil {
			t.Fatalf("interrupted registration did not report an error for %+v", trial)
		}
		if len(instance.vm.deferGroups) != 0 || instance.vm.heap.stats().reservedBytes != 0 {
			t.Fatalf("interrupted registration retained group state for %+v", trial)
		}
	}
}
