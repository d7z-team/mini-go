package integrations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

func newIntegrationEngine(t *testing.T, directory, modulePath string, buildTarget target.Target) *minigo.Engine {
	t.Helper()
	sources, err := workspace.DiscoverIndexedSourceTree(os.DirFS(filepath.Join("testdata", directory)), ".", modulePath)
	if err != nil {
		t.Fatal(err)
	}
	cacheRoot, err := cache.ResolveDiskRoot("")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := minigo.New(minigo.Config{Sources: sources, Target: buildTarget, Cache: cache.NewDiskBackend(cacheRoot)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Errorf("close engine: %v", err)
		}
	})
	return engine
}

func callIntegrationEntry(t *testing.T, program *minigoruntime.Program, entry string, args ...minigoruntime.HostValue) minigoruntime.HostValue {
	t.Helper()
	instance, err := program.Instantiate(context.Background(), minigoruntime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	result, err := instance.Call(context.Background(), entry, args...)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Values) != 1 {
		t.Fatalf("entry %q returned %#v", entry, result.Values)
	}
	return result.Values[0]
}

func requireIntegrationInt(t *testing.T, value minigoruntime.HostValue, want int64) {
	t.Helper()
	got, ok := value.Int64()
	if !ok || got != want {
		t.Fatalf("result = %#v, want %d", value, want)
	}
}

func requirePausedPatchIntResults(t *testing.T, before, after *minigoruntime.Program, module, source string, activeResult, newResult int64) {
	t.Helper()
	instance, err := before.Instantiate(t.Context(), minigoruntime.InstanceOptions{Debugger: minigoruntime.NewDebugger()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := instance.Close(); err != nil {
			t.Error(err)
		}
	})
	line := 0
	for index, text := range strings.Split(source, "\n") {
		if strings.Contains(text, "// pause") {
			line = index + 1
		}
	}
	points, err := instance.SetBreakpoints(module, "main.mgo", []int{line})
	if err != nil || len(points) != 1 || !points[0].Verified {
		t.Fatalf("breakpoint: %v %+v", err, points)
	}
	execution, err := instance.Start("run")
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := execution.PollSteps(1000)
	if err != nil || state != minigoruntime.ExecutionPaused {
		t.Fatalf("pause: %s %v", state, err)
	}
	plan, err := instance.PreparePatch(t.Context(), after)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	if _, err := instance.ApplyPatch(plan); err != nil {
		t.Fatal(err)
	}
	if _, err := instance.SetBreakpoints(module, "main.mgo", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.Continue(); err != nil {
		t.Fatal(err)
	}
	result, err := execution.Wait(t.Context())
	if err != nil || len(result.Values) != 1 {
		t.Fatalf("active result: %v %v", result.Values, err)
	}
	requireIntegrationInt(t, result.Values[0], activeResult)
	result, err = instance.Call(t.Context(), "run")
	if err != nil || len(result.Values) != 1 {
		t.Fatalf("new result: %v %v", result.Values, err)
	}
	requireIntegrationInt(t, result.Values[0], newResult)
}
