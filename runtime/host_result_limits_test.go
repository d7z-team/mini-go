package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unsafe"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

const hostResultByteSliceType = "Slice<Uint8>"

func hostByteSliceResultProgram(t testing.TB, text string) *Program {
	t.Helper()
	const byteSlice = hostResultByteSliceType
	artifact := ir.NewArtifact("example/host-result", "result")
	artifact.Constants = []ir.Constant{{ID: "const.text", Type: testType("String"), Value: json.RawMessage(`"` + text + `"`)}}
	artifact.Functions = []ir.Function{{
		ID: "fn.entry", Signature: testSignature("function() " + byteSlice),
		Code: testMicroCode([]string{byteSlice}, []ir.Instruction{
			{Op: ir.OpConvert, Payload: testTypePayload(byteSlice)},
			{Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}},
		}, [][2][]uint32{{[]uint32{testConstantOperand(0)}, {0}}, {{0}, nil}}),
	}}
	return patchTestProgram(t, artifact, fmt.Sprintf("host-result:%x", sha256.Sum256([]byte(text))))
}

func TestResultSnapshotBudgetAndOwnership(t *testing.T) {
	const text = "snapshot contents"
	program := hostByteSliceResultProgram(t, text)
	exact := int64(unsafe.Sizeof(HostValue{})) + int64(len(text))
	for _, parallelism := range []int{1, 2} {
		for _, limit := range []int64{exact, exact - 1} {
			instance, err := program.Instantiate(t.Context(), InstanceOptions{
				Limits: Limits{MaxResultSnapshotBytes: limit}, Parallelism: parallelism,
			})
			if err != nil {
				t.Fatal(err)
			}
			cleanupTestInstance(t, instance)
			execution, err := instance.Start("run")
			if err != nil {
				t.Fatal(err)
			}
			result, err := execution.Wait(t.Context())
			var resource ResourceLimitError
			if limit == exact-1 && (!errors.As(err, &resource) || resource.Code != "execution.result_snapshot_limit" || len(result.Values) != 0) {
				t.Fatalf("snapshot limit: %+v, %v", result, err)
			}
			if limit == exact && (err != nil || len(result.Values) != 1) {
				t.Fatalf("snapshot at limit: %+v, %v", result, err)
			}
			if _, err := execution.WaitScope(t.Context()); execution.State() != ExecutionCompleted || err != nil {
				t.Fatalf("root state after capture: %v, %v", execution.State(), err)
			}
			var synchronous RunResult
			if limit == exact {
				replacement := hostByteSliceResultProgram(t, "replacement")
				plan, err := instance.PreparePatch(t.Context(), replacement)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := instance.ApplyPatch(plan); err != nil {
					t.Fatal(err)
				}
				synchronous, err = instance.Call(t.Context(), "run")
				if err != nil || len(synchronous.Values) != 1 {
					t.Fatalf("call after replacement: %+v, %v", synchronous, err)
				}
			}
			if err := instance.Close(); err != nil {
				t.Fatal(err)
			}
			if limit < exact {
				continue
			}
			if got, _ := synchronous.Values[0].Bytes(); string(got) != "replacement" {
				t.Fatalf("synchronous result after close: %q", got)
			}
			result.Values[0] = HostNil(hostResultByteSliceType)
			again, err := execution.Wait(t.Context())
			if err != nil || len(again.Values) != 1 {
				t.Fatalf("repeated wait: %+v, %v", again, err)
			}
			if got, _ := again.Values[0].Bytes(); string(got) != text {
				t.Fatalf("repeated wait after close: %q", got)
			}
			again.Values[0] = HostNil(hostResultByteSliceType)
			var readers sync.WaitGroup
			for range 4 {
				readers.Go(func() {
					next, err := execution.Result()
					if err != nil || len(next.Values) != 1 {
						t.Errorf("repeated result: %+v, %v", next, err)
						return
					}
					got, _ := next.Values[0].Bytes()
					if string(got) != text {
						t.Errorf("snapshot after close: %q", got)
					} else {
						got[0] = '!'
					}
				})
			}
			readers.Wait()
		}
	}
	values := []vmValue{newVMValue("String", text), newVMValue("String", text)}
	result, err := buildHostSnapshot(values, normalizeLimits(Limits{
		MaxBoundaryBytes:       int64(len("String") + len(text)),
		MaxResultSnapshotBytes: 2*exact - 1,
	}), nil)
	if !errors.As(err, new(ResourceLimitError)) || len(result.Values) != 0 {
		t.Fatalf("aggregate snapshot budget: %+v, %v", result, err)
	}
}

