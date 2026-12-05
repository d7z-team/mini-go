package integrations_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func TestCodeModesPreserveGlobalsAndCacheIdentity(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		results []int64
	}{
		{"local", []int64{635, 639}},
		{"exports", []int64{65, 65}},
	} {
		sources, err := workspace.DiscoverIndexedSourceTree(os.DirFS("testdata/code_mode/"+scenario.name), ".", "app")
		if err != nil {
			t.Fatal(err)
		}
		backend := cache.New(cache.NewMemoryBackend())
		for _, mode := range []compiler.CodeMode{compiler.CodeFixed, compiler.CodeReloadable} {
			for _, level := range []compiler.OptimizationLevel{compiler.OptimizationNone, compiler.OptimizationFull} {
				t.Run(fmt.Sprintf("%s/mode%d/O%d", scenario.name, mode, level), func(t *testing.T) {
					request := compiler.Request{Root: "app", Sources: sources, Cache: backend, CodeMode: mode, Optimization: level, EntryPoints: []compiler.EntryPoint{{Name: "run", Function: "Run"}}}
					cold, err := compiler.Prepare(request)
					if err != nil || cold.Image == nil || !cold.Checked.OK() {
						t.Fatalf("prepare: %v %+v", err, cold.Checked.Diagnostics)
					}
					warm, err := compiler.Prepare(request)
					if err != nil || warm.Image == nil || cold.Image.Hash != warm.Image.Hash || warm.Image.CodeMode != mode || warm.Checked.Stats.PrepareCacheHits == 0 {
						t.Fatalf("mode cache: %v %+v", err, warm)
					}
					program, err := runtime.LoadExecutionImage(*warm.Image)
					if err != nil {
						t.Fatal(err)
					}
					instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer instance.Close()
					for _, want := range scenario.results {
						result, err := instance.Call(t.Context(), "run")
						if err != nil {
							t.Fatal(err)
						}
						requireIntegrationInt(t, result.Values[0], want)
					}
				})
			}
		}
	}
}
