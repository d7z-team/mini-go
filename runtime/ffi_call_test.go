package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/ffi"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestFFICallStatusAndSettlement(t *testing.T) {
	program := patchTestProgram(t, patchFFIArtifact(), "ffi-status")
	for _, test := range []struct {
		name   string
		bridge ffi.Bridge
		status int64
	}{
		{name: "no session", status: 1},
		{name: "missing route", status: 1, bridge: ffi.CallFunc(func(context.Context, ffi.Request, ffi.Completion) (ffi.Call, error) {
			return nil, fmt.Errorf("missing: %w", ffi.ErrRouteUnavailable)
		})},
		{name: "ordinary failure", status: 2, bridge: ffi.CallFunc(func(context.Context, ffi.Request, ffi.Completion) (ffi.Call, error) {
			return nil, errors.New("permission denied")
		})},
		{name: "established call cannot be retried", status: 2, bridge: ffi.CallFunc(func(_ context.Context, _ ffi.Request, done ffi.Completion) (ffi.Call, error) {
			done(ffi.Result{Err: ffi.ErrRouteUnavailable})
			return nil, nil
		})},
		{name: "completed", bridge: ffi.CallFunc(func(_ context.Context, _ ffi.Request, done ffi.Completion) (ffi.Call, error) {
			done(ffi.Result{Payload: []byte("ok")})
			return nil, nil
		})},
	} {
		t.Run(test.name, func(t *testing.T) {
			instance, err := program.Instantiate(context.Background(), InstanceOptions{FFI: test.bridge})
			if err != nil {
				t.Fatal(err)
			}
			cleanupTestInstance(t, instance)
			result, err := instance.Call(context.Background(), "run")
			if err != nil || len(result.Values) != 3 {
				t.Fatalf("call = %#v, %v", result, err)
			}
			if status, ok := result.Values[2].Int64(); !ok || status != test.status {
				t.Fatalf("status = %#v", result.Values[2])
			}
			stats, err := instance.RuntimeStats(context.Background())
			if err != nil || stats.PendingFFICalls != 0 || instance.vm.pendingEvents.Load() != 0 {
				t.Fatalf("settled state = %#v, %v", stats, err)
			}
		})
	}
}

func TestFFIStartFailureDiscardsSynchronousCompletion(t *testing.T) {
	var discarded atomic.Int32
	program := patchTestProgram(t, patchFFIArtifact(), "ffi-start-failure")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{FFI: ffi.CallFunc(func(_ context.Context, _ ffi.Request, done ffi.Completion) (ffi.Call, error) {
		done(ffi.Result{Payload: []byte("uncommitted"), Discard: func() { discarded.Add(1) }})
		return nil, errors.New("start failed")
	})})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	result, err := instance.Call(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	status, ok := result.Values[2].Int64()
	if !ok || status != 2 || discarded.Load() != 1 {
		t.Fatalf("failed start published reply: status=%d discarded=%d", status, discarded.Load())
	}
	if instance.vm.pendingBoundaryBytes.Load() != 0 || instance.vm.pendingEvents.Load() != 0 {
		t.Fatal("failed start retained boundary reservations")
	}
}

