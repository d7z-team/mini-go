package runtime

import (
	"encoding/json"
	"slices"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func FuzzPrivateExecutionSafepoints(f *testing.F) {
	decoder := openExecutionVectors(f)
	programs := make(map[string]*Program)
	names := []string{"stdlib_typed_views", "typed_places", "stdlib_execution_regions", "instruction_control", "optimization_calls"}
	for decoder.More() {
		var vector struct {
			Name         string          `json:"name"`
			Optimization int             `json:"optimization"`
			Image        json.RawMessage `json:"image"`
		}
		if err := decoder.Decode(&vector); err != nil {
			f.Fatal(err)
		}
		if vector.Optimization != 2 || !slices.Contains(names, vector.Name) {
			continue
		}
		var image ir.ExecutionImage
		if err := json.Unmarshal(vector.Image, &image); err != nil {
			f.Fatal(err)
		}
		var err error
		programs[vector.Name], err = LoadExecutionImage(image)
		if err != nil {
			f.Fatal(err)
		}
		if vector.Name == "typed_places" || vector.Name == "optimization_calls" {
			image.CodeMode = ir.CodeFixed
			image.Hash, err = ir.HashExecutionImage(image)
			if err != nil {
				f.Fatal(err)
			}
			programs[vector.Name+"_fixed"], err = LoadExecutionImage(image)
			if err != nil {
				f.Fatal(err)
			}
		}
	}
	names = append(names, "typed_places_fixed", "optimization_calls_fixed")
	for _, name := range names {
		if programs[name] == nil {
			f.Fatalf("execution fixture %s is missing", name)
		}
	}
	f.Add([]byte{1, 7, 31})
	f.Add([]byte{255, 0, 3, 32})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, pattern []byte) {
		if len(pattern) > 64 {
			pattern = pattern[:64]
		}
		for _, name := range names {
			program := programs[name]
			var wantSteps int
			var wantAllocated int64
			for _, observe := range []bool{false, true} {
				options := InstanceOptions{}
				if observe {
					options.GuestProfile = GuestProfileOptions{SampleEvery: 1, MaxEntries: 128}
				}
				instance, err := program.Instantiate(t.Context(), options)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := instance.Close(); err != nil {
						t.Error(err)
					}
				})
				instance.supervisor.Load().stop()
				instance.vm.heap.poisonCollected = true
				execution, err := instance.Start("default")
				if err != nil {
					t.Fatal(err)
				}
				total := 0
				for iteration := 0; ; iteration++ {
					var choice byte
					if len(pattern) != 0 {
						choice = pattern[iteration%len(pattern)]
					}
					quantum := 1 + int(choice&31)
					if choice&64 != 0 {
						instance.vm.heap.collectionRequested.Store(true)
					}
					state, steps, err := execution.PollSteps(quantum)
					if err != nil || steps < 0 || steps > quantum {
						t.Fatalf("poll(%d): %d, %v", quantum, steps, err)
					}
					total += steps
					if state == ExecutionCompleted {
						break
					}
					if steps == 0 {
						t.Fatalf("private execution stalled in %s", state)
					}
					if choice&128 != 0 {
						if err := instance.vm.enterOwnerContext(t.Context()); err != nil {
							t.Fatal(err)
						}
						err := instance.vm.collectMajorManaged()
						instance.vm.leaveOwner()
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				result, err := execution.Result()
				if err != nil || len(result.Values) != 1 {
					t.Fatalf("result: %v, %v", result.Values, err)
				}
				if value, ok := result.Values[0].Int64(); !ok || value != 42 {
					t.Fatalf("result: %v", result.Values)
				}
				if observe && total != wantSteps {
					t.Fatalf("observed work %d, private work %d", total, wantSteps)
				}
				wantSteps = total
				stats, err := instance.RuntimeStats(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if observe && stats.TotalGuestAllocatedBytes != wantAllocated {
					t.Fatalf("%s observed allocation %d, private allocation %d", name, stats.TotalGuestAllocatedBytes, wantAllocated)
				}
				wantAllocated = stats.TotalGuestAllocatedBytes
			}
		}
	})
}
