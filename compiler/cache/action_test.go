package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/d7z-team/mini-go/compiler/target"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestCompileActionLockSerializesSameKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := New(NewMemoryBackend())
		action := testCacheAction("example/main", "main", nil, nil)
		releaseFirst, err := store.LockCompile(t.Context(), action.Prepare())
		if err != nil {
			t.Fatal(err)
		}
		acquired := make(chan func())
		var wait sync.WaitGroup
		wait.Add(1)
		go func() {
			defer wait.Done()
			release, err := store.LockCompile(t.Context(), action.Prepare())
			if err != nil {
				t.Error(err)
				return
			}
			acquired <- release
		}()
		synctest.Wait()
		select {
		case release := <-acquired:
			release()
			t.Fatal("second caller acquired an active package action")
		default:
		}
		releaseFirst()
		select {
		case release := <-acquired:
			release()
		case <-time.After(time.Second):
			t.Fatal("second caller did not acquire released package action")
		}
		wait.Wait()
	})
}

func TestCompileActionLocksAreIndependentAcrossStores(t *testing.T) {
	first := New(NewMemoryBackend())
	second := New(NewMemoryBackend())
	action := testCacheAction("example/main", "main", nil, nil)
	release, err := first.LockCompile(t.Context(), action.Prepare())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	acquired := make(chan struct{})
	go func() {
		unlock, err := second.LockCompile(t.Context(), action.Prepare())
		if err != nil {
			t.Error(err)
			return
		}
		unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("independent store waited for another store's action")
	}
}

func BenchmarkCompileActionLock(b *testing.B) {
	store := New(NewMemoryBackend())
	action := testCacheAction("example/main", "main", nil, nil).Prepare()
	b.ReportAllocs()
	for b.Loop() {
		release, err := store.LockCompile(context.Background(), action)
		if err != nil {
			b.Fatal(err)
		}
		release()
	}
}

func TestActionIdentityIsDeterministic(t *testing.T) {
	action := testCacheAction("example/main", "main", []SourceFile{{Path: "main.mgo", Hash: "source", Selected: true}}, []Dependency{{ModulePath: "example/lib", ExportHash: "export"}})
	first, err := action.ID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := action.ID()
	if err != nil || first != second {
		t.Fatalf("non-deterministic action id: %s %s, %v", first, second, err)
	}
	changes := []Action{action, action, action, action, action, action, action}
	changes[0].Target = target.Target{Tags: []string{"debug"}}
	changes[1].SourceFiles = []SourceFile{{Path: "main.mgo", Hash: "changed", Selected: true}}
	changes[2].SourceFiles = []SourceFile{{Path: "main.mgo", Hash: "source", Selected: false}}
	changes[3].IntrinsicSchema = "changed"
	changes[4].DependencyHashes = []Dependency{{ModulePath: "example/lib", ExportHash: "changed"}}
	changes[5].PackageID = "std::example/main"
	changes[6].Optimization = action.Optimization + 1
	for i, changed := range changes {
		id, err := changed.ID()
		if err != nil {
			t.Fatal(err)
		}
		if id == first {
			t.Fatalf("semantic action change %d did not invalidate identity", i)
		}
	}
	parsed, err := ParseActionID(first.String())
	if err != nil || parsed != first {
		t.Fatalf("ParseActionID = %s, %v", parsed, err)
	}
}

func TestStoreCompilePublishesStateAndManifest(t *testing.T) {
	store := New(NewMemoryBackend())
	input := testCacheAction("example/main", "main", []SourceFile{{Path: "main.mgo", Hash: "source-hash", Selected: true}}, nil)
	artifact := ir.NewArtifact("example/main", "main")
	stored, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact))
	if err != nil {
		t.Fatalf("StoreCompile failed: %v", err)
	}
	manifest, err := store.LookupCompileManifest(input.Prepare())
	if err != nil || !manifest.Hit || manifest.ArtifactHash != stored.ArtifactHash || manifest.ExportHash != stored.ExportHash {
		t.Fatalf("LookupCompileManifest = %#v, %v", manifest, err)
	}
	lookup, err := store.LookupCompile(input.Prepare())
	if err != nil {
		t.Fatalf("LookupCompile failed: %v", err)
	}
	if !lookup.Hit || lookup.Package.Code().Copy().Module.Path != "example/main" || lookup.Package.Hash() != stored.ArtifactHash || lookup.Package.ExportHash() != stored.ExportHash {
		t.Fatalf("unexpected lookup: %#v", lookup)
	}
}