func TestFFIStartHandoffKeepsReplyAndHandleOwnership(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			module := newManagedValueTestModule()
			machine := module.vm
			machine.limits = normalizeLimits(Limits{})
			machine.ffiCalls = make(map[*pendingFFICall]struct{})
			_, cancel := context.WithCancel(t.Context())
			pending := &pendingFFICall{vm: machine, cancel: cancel, starting: true}
			pending.relay = &ffiCompletionRelay{pending: pending}
			machine.ffiCalls[pending] = struct{}{}
			machine.pendingEvents.Store(1)
			var ownership taskOwnership
			ownership.enqueue()
			ownership.acquire()
			ticket := ownership.beginWait()
			pending.bindWait(&ownership, ticket)
			ownership.relinquish()
			var discarded, canceled atomic.Int32
			pending.complete(ffi.Result{Payload: []byte("early"), Discard: func() { discarded.Add(1) }})
			if _, ready, err := pending.materializeForFrame(module, nil); err != nil || ready || ownership.notified(ticket) {
				t.Fatal("reply delivered before Start returned")
			}
			var startErr error
			if outcome == "failure" {
				startErr = errors.New("start failed")
			}
			if outcome == "cancel" {
				pending.stop()
				ownership.terminate()
			}
			pending.finishStart(ffi.CancelFunc(func() { canceled.Add(1) }), startErr)
			values, ready, err := pending.materializeForFrame(module, nil)
			if err != nil {
				t.Fatal(err)
			}
			if outcome == "cancel" {
				if ready || ownership.notified(ticket) {
					t.Fatal("cancelled start delivered a late reply")
				}
			} else if !ready || !ownership.notified(ticket) {
				t.Fatal("Start handoff did not publish completion")
			} else if status, _ := asInt64(values[2]); status != map[string]int64{"success": 0, "failure": 2}[outcome] {
				t.Fatalf("completion status=%d", status)
			}
			wantCleanup := int32(0)
			if outcome != "success" {
				wantCleanup = 1
			}
			if discarded.Load() != wantCleanup || canceled.Load() != wantCleanup {
				t.Fatalf("reply/handle ownership: discard=%d cancel=%d", discarded.Load(), canceled.Load())
			}
			if machine.pendingBoundaryBytes.Load() != 0 || machine.pendingEvents.Load() != 0 {
				t.Fatal("Start handoff retained reservations")
			}
		})
	}
}

func TestFFIStartCancellationAndCompletionRaceReleasesEachOwner(t *testing.T) {
	for range 300 {
		machine := &vm{limits: normalizeLimits(Limits{}), ffiCalls: make(map[*pendingFFICall]struct{})}
		_, cancel := context.WithCancel(t.Context())
		pending := &pendingFFICall{vm: machine, cancel: cancel, starting: true}
		pending.relay = &ffiCompletionRelay{pending: pending}
		machine.ffiCalls[pending] = struct{}{}
		machine.pendingEvents.Store(1)
		var discarded, canceled atomic.Int32
		var group sync.WaitGroup
		group.Go(func() {
			pending.complete(ffi.Result{Payload: []byte("reply"), Discard: func() { discarded.Add(1) }})
		})
		group.Go(func() {
			pending.finishStart(ffi.CancelFunc(func() { canceled.Add(1) }), nil)
		})
		group.Go(func() { pending.stop() })
		group.Wait()
		if discarded.Load() != 1 || canceled.Load() != 1 {
			t.Fatalf("handoff lost terminal ownership: discarded=%d canceled=%d", discarded.Load(), canceled.Load())
		}
		if machine.pendingEvents.Load() != 0 || machine.pendingBoundaryBytes.Load() != 0 {
			t.Fatal("handoff retained reservations")
		}
	}
}

