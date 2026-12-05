package stdlib_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/compiler"
	miniruntime "github.com/d7z-team/mini-go/runtime"
)

type uuidEntropy struct {
	fail    bool
	blocked atomic.Bool
	entered chan struct{}
}

func (reader *uuidEntropy) Read(data []byte) (int, error) {
	if reader.fail {
		return 0, errors.New("uuid entropy unavailable")
	}
	for i := range data {
		data[i] = 0x5a
	}
	return len(data), nil
}

func (reader *uuidEntropy) ReadContext(ctx context.Context, data []byte) (int, error) {
	if reader.entered != nil && reader.blocked.CompareAndSwap(false, true) {
		close(reader.entered)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return reader.Read(data)
}

func TestUUIDCancelDuringEntropyLeavesInstanceReusable(t *testing.T) {
	program := prepareStdlibProgram(t, compiler.CodeFixed, "example/uuid-cancel", `package main
import "uuid"
func Generate() string { return uuid.NewV7().String() }
`, []compiler.EntryPoint{{Name: "v7", Function: "Generate"}})
	entropy := &uuidEntropy{entered: make(chan struct{})}
	instance, err := program.Instantiate(t.Context(), miniruntime.InstanceOptions{Entropy: entropy})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	execution, err := instance.Start("v7")
	if err != nil {
		t.Fatal(err)
	}
	for state := miniruntime.ExecutionRunning; state == miniruntime.ExecutionRunning; {
		state, _, err = execution.PollSteps(1024)
		if err != nil {
			t.Fatal(err)
		}
		if state != miniruntime.ExecutionRunning && state != miniruntime.ExecutionPending {
			t.Fatalf("UUID execution reached %v before entropy read", state)
		}
	}
	select {
	case <-entropy.entered:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	execution.Cancel()
	if execution.State() != miniruntime.ExecutionCanceled {
		t.Fatalf("canceled UUID state: %v", execution.State())
	}
	result, err := instance.Call(t.Context(), "v7")
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := result.Values[0].StringValue(); !ok || len(value) != 36 {
		t.Fatalf("UUID after canceled entropy read: %v", result.Values)
	}
}

type uuidClock struct {
	*miniruntime.ManualClock
	now time.Time
}

func (clock *uuidClock) Now() time.Time { return clock.now }

func TestUUIDHostFailureClockAndInstanceState(t *testing.T) {
	program := prepareStdlibProgram(t, compiler.CodeFixed, "example/uuid-host", `package main
import "uuid"
func Generate() (text string) {
 defer func() { if recover() != nil { text = "entropy failure" } }()
 return uuid.NewV7().String()
}
func Random() (text string) {
 defer func() { if recover() != nil { text = "entropy failure" } }()
 return uuid.NewV4().String()
}
`, []compiler.EntryPoint{{Name: "v7", Function: "Generate"}, {Name: "v4", Function: "Random"}})
	clock := &uuidClock{ManualClock: miniruntime.NewManualClock(time.Unix(100, 0)), now: time.Unix(100, 0)}
	entropy := &uuidEntropy{fail: true}
	instance, err := program.Instantiate(t.Context(), miniruntime.InstanceOptions{Clock: clock, Entropy: entropy})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	for _, entry := range []string{"v4", "v7"} {
		result, err := instance.Call(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		text, ok := result.Values[0].StringValue()
		if !ok || text != "entropy failure" {
			t.Fatalf("%s accepted entropy failure", entry)
		}
	}
	entropy.fail = false
	generate := func(vm *miniruntime.Instance) string {
		t.Helper()
		result, err := vm.Call(t.Context(), "v7")
		if err != nil {
			t.Fatal(err)
		}
		value, ok := result.Values[0].StringValue()
		if !ok {
			t.Fatal("UUID result is not text")
		}
		return value
	}
	first := generate(instance)
	other, err := program.Instantiate(t.Context(), miniruntime.InstanceOptions{Clock: clock, Entropy: &uuidEntropy{}})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if isolated := generate(other); isolated != first {
		t.Fatalf("failed entropy advanced state or state shared: %s != %s", isolated, first)
	}
	if second := generate(instance); second <= first {
		t.Fatal("same-time UUIDs not ordered")
	}
	clock.now = time.Unix(99, 0)
	if rollback := generate(instance); rollback >= first {
		t.Fatal("clock rollback did not follow timestamp")
	}
}

type shortEntropy struct{}

func (shortEntropy) Read(data []byte) (int, error) {
	copy(data, []byte{1, 2, 3, 4})
	return 2, errors.New("short entropy read")
}

func TestEntropyFailureWritesOnlyReportedPrefix(t *testing.T) {
	program := prepareStdlibProgram(t, compiler.CodeFixed, "example/short-entropy", `package main
import "crypto/rand"
func Read() int {
    b:=[]byte{7,7,7,7}
    n,err:=rand.Reader.Read(b[1:])
    if err==nil || b[0]!=7 || b[1]!=1 || b[2]!=2 || b[3]!=7 { return -1 }
    return n
}`, []compiler.EntryPoint{{Name: "read", Function: "Read"}})
	vm, err := program.Instantiate(t.Context(), miniruntime.InstanceOptions{Entropy: shortEntropy{}})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	result, err := vm.Call(t.Context(), "read")
	if err != nil {
		t.Fatal(err)
	}
	if count, ok := result.Values[0].Int64(); !ok || count != 2 {
		t.Fatalf("partial entropy count = %d, want 2", count)
	}
}