func TestLookupTreatsCorruptOutputAsMiss(t *testing.T) {
	backend := &corruptOutputBackend{Backend: NewMemoryBackend()}
	store := New(backend)
	input := testCacheAction("example/main", "main", nil, nil)
	artifact := ir.NewArtifact("example/main", "main")
	if _, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact)); err != nil {
		t.Fatal(err)
	}
	actionID, err := input.ID()
	if err != nil {
		t.Fatal(err)
	}
	entry, found, err := backend.GetAction(actionID)
	if err != nil || !found {
		t.Fatalf("stored action: found %v, error %v", found, err)
	}
	backend.output = entry.Output
	backend.data = []byte(`{"format":"broken"}`)
	lookup, err := store.LookupCompile(input.Prepare())
	if err != nil || lookup.Hit || lookup.Reason != "output missing or corrupt" {
		t.Fatalf("LookupCompile = %#v, %v", lookup, err)
	}
}

func cacheWithState(t *testing.T, id ActionID, data []byte) Cache {
	t.Helper()
	backend := NewMemoryBackend()
	output := OutputIDFor(data)
	if err := backend.PutOutput(output, data); err != nil {
		t.Fatal(err)
	}
	if err := backend.PutAction(id, Entry{Output: output, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	return New(backend)
}

func TestLookupRejectsInvalidPackageState(t *testing.T) {
	input := testCacheAction("example/main", "main", nil, nil).Prepare()
	actionID, err := input.ID()
	if err != nil {
		t.Fatal(err)
	}
	data := fmt.Appendf(nil, `{"format":%q,"version":%d,"artifact":{},"export_data":{},"extra":true}`, packageStateFormat, packageStateVersion)
	lookup, err := cacheWithState(t, actionID, data).LookupCompile(input)
	if err != nil || lookup.Hit || lookup.Reason != "package state invalid" {
		t.Fatalf("LookupCompile = %#v, %v", lookup, err)
	}
}

func TestLookupCompileManifestRejectsInvalidState(t *testing.T) {
	input := testCacheAction("example/main", "main", nil, nil).Prepare()
	actionID, err := packageManifestActionID(input)
	if err != nil {
		t.Fatal(err)
	}
	data, err := canonicalJSON(packageManifestState{
		Format: packageManifestFormat, Version: packageManifestVersion,
		ArtifactHash: "bad", ExportHash: "bad",
	})
	if err != nil {
		t.Fatal(err)
	}
	lookup, err := cacheWithState(t, actionID, data).LookupCompileManifest(input)
	if err != nil || lookup.Hit || lookup.Reason != "package manifest invalid" {
		t.Fatalf("LookupCompileManifest = %#v, %v", lookup, err)
	}
}

func TestChangedDependencyExportMissesCompileCache(t *testing.T) {
	store := New(NewMemoryBackend())
	input := testCacheAction("example/main", "main", nil, []Dependency{{ModulePath: "example/lib", ExportHash: "old-export"}})
	artifact := ir.NewArtifact("example/main", "main")
	artifact.Requirements = []ir.Requirement{{Kind: "source", ModulePath: "example/lib"}}
	if _, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact)); err != nil {
		t.Fatal(err)
	}
	changed := testCacheAction("example/main", "main", nil, []Dependency{{ModulePath: "example/lib", ExportHash: "new-export"}})
	lookup, err := store.LookupCompile(changed.Prepare())
	if err != nil || lookup.Hit {
		t.Fatalf("changed action lookup = %#v, %v", lookup, err)
	}
}

func TestStoreRejectsInvalidPackageState(t *testing.T) {
	artifact := ir.NewArtifact("example/main", "main")
	wrong := mustPackageData(t, artifact)
	wrong.ModulePath = "example/other"
	if _, err := NewCompiledPackage(mustFreezePackage(t, artifact), mustPackageSymbols(t, artifact), wrong); err == nil {
		t.Fatal("mismatched export data was stored")
	}
}

