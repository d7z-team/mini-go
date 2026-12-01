package integrations_test

import (
	"context"
	"errors"
	"os"
	"testing"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func FuzzReflectChannelPollAndCancel(f *testing.F) {
	const root = "example/reflectchannel"
	sources, err := workspace.DiscoverIndexedSourceTree(os.DirFS("../testdata/runtime/source/stdlib_reflect_channel"), ".", root)
	if err != nil {
		f.Fatal(err)
	}
	disk, err := cache.ResolveDiskRoot("")
	if err != nil {
		f.Fatal(err)
	}
	engine, err := minigo.New(minigo.Config{Sources: sources, Cache: cache.NewDiskBackend(disk)})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() {
		if err := engine.Close(); err != nil {
			f.Error(err)
		}
	})
	program, checked, err := engine.Compile(root, minigo.EntryPoint{Name: "channel", Function: "Main"})
	if err != nil || program == nil {
		f.Fatalf("compile: %v, %v", err, checked.Diagnostics)
	}
	f.Add(uint8(1), uint16(0), false)
	f.Add(uint8(7), uint16(350), true)
	f.Add(uint8(31), uint16(1100), true)
	f.Fuzz(func(t *testing.T, size uint8, stop uint16, cancel bool) {
		instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := instance.Close(); err != nil {
				t.Error(err)
			}
		})
		run, err := instance.Start("channel")
		if err != nil {
			t.Fatal(err)
		}
		limit := 1 + int(size)%32
		total := 0
		for {
			state, steps, err := run.PollSteps(limit)
			if err != nil || steps > limit {
				t.Fatalf("poll(%d): %d, %v", limit, steps, err)
			}
			total += steps
			if state == runtime.ExecutionCompleted {
				result, err := run.Result()
				if err != nil {
					t.Fatal(err)
				}
				requireIntegrationInt(t, result.Values[0], 42)
				break
			}
			if cancel && total >= int(stop)%2048 {
				run.Cancel()
				if _, err := run.Wait(t.Context()); !errors.Is(err, context.Canceled) {
					t.Fatalf("wait after cancel: %v", err)
				}
				if _, err := run.WaitScope(t.Context()); !errors.Is(err, context.Canceled) {
					t.Fatalf("scope after cancel: %v", err)
				}
				next, err := instance.Call(t.Context(), "channel")
				if err != nil {
					t.Fatal(err)
				}
				requireIntegrationInt(t, next.Values[0], 42)
				break
			}
			if steps == 0 {
				t.Fatalf("channel rendezvous stalled in %s", state)
			}
		}
	})
}
