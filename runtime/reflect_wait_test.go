package runtime

import (
	"errors"
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestReflectSelectDefaultReleasesSelection(t *testing.T) {
	machine := &vm{limits: normalizeLimits(Limits{MaxGuestBytes: ir.StorageControlRecordBytes})}
	ctx := intrinsicContext{vm: machine, module: &moduleInstance{vm: machine}}
	fallback := newRuntimeStructValue(nil, "reflect.SelectCase", map[string]vmValue{
		"Dir": newVMValue("Int", int64(reflectSelectDefault)),
	})
	cases := newSliceValue("Slice<reflect.SelectCase>", []vmValue{fallback})
	for range 2 {
		results, err := reflectSelect(ctx, []vmValue{cases})
		if err != nil {
			t.Fatal(err)
		}
		if index, err := asInt64(results[0]); err != nil || index != 0 {
			t.Fatalf("default index = %d, err = %v", index, err)
		}
	}
	stats := machine.heap.stats()
	if stats.occupiedBytes != 0 || stats.reservedBytes != 0 || stats.totalAllocatedBytes != 2*ir.StorageControlRecordBytes {
		t.Fatalf("selection ledger = %+v", stats)
	}
}

func TestReflectSelectWaitingReportsCapturedRevision(t *testing.T) {
	program := patchTestProgram(t, patchGlobalArtifact(1), "select-revision")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	module := instance.vm.rootModule()
	task := &executionTask{id: 9, blocked: &blockedOperation{kind: "select", selection: &channelSelection{
		cases: []channelSelectCase{{send: true, value: newVMValue("Function", functionRef{exact: module, FunctionID: "fn.entry"})}},
	}}}
	instance.vm.machine = &executionMachine{vm: instance.vm, blocked: []*executionTask{task}}
	instance.vm.machine.addTask(task)
	t.Cleanup(func() { instance.vm.machine = nil })
	roots, err := instance.RevisionRoots(t.Context(), 1, RevisionRootLimits{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, root := range roots.Roots {
		found = found || root.TaskID == 9 && strings.Contains(root.Path, "/select/case 0/value")
	}
	if !roots.Complete || !found {
		t.Fatalf("missing pending send root: %+v", roots)
	}
	instance.vm.machine.cancelBlockedOperation(task)
	roots, err = instance.RevisionRoots(t.Context(), 1, RevisionRootLimits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range roots.Roots {
		if strings.Contains(root.Path, "/select/") {
			t.Fatalf("canceled wait retained root: %+v", root)
		}
	}
}

func TestReflectSelectWaitingOwnsSendValueUntilCancellation(t *testing.T) {
	instanceProgram := patchTestProgram(t, patchGlobalArtifact(1), "reflect-select-roots")
	instance, err := instanceProgram.Instantiate(t.Context(), InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	module := instance.vm.rootModule()
	channel, err := makeWaitableValue(module, "Waitable<Slice<Uint8>>", newVMValue("Int", int64(0)))
	if err != nil {
		t.Fatal(err)
	}
	wrap := func(value vmValue) vmValue {
		out := zeroReflectValueValue()
		setReflectValueFlag(out.Data.(*vmStruct), "valid", true)
		setRuntimeStructField(out.Data.(*vmStruct), "data", newVMValue("Any", value))
		return out
	}
	const size = 65536
	send := newByteSliceHeaderValue("Slice<Uint8>", make([]byte, size), size, size)
	selected := newRuntimeStructValue(nil, "reflect.SelectCase", map[string]vmValue{
		"Dir": newVMValue("Int", int64(reflectSelectSend)), "Chan": wrap(channel), "Send": wrap(send),
	})
	_, err = reflectSelect(intrinsicContext{vm: instance.vm, module: module}, []vmValue{newSliceValue("Slice<reflect.SelectCase>", []vmValue{selected})})
	var request *reflectSelectRequest
	if !errors.As(err, &request) {
		t.Fatalf("expected blocked selection, got %v", err)
	}
	resource, ok := materializeManagedWaitable(channel)
	if !ok {
		t.Fatal("managed channel did not materialize")
	}
	if request.selection.done || resource.bufferLen() != 0 {
		t.Fatal("select sent before choosing a case")
	}
	task := &executionTask{blocked: &blockedOperation{kind: "select", selection: request.selection, reflectSelect: request}}
	instance.vm.machine.cancelBlockedOperation(task)
	if task.blocked != nil || resource.selectHead != nil {
		t.Fatal("cancel retained waiting registration")
	}
}