func TestFFIPayloadBytesRequiresStructuredByteSliceType(t *testing.T) {
	table := &types.TypeTable{}
	ref, err := types.NewParser("ffi-test", table).Parse("Slice<Uint8>")
	if err != nil {
		t.Fatal(err)
	}
	byteSliceType := runtimeTypeWithTable(ref, table)

	tests := []struct {
		name  string
		value vmValue
		want  string
	}{
		{name: "nil", value: newVMValue(byteSliceType, (*vmSlice)(nil))},
		{name: "empty", value: newByteSliceHeaderValue(byteSliceType, []byte{}, 0, 0)},
		{name: "bytes", value: newByteSliceHeaderValue(byteSliceType, []byte("mini"), 4, 4), want: "mini"},
		{name: "values", value: newSliceValue(byteSliceType, []vmValue{newVMValue("Uint8", uint64('g')), newVMValue("Uint8", uint64('o'))}), want: "go"},
	}
	for _, test := range tests {
		slice, err := ffiPayloadSlice(test.value)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		got, err := copyFFIPayload(nil, slice)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if string(got) != test.want {
			t.Fatalf("%s: payload = %q, want %q", test.name, got, test.want)
		}
	}

	identity := types.TypeKey{ModulePath: "example/ffi", DeclID: "Bytes"}
	node := types.TypeNode{ID: "decl.Bytes", Kind: types.Named, Identity: identity, Underlying: ref}
	if err := table.Add(node); err != nil {
		t.Fatal(err)
	}
	defined := runtimeTypeWithTable(types.Ref(node), table)
	if payload, err := ffiPayloadSlice(newVMValue(defined, (*vmSlice)(nil))); err != nil || payload != nil {
		t.Fatalf("defined nil byte slice = %v, %v", payload, err)
	}
	aliasNode := types.TypeNode{
		ID: "decl.ByteAlias", Kind: types.Named,
		Identity: types.TypeKey{ModulePath: "example/ffi", DeclID: "ByteAlias"},
		Alias:    true, AliasTarget: ref, Underlying: ref,
	}
	if err := table.Add(aliasNode); err != nil {
		t.Fatal(err)
	}
	alias := runtimeTypeWithTable(types.Ref(aliasNode), table)
	if payload, err := ffiPayloadSlice(newVMValue(alias, (*vmSlice)(nil))); err != nil || payload != nil {
		t.Fatalf("alias nil byte slice = %v, %v", payload, err)
	}

	incomplete := vmType{descriptor: &runtimeTypeDescriptor{Ref: ref, text: "Slice<Uint8>"}}
	if _, err := ffiPayloadSlice(newVMValue(incomplete, (*vmSlice)(nil))); err == nil {
		t.Fatal("tableless composite type was accepted through its display text")
	}
}

func TestPendingFFICallDetachesCompletionRelay(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	machine := &vm{ffiCalls: make(map[*pendingFFICall]struct{})}
	hostCancels := 0
	pending := &pendingFFICall{vm: machine, cancel: cancel, call: ffi.CancelFunc(func() { hostCancels++ })}
	relay := &ffiCompletionRelay{pending: pending}
	pending.relay = relay
	machine.ffiCalls[pending] = struct{}{}
	machine.pendingEvents.Add(1)

	pending.stop()
	pending.stop()
	relay.complete(ffi.Result{Payload: []byte("late")})

	relay.mu.Lock()
	attached := relay.pending != nil
	relay.mu.Unlock()
	if attached || pending.vm != nil || pending.scope != nil || pending.call != nil || pending.relay != nil {
		t.Fatalf("canceled call retained runtime state: %#v", pending)
	}
	if pending.state != pendingFFICanceled || len(machine.ffiCalls) != 0 || machine.pendingEvents.Load() != 0 || hostCancels != 1 {
		t.Fatalf("canceled call state=%d calls=%d pending=%d host cancels=%d", pending.state, len(machine.ffiCalls), machine.pendingEvents.Load(), hostCancels)
	}
}

func TestPendingFFICallRejectsOversizedResponse(t *testing.T) {
	machine := &vm{limits: normalizeLimits(Limits{MaxBoundaryBytes: 4})}
	pending := &pendingFFICall{vm: machine, state: pendingFFIWaiting}
	pending.complete(ffi.Result{Payload: []byte("large")})
	pending.mu.Lock()
	result, state := pending.result, pending.state
	pending.mu.Unlock()
	if state != pendingFFIReady || result.Err == nil || len(result.Payload) != 0 {
		t.Fatalf("oversized completion = state %d, result %#v", state, result)
	}
}

