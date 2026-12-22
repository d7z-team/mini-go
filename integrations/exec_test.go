//go:build unix

package integrations_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
)

func TestLostStartReply(t *testing.T) {
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == "hold" {
		time.Sleep(10 * time.Second)
		return
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const module = "integration/host-boundary"
	engine := newIntegrationEngine(t, "testdata/execution/host_boundary", module, target.Target{})
	program, checked, err := engine.Compile(module, minigo.EntryPoint{Name: "start", Function: "StartChild"})
	if err != nil || !checked.OK() {
		t.Fatalf("compile: %v %+v", err, checked.Diagnostics)
	}

	// Lose the final reply after the host has actually launched the child.
	var pid, starts atomic.Int64
	loseReply := func(ctx context.Context, call rpc.Call, next rpc.UnaryInvoker) (*rpc.Result, error) {
		result, err := next(ctx, call)
		if call.Method.ID != "std.process.v1::Child.Start" || err != nil {
			return result, err
		}
		starts.Add(1)
		values, err := result.Encoded.Values()
		if err != nil {
			return nil, err
		}
		pid.Store(values[0].Data.(int64))
		return nil, rpc.StatusError{Code: rpc.CodeUnavailable, Message: "lost reply"}
	}
	bridge, err := host.NewDefault(host.DefaultOptions{
		// Inherited environment data belongs to the provider and can exceed one RPC message.
		Limits: rpc.Limits{MaxMessageBytes: 16 << 10},
		Exec: &exechost.Options{
			Programs: []string{path},
			Environ:  []string{"PADDING=" + strings.Repeat("x", 32<<10)},
		},
		Interceptors: []rpc.UnaryInterceptor{loseReply},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{FFI: bridge})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	result, err := instance.Call(t.Context(), "start", runtime.HostString(path))
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := result.Values[0].Bool(); !ok || starts.Load() != 1 || pid.Load() <= 0 {
		t.Fatalf("result %v, starts %d, pid %d", result.Values, starts.Load(), pid.Load())
	}
	// The prepared handle must have been dropped before instance shutdown.
	if err := syscall.Kill(int(pid.Load()), 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("child after Start failed: %v", err)
	}
}