func TestStoreAcceptsCompileOnlyDependency(t *testing.T) {
	store := New(NewMemoryBackend())
	input := testCacheAction("example/main", "main", nil, []Dependency{{ModulePath: "example/dependency", ExportHash: "compile-time-export"}})
	artifact := ir.NewArtifact("example/main", "main")
	if _, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact)); err != nil {
		t.Fatalf("StoreCompile rejected compile-only dependency: %v", err)
	}
}

func TestMemoryBackendOwnsOutputValues(t *testing.T) {
	backend := NewMemoryBackend()
	input := []byte("value")
	id := OutputIDFor(input)
	if err := backend.PutOutput(id, input); err != nil {
		t.Fatal(err)
	}
	input[0] = 'X'
	first, found, err := backend.GetOutput(id)
	if err != nil || !found || string(first) != "value" {
		t.Fatalf("first GetOutput = %q, %v, %v", first, found, err)
	}
	first[0] = 'Y'
	second, _, _ := backend.GetOutput(id)
	if string(second) != "value" {
		t.Fatalf("GetOutput returned shared storage: %q", second)
	}
}

func TestStorePublishesActionAfterOutput(t *testing.T) {
	input := testCacheAction("example/main", "main", nil, nil)
	artifact := ir.NewArtifact("example/main", "main")

	outputFailure := &faultBackend{Backend: NewMemoryBackend(), operation: "put-output"}
	store := New(outputFailure)
	if _, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact)); err == nil {
		t.Fatal("StoreCompile succeeded after output failure")
	}
	actionID, _ := input.ID()
	if _, found, _ := outputFailure.GetAction(actionID); found {
		t.Fatal("action was published before its output")
	}

	actionFailure := &faultBackend{Backend: NewMemoryBackend(), operation: "put-action"}
	store = New(actionFailure)
	if _, err := store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact)); err == nil {
		t.Fatal("StoreCompile succeeded after action failure")
	}
	if _, found, _ := actionFailure.GetAction(actionID); found {
		t.Fatal("failed action was published")
	}
}

func TestBackendErrorsAreReported(t *testing.T) {
	input := testCacheAction("example/main", "main", nil, nil)
	artifact := ir.NewArtifact("example/main", "main")
	for _, operation := range []string{"get-action", "get-output", "put-output", "put-action"} {
		backend := &faultBackend{Backend: NewMemoryBackend(), operation: operation}
		store := New(backend)
		if operation == "get-output" {
			actionID, _ := input.ID()
			_ = backend.Backend.PutAction(actionID, Entry{Output: OutputIDFor(nil), Size: 0})
		}
		var err error
		if operation == "get-action" || operation == "get-output" {
			_, err = store.LookupCompile(input.Prepare())
		} else {
			_, err = store.StoreCompile(input.Prepare(), mustCompiledPackage(t, artifact))
		}
		if err == nil {
			t.Fatalf("%s failure was not reported", operation)
		}
	}
}

type corruptOutputBackend struct {
	Backend
	output OutputID
	data   []byte
}

func (b *corruptOutputBackend) GetOutput(id OutputID) ([]byte, bool, error) {
	if id == b.output && b.data != nil {
		return append([]byte(nil), b.data...), true, nil
	}
	return b.Backend.GetOutput(id)
}

type faultBackend struct {
	Backend
	operation string
}

func (b *faultBackend) GetAction(id ActionID) (Entry, bool, error) {
	if b.operation == "get-action" {
		return Entry{}, false, errors.New("get action failed")
	}
	return b.Backend.GetAction(id)
}

func (b *faultBackend) GetOutput(id OutputID) ([]byte, bool, error) {
	if b.operation == "get-output" {
		return nil, false, errors.New("get output failed")
	}
	return b.Backend.GetOutput(id)
}

func (b *faultBackend) PutOutput(id OutputID, data []byte) error {
	if b.operation == "put-output" {
		return errors.New("put output failed")
	}
	return b.Backend.PutOutput(id, data)
}

func (b *faultBackend) PutAction(id ActionID, entry Entry) error {
	if b.operation == "put-action" {
		return errors.New("put action failed")
	}
	return b.Backend.PutAction(id, entry)
}