func TestPendingFFICallTransfersBoundaryPayloadToGuest(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	module := newManagedValueTestModule()
	machine := module.vm
	machine.limits = normalizeLimits(Limits{MaxBoundaryBytes: 32, MaxGuestBytes: 1 << 20})
	machine.ffiCalls = make(map[*pendingFFICall]struct{})
	machine.owner.Store(true)
	pending := &pendingFFICall{vm: machine, cancel: cancel, state: pendingFFIWaiting, boundaryBytes: 4}
	relay := &ffiCompletionRelay{pending: pending}
	pending.relay = relay
	machine.ffiCalls[pending] = struct{}{}
	machine.pendingEvents.Store(1)
	machine.pendingBoundaryBytes.Store(4)
	payload := []byte("done")
	pending.complete(ffi.Result{Payload: payload})
	if got := machine.pendingBoundaryBytes.Load(); got != 8 {
		t.Fatalf("pending boundary bytes = %d, want 8", got)
	}
	values, ready, err := pending.materializeForFrame(module, nil)
	if err != nil || !ready || len(values) != 3 {
		t.Fatalf("take = %#v, %v, %v", values, ready, err)
	}
	payload[0] = 'x'
	slice, err := ffiPayloadSlice(values[0])
	if err != nil {
		t.Fatal(err)
	}
	guest, err := copyFFIPayload(module, slice)
	if err != nil || string(guest) != "done" {
		t.Fatalf("guest reply aliases host input: %q, %v", guest, err)
	}
	if machine.pendingEvents.Load() != 0 || machine.pendingBoundaryBytes.Load() != 0 || len(machine.ffiCalls) != 0 {
		t.Fatalf("settled FFI retained pending state: events=%d bytes=%d calls=%d", machine.pendingEvents.Load(), machine.pendingBoundaryBytes.Load(), len(machine.ffiCalls))
	}
}

func TestPendingFFIMaterializePublishesAllGuestResultsBeforeConsume(t *testing.T) {
	module := newManagedValueTestModule()
	machine := module.vm
	machine.limits = normalizeLimits(Limits{MaxBoundaryBytes: 32, MaxGuestBytes: 1 << 20})
	machine.ffiCalls = make(map[*pendingFFICall]struct{})
	_, cancel := context.WithCancel(t.Context())
	pending := &pendingFFICall{vm: machine, cancel: cancel, state: pendingFFIWaiting, boundaryBytes: 5}
	pending.relay = &ffiCompletionRelay{pending: pending}
	machine.ffiCalls[pending] = struct{}{}
	machine.pendingEvents.Store(1)
	machine.pendingBoundaryBytes.Store(5)
	pending.complete(ffi.Result{Payload: []byte("reply")})

	values, ready, err := pending.materializeForFrame(module, nil)
	if err != nil || !ready || len(values) != 3 {
		t.Fatalf("materialize = %#v, %v, %v", values, ready, err)
	}
	if pending.state != pendingFFIConsumed || !values[0].ref.valid() || !values[1].ref.valid() {
		t.Fatalf("materialization consumed before publication: state=%d values=%#v", pending.state, values)
	}
	payload, ok := materializeManagedSlice(values[0])
	if !ok || string(payload.bytes()) != "reply" {
		t.Fatalf("managed FFI payload = %#v", payload)
	}
	message, ok := materializeManagedString(values[1])
	if !ok || message != "" {
		t.Fatalf("managed FFI message = %q, %t", message, ok)
	}
	if machine.pendingEvents.Load() != 0 || machine.pendingBoundaryBytes.Load() != 0 || len(machine.ffiCalls) != 0 {
		t.Fatalf("materialization retained pending state: events=%d boundary=%d calls=%d", machine.pendingEvents.Load(), machine.pendingBoundaryBytes.Load(), len(machine.ffiCalls))
	}
}