func TestDebuggerContinueReportsSnapshotFailureAfterGuestCompletion(t *testing.T) {
	artifact := patchGlobalArtifact(42)
	setTestInstructionLocations(t, &artifact, testInstructionLocation{function: "fn.entry", pc: 0, line: 5, column: 1})
	program := patchTestProgram(t, artifact, "debug-snapshot")
	instance, err := program.Instantiate(t.Context(), InstanceOptions{
		Debugger: NewDebugger(), Limits: Limits{MaxResultSnapshotBytes: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanupTestInstance(t, instance)
	if _, err := instance.SetBreakpoints(artifact.Module.Path, "main.mgo", []int{5}); err != nil {
		t.Fatal(err)
	}
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	if state, err := execution.Poll(); state != ExecutionPaused || err != nil {
		t.Fatalf("breakpoint: %s, %v", state, err)
	}
	result, err := execution.Continue()
	var limit ResourceLimitError
	if !errors.As(err, &limit) || limit.Code != "execution.result_snapshot_limit" || len(result.Values) != 0 {
		t.Fatalf("continue snapshot: %+v, %v", result, err)
	}
	if execution.State() != ExecutionCompleted || instance.State() != InstanceOpen {
		t.Fatalf("states after continue: %s, %s", execution.State(), instance.State())
	}
}

func FuzzHostSnapshotPollCancelRetry(f *testing.F) {
	program := hostByteSliceResultProgram(f, strings.Repeat("x", 256))
	f.Add([]byte{1, 1, 2}, uint8(255))
	f.Add([]byte{128, 1}, uint8(0))
	f.Fuzz(func(t *testing.T, events []byte, extra uint8) {
		if len(events) > 16 {
			events = events[:16]
		}
		minimum := int64(unsafe.Sizeof(HostValue{})) + 256
		instance, err := program.Instantiate(t.Context(), InstanceOptions{Limits: Limits{
			MaxResultSnapshotBytes: minimum - 128 + int64(extra),
		}})
		if err != nil {
			t.Fatal(err)
		}
		cleanupTestInstance(t, instance)
		execution, err := instance.Start("run")
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if terminalExecutionState(execution.State()) {
				break
			}
			if event&128 != 0 {
				execution.Cancel()
				break
			}
			if _, _, err := execution.pollSteps(t.Context(), 1+int(event%4), true); err != nil {
				t.Fatal(err)
			}
		}
		result, err := execution.Wait(t.Context())
		if execution.State() == ExecutionCanceled {
			if !errors.Is(err, context.Canceled) || len(result.Values) != 0 {
				t.Fatalf("canceled result: %+v, %v", result, err)
			}
		}
		result, err = instance.Call(t.Context(), "run")
		if extra >= 128 {
			if err != nil || len(result.Values) != 1 {
				t.Fatalf("retry: %+v, %v", result, err)
			}
			got, _ := result.Values[0].Bytes()
			if string(got) != strings.Repeat("x", 256) {
				t.Fatalf("retry bytes: %q", got)
			}
		} else {
			var limit ResourceLimitError
			if !errors.As(err, &limit) || limit.Code != "execution.result_snapshot_limit" || len(result.Values) != 0 {
				t.Fatalf("retry budget: %+v, %v", result, err)
			}
		}
	})
}

func BenchmarkCallHostByteSliceResult(b *testing.B) {
	program := hostByteSliceResultProgram(b, strings.Repeat("x", 4096))
	for _, limit := range []int64{4096 + int64(len(hostResultByteSliceType)), 1024} {
		b.Run(fmt.Sprintf("boundary-%d", limit), func(b *testing.B) {
			instance, err := program.Instantiate(b.Context(), InstanceOptions{Limits: Limits{MaxBoundaryBytes: limit}})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = instance.Close() })
			b.ReportAllocs()
			for b.Loop() {
				_, err := instance.Call(b.Context(), "run")
				if (err != nil) != (limit == 1024) {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestCallEnforcesHostByteSliceResultLimit(t *testing.T) {
	const text = "host boundary fixture"
	program := hostByteSliceResultProgram(t, text)
	const resultBytes = int64(len(text) + len(hostResultByteSliceType))
	for _, maxBytes := range []int64{resultBytes, resultBytes - 1} {
		t.Run(fmt.Sprintf("limit-%d", maxBytes), func(t *testing.T) {
			instance, err := program.Instantiate(t.Context(), InstanceOptions{Limits: Limits{MaxBoundaryBytes: maxBytes}})
			if err != nil {
				t.Fatal(err)
			}
			cleanupTestInstance(t, instance)
			result, err := instance.Call(t.Context(), "run")
			if maxBytes < resultBytes {
				if err == nil || !strings.Contains(err.Error(), "byte limit exceeded") || len(result.Values) != 0 {
					t.Fatalf("over host result limit: values=%d err=%v", len(result.Values), err)
				}
				return
			}
			if err != nil || len(result.Values) != 1 {
				t.Fatalf("at host result limit: values=%d err=%v", len(result.Values), err)
			}
			if value, ok := result.Values[0].Bytes(); !ok || string(value) != text {
				t.Fatalf("host result bytes = %q, want %q", value, text)
			}
		})
	}
}

func BenchmarkHostByteSliceResult(b *testing.B) {
	const maxPayload = 32
	for _, size := range []int{maxPayload, 1024, 4096} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			program := hostByteSliceResultProgram(b, strings.Repeat("x", size))
			instance, err := program.Instantiate(b.Context(), InstanceOptions{Limits: Limits{
				MaxBoundaryBytes: int64(maxPayload + len(hostResultByteSliceType)),
			}})
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := instance.Close(); err != nil {
					b.Error(err)
				}
			})
			execution, err := instance.Start("run")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := execution.waitValues(b.Context()); err != nil {
				b.Fatal(err)
			}
			wantError := size > maxPayload
			b.ReportAllocs()
			for b.Loop() {
				_, err := execution.Result()
				if (err != nil) != wantError {
					b.Fatalf("host result: %v, want error %t", err, wantError)
				}
			}
		})
	}
}
