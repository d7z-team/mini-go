package runtime

import (
	"context"
	"maps"
	"sort"
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func FuzzPatchTransaction(f *testing.F) {
	for _, seed := range []struct {
		oldDelta, newDelta       int64
		mutation, apply, symbols uint8
	}{{1, 2, 0, 0, 0}, {-3, 5, 1, 0, 1}, {1, 2, 2, 0, 2}, {1, 2, 3, 0, 3}, {1, 2, 4, 0, 0}, {1, 2, 5, 0, 1}, {1, 2, 6, 0, 2}, {1, 2, 7, 0, 3}, {1, 2, 0, 1, 0}, {1, 2, 0, 2, 1}, {1, 2, 0, 3, 2}} {
		f.Add(seed.oldDelta, seed.newDelta, seed.mutation, seed.apply, seed.symbols)
	}
	f.Fuzz(func(t *testing.T, oldInput, newInput int64, mutationInput, applyInput, symbolInput uint8) {
		oldDelta, newDelta := oldInput%1000, newInput%1000
		if newDelta == oldDelta {
			newDelta++
		}
		mutationMode, applyMode := mutationInput%8, applyInput%3
		base := patchTestProgram(t, patchGlobalArtifact(oldDelta), "fuzz-base")
		if symbolInput&1 != 0 {
			base = base.WithoutSymbols()
		}
		targetArtifact := patchGlobalArtifact(newDelta)
		compatible := mutationMode != 4
		switch mutationMode {
		case 1:
			targetArtifact.Functions = append(targetArtifact.Functions, ir.Function{
				ID: "fn.added", Signature: testSignature("function() Void"),
				Code: testMicroCode([]string{}, []ir.Instruction{{Op: ir.OpReturn, Payload: ir.ReturnPayload{}}}, [][2][]uint32{{nil, nil}}),
			})
		case 2:
			targetArtifact.Globals[0].Type = testType("String")
			targetArtifact.Functions[0].Code = testMicroCode([]string{"Int64"}, []ir.Instruction{{Op: ir.OpZero, Payload: testTypePayload("Int64")}, {Op: ir.OpReturn, Payload: ir.ReturnPayload{ResultCount: 1}}}, [][2][]uint32{{nil, {0}}, {{0}, nil}})
		case 3:
			targetArtifact.Exports = nil
		case 5:
			targetArtifact.Module.Package = "changed"
		case 6:
			targetArtifact.Globals[0].ID = "global.changed"
			for index := range targetArtifact.Functions[0].Code.Descriptors.Global {
				targetArtifact.Functions[0].Code.Descriptors.Global[index].Global = "global.changed"
			}
		case 7:
			targetArtifact.Globals = append(targetArtifact.Globals, ir.Global{ID: "global.added", Type: testType("Int64")})
		}
		target := patchTestProgram(t, targetArtifact, "fuzz-target")
		if symbolInput&2 != 0 {
			target = target.WithoutSymbols()
		}
		target.code.image.Target.Tags = append([]string(nil), base.code.image.Target.Tags...)
		if mutationMode == 4 {
			target.code.image.Root = "fuzz/other"
		}

		instance, err := base.Instantiate(context.Background(), InstanceOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cleanupTestInstance(t, instance)
		first, err := instance.Call(context.Background(), "run")
		if err != nil {
			t.Fatal(err)
		}
		if value, ok := first.Values[0].Int64(); !ok || value != oldDelta {
			t.Fatalf("initial value = %#v, want %d", first.Values, oldDelta)
		}
		cell := instance.vm.rootModule().state.globals["global.total"]
		baseRevision := instance.Revision()
		baseRevisionState := instance.vm.revision.Load()
		baseEntries := maps.Clone(baseRevisionState.code.entries)
		plan, err := instance.PreparePatch(context.Background(), target)
		if !compatible {
			if err == nil {
				t.Fatalf("mutation mode %d unexpectedly prepared", mutationMode)
			}
			requireUnchangedPatchInstance(t, instance, baseRevision, baseRevisionState, cell, baseEntries, oldDelta+oldDelta)
			return
		}
		if err != nil {
			t.Fatalf("valid mutation failed to prepare: %v", err)
		}

		switch applyMode {
		case 0:
			if _, err := instance.ApplyPatch(plan); err != nil {
				t.Fatal(err)
			}
			if instance.Revision().SymbolsHash != target.SymbolsHash() {
				t.Fatalf("patched symbols = %q, want %q", instance.Revision().SymbolsHash, target.SymbolsHash())
			}
			globalID := "global.total"
			preserved := mutationMode != 2 && mutationMode != 6
			if mutationMode == 6 {
				globalID = "global.changed"
			}
			reused := instance.vm.rootModule().state.globals[globalID] == cell
			if reused != preserved {
				t.Fatalf("global reuse for mutation %d = %v, want %v", mutationMode, reused, preserved)
			}
			result, err := instance.Call(context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			want := oldDelta + newDelta
			if mutationMode == 2 {
				want = 0
			} else if mutationMode == 6 {
				want = newDelta
			}
			if value, ok := result.Values[0].Int64(); !ok || value != want {
				t.Fatalf("patched value = %#v, want %d", result.Values, want)
			}
		case 1:
			instance.vm.rootModule().state.beginInitialization()
			_, err := instance.ApplyPatch(plan)
			state := instance.vm.rootModule().state
			state.finishInitialization(nil)
			state.initState = moduleUninitialized
			if patchErrorCode(err) != "module_initializing" {
				t.Fatalf("initializing patch error = %v", err)
			}
			requireUnchangedPatchInstance(t, instance, baseRevision, baseRevisionState, cell, baseEntries, oldDelta+oldDelta)
		case 2:
			if err := plan.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := instance.ApplyPatch(plan); patchErrorCode(err) != "invalid_plan" {
				t.Fatalf("closed patch error = %v", err)
			}
			requireUnchangedPatchInstance(t, instance, baseRevision, baseRevisionState, cell, baseEntries, oldDelta+oldDelta)
		}
	})
}

func FuzzPatchCapabilityTransaction(f *testing.F) {
	f.Add("console", "filesystem", false)
	f.Add("console", "console", true)
	f.Add("", "entropy", true)
	f.Fuzz(func(t *testing.T, baseName, targetName string, installTarget bool) {
		if len(baseName) > 128 || len(targetName) > 128 {
			t.Skip()
		}
		baseName = strings.TrimSpace(baseName)
		targetName = strings.TrimSpace(targetName)
		base := patchTestProgram(t, patchGlobalArtifact(1), "capability-fuzz-base")
		if baseName != "" {
			base.code.image.Capabilities = []string{baseName}
		}
		target := patchTestProgram(t, patchGlobalArtifact(2), "capability-fuzz-target")
		capabilities := []string{}
		if baseName != "" {
			capabilities = append(capabilities, baseName)
		}
		if targetName != "" && targetName != baseName {
			capabilities = append(capabilities, targetName)
		}
		sort.Strings(capabilities)
		target.code.image.Capabilities = capabilities
		installed := []string{}
		if baseName != "" {
			installed = append(installed, baseName)
		}
		if installTarget && targetName != "" && targetName != baseName {
			installed = append(installed, targetName)
		}
		instance, err := base.Instantiate(context.Background(), InstanceOptions{FFI: &instanceLifecycleBridge{capabilities: installed}})
		if err != nil {
			t.Fatal(err)
		}
		cleanupTestInstance(t, instance)
		cell := instance.vm.rootModule().state.globals["global.total"]
		before := instance.Revision()
		plan, err := instance.PreparePatch(context.Background(), target)
		available := targetName == "" || targetName == baseName || installTarget
		if !available {
			if patchErrorCode(err) != "capability_unavailable" {
				t.Fatalf("capability error = %v", err)
			}
			if instance.Revision() != before || instance.vm.rootModule().state.globals["global.total"] != cell {
				t.Fatal("failed capability patch changed revision or global slot")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := instance.ApplyPatch(plan); err != nil {
			t.Fatal(err)
		}
		if instance.Revision().Generation != before.Generation+1 || instance.vm.rootModule().state.globals["global.total"] != cell {
			t.Fatal("successful capability patch did not preserve state transaction")
		}
	})
}

func requireUnchangedPatchInstance(t *testing.T, instance *Instance, revision RevisionInfo, revisionState *instanceRevision, cell *slot, entries map[string]string, want int64) {
	t.Helper()
	if instance.Revision() != revision || instance.vm.rootModule().state.globals["global.total"] != cell ||
		instance.vm.revision.Load() != revisionState || !maps.Equal(instance.vm.revision.Load().code.entries, entries) {
		t.Fatal("failed patch changed revision, entry, or global slot")
	}
	result, err := instance.Call(context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := result.Values[0].Int64(); !ok || value != want {
		t.Fatalf("value after failed patch = %#v, want %d", result.Values, want)
	}
}