func TestPendingFFIMaterializeRetainsReadyReplyWhenGuestBuildFails(t *testing.T) {
	module := newManagedValueTestModule()
	module.vm.limits = normalizeLimits(Limits{MaxBoundaryBytes: 32, MaxGuestBytes: 1 << 20})
	module.vm.heap.maxGuestBytes = 40
	machine := module.vm
	machine.ffiCalls = make(map[*pendingFFICall]struct{})
	_, cancel := context.WithCancel(t.Context())
	pending := &pendingFFICall{vm: machine, cancel: cancel, state: pendingFFIWaiting, boundaryBytes: 5}
	pending.relay = &ffiCompletionRelay{pending: pending}
	machine.ffiCalls[pending] = struct{}{}
	machine.pendingEvents.Store(1)
	machine.pendingBoundaryBytes.Store(5)
	pending.complete(ffi.Result{Payload: []byte("reply")})

	values, ready, err := pending.materializeForFrame(module, nil)
	if ready || err == nil || values != nil {
		t.Fatalf("failed materialization = %#v, %v, %v", values, ready, err)
	}
	if pending.state != pendingFFIReady {
		t.Fatalf("failed materialization consumed reply: state=%d", pending.state)
	}
	pending.stop()
	if machine.pendingEvents.Load() != 0 || machine.pendingBoundaryBytes.Load() != 0 || len(machine.ffiCalls) != 0 {
		t.Fatalf("failed materialization retained pending state: events=%d boundary=%d calls=%d", machine.pendingEvents.Load(), machine.pendingBoundaryBytes.Load(), len(machine.ffiCalls))
	}
}

func TestStartFFICallRejectsOversizedRequest(t *testing.T) {
	machine := &vm{limits: normalizeLimits(Limits{MaxBoundaryBytes: 4})}
	scheduler := &executionMachine{vm: machine, scopes: map[int64]*executionScope{
		1: {id: 1, done: make(chan struct{}), budget: &executionBudget{}},
	}}
	machine.machine = scheduler
	if _, err := machine.startFFICall(machine.machine.scope(1), "example", nil, newByteSliceValue("Slice<Uint8>", "large"), nil); err == nil {
		t.Fatal("oversized FFI request was accepted")
	}
	if machine.pendingEvents.Load() != 0 || len(machine.ffiCalls) != 0 {
		t.Fatalf("rejected FFI request changed runtime state: pending=%d calls=%d", machine.pendingEvents.Load(), len(machine.ffiCalls))
	}
}

func TestBackgroundFFICallOutlivesInvocationAndReleasesWithScope(t *testing.T) {
	artifact := lifecycleArtifact(testMicroCode([]string{"String", "Slice<Uint8>", "Slice<Uint8>", "String", "Int", "Int", "Bool"}, []ir.Instruction{
		{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("String")}},
		{Op: ir.OpConvert, Payload: ir.TypePayload{Type: testType("Slice<Uint8>")}},
		{Op: ir.OpCallImport, Payload: ir.CallImportPayload{Name: "host.call_bytes_v1", Signature: "function(String, Slice<Uint8>) tuple(Slice<Uint8>, String, Int)"}},
		{Op: ir.OpZero, Payload: testTypePayload("Int")},
		{Op: ir.OpBinary, Payload: ir.OperatorPayload{Operator: "=="}},
		{Op: ir.OpStoreGlobal, Payload: ir.GlobalPayload{Global: "global.completed"}},
		{Op: ir.OpJump, Payload: ir.JumpPayload{Target: 7}},
		{Op: ir.OpJump, Payload: ir.JumpPayload{Target: 8}},
		{Op: ir.OpReturn, Payload: ir.ReturnPayload{}},
	}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {[]uint32{testConstantOperand(1)}, {1}}, {{0, 1}, {2, 3, 4}}, {nil, {5}}, {{4, 5}, {6}}, {{6}, nil}, {{testReleaseOperand(3)}, nil}, {{testReleaseOperand(2)}, nil}, {nil, nil}}))
	artifact.Constants = []ir.Constant{
		{ID: "const.route", Type: testType("String"), Value: json.RawMessage(`"background"`)},
		{ID: "const.payload", Type: testType("Slice<Uint8>"), Value: json.RawMessage(`null`)},
	}
	program := patchTestProgram(t, artifact, "background-ffi")
	completions := make(chan ffi.Completion, 2)
	var canceled atomic.Int32
	bridge := ffi.CallFunc(func(_ context.Context, request ffi.Request, complete ffi.Completion) (ffi.Call, error) {
		if request.Route != "background" {
			t.Fatalf("request route = %q", request.Route)
		}
		completions <- complete
		return ffi.CancelFunc(func() { canceled.Add(1) }), nil
	})
	instance, err := program.Instantiate(context.Background(), InstanceOptions{FFI: bridge})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)

	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	stats, err := execution.ScopeStats(context.Background())
	if err != nil || stats.RootState != ExecutionCompleted || stats.Tasks != 1 || stats.FFICalls != 1 {
		t.Fatalf("pending FFI scope = %#v, %v", stats, err)
	}
	var complete ffi.Completion
	select {
	case complete = <-completions:
	case <-time.After(time.Second):
		t.Fatal("background FFI call was not started")
	}
	complete(ffi.Result{Payload: []byte("done")})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stats, err = execution.WaitScope(ctx)
	if err != nil || !stats.Done || stats.Tasks != 0 || stats.FFICalls != 0 {
		t.Fatalf("completed FFI scope = %#v, %v", stats, err)
	}
	if err := instance.vm.enterOwnerContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	completed := instance.vm.rootModule().state.globals["global.completed"].load()
	instance.vm.leaveOwner()
	if value, _ := completed.Data.(bool); !value {
		t.Fatalf("background completion flag = %#v", completed)
	}

	canceledExecution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := canceledExecution.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case complete = <-completions:
	case <-time.After(time.Second):
		t.Fatal("second background FFI call was not started")
	}
	canceledExecution.Cancel()
	if _, err := canceledExecution.WaitScope(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait canceled FFI scope = %v", err)
	}
	complete(ffi.Result{Payload: []byte("late")})
	runtimeStats, err := instance.RuntimeStats(context.Background())
	if err != nil || runtimeStats.ActiveScopes != 0 || runtimeStats.PendingFFICalls != 0 || canceled.Load() != 1 {
		t.Fatalf("canceled FFI runtime = %#v, cancel=%d, %v", runtimeStats, canceled.Load(), err)
	}
}

func TestFFIReplyReservationCancellationRace(t *testing.T) {
	machine := &vm{limits: normalizeLimits(Limits{MaxBoundaryBytes: 128})}
	scope := &executionScope{id: 1, tasks: 1, done: make(chan struct{}), budget: &executionBudget{}}
	machine.machine = &executionMachine{vm: machine, scopes: map[int64]*executionScope{1: scope}}
	for i := range 64 {
		var deliver ffi.Completion
		var discarded atomic.Int32
		pending, err := machine.startHostOperation(scope, 32, vmValue{}, func(ctx context.Context, done ffi.Completion) (ffi.Call, error) {
			if grant := ffi.ReserveReply(ctx, 128); grant != 96 {
				t.Fatalf("grant = %d", grant)
			}
			deliver = done
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		finished := make(chan struct{})
		go func() {
			<-ready
			deliver(ffi.Result{Payload: make([]byte, (i*37)%120), Discard: func() { discarded.Add(1) }})
			close(finished)
		}()
		switch i % 3 {
		case 0:
			pending.stop()
			close(ready)
		case 1:
			close(ready)
			<-finished
			pending.stop()
		default:
			close(ready)
			pending.stop()
		}
		<-finished
		if discarded.Load() != 1 || machine.pendingBoundaryBytes.Load() != 0 || machine.pendingEvents.Load() != 0 || len(machine.ffiCalls) != 0 {
			t.Fatalf("iteration %d: discards=%d bytes=%d events=%d", i, discarded.Load(), machine.pendingBoundaryBytes.Load(), machine.pendingEvents.Load())
		}
	}
}
