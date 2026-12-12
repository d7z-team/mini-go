package integrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/runtime"
)

func TestGenericInterfaceValueSurvivesPatch(t *testing.T) {
	const root = "patchgeneric"
	const library = `package lib
type Box[T any] struct{ Value T }
func (b Box[T]) Get() T { return b.Value }
`
	const app = `package app
import (
	"patchgeneric/a"
	"patchgeneric/b"
)
var saved any = a.Value()
func Result() int { return b.Get(saved) }
`
	const producer = `package a
import "patchgeneric/lib"
func Value() lib.Box[int] { return lib.Box[int]{Value: 42} }
`
	const consumer = `package b
import "patchgeneric/lib"
func Get(value any) int { return value.(lib.Box[int]).Get() }
`
	backend := cache.New(cache.NewMemoryBackend())
	prepare := func(librarySource, implementation string) *runtime.Program {
		t.Helper()
		sources, err := workspace.NewTreeSourceSet(root, []workspace.TreeFile{
			{Path: "app.mgo", Text: app},
			{Path: "lib/lib.mgo", Text: librarySource},
			{Path: "a/a.mgo", Text: producer},
			{Path: "b/b.mgo", Text: implementation},
		})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := compiler.Prepare(compiler.Request{
			Root: root, Sources: sources, Cache: backend, CodeMode: compiler.CodeReloadable,
			EntryPoints: []compiler.EntryPoint{{Name: "default", ModulePath: root, Function: "Result"}},
		})
		if err != nil || !prepared.Checked.OK() || prepared.Image == nil {
			t.Fatalf("prepare: %v %v", err, prepared.Checked.Diagnostics)
		}
		program, err := runtime.LoadExecutionImage(*prepared.Image)
		if err != nil {
			t.Fatal(err)
		}
		return program
	}
	before := prepare(library, consumer)
	instance, err := before.Instantiate(t.Context(), runtime.InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := instance.Close(); err != nil {
			t.Error(err)
		}
	})
	call := func(want int64) {
		t.Helper()
		result, err := instance.Call(t.Context(), "default")
		if err != nil || len(result.Values) != 1 {
			t.Fatalf("call: %v %v", err, result.Values)
		}
		requireIntegrationInt(t, result.Values[0], want)
	}
	call(42)
	incompatible := prepare(strings.Replace(library, "Value T }", "Value T; Extra int }", 1), consumer)
	if rejected, err := instance.PreparePatch(t.Context(), incompatible); err == nil {
		rejected.Close()
		t.Fatal("patch accepted a different generic layout")
	} else if varError := (runtime.PatchError{}); !errors.As(err, &varError) || varError.Code != "type_shape_changed" {
		t.Fatalf("patch returned %v", err)
	}
	call(42)
	after := prepare(library, strings.Replace(consumer, ".Get() }", ".Get() + 1 }", 1))
	plan, err := instance.PreparePatch(t.Context(), after)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	if _, err := instance.ApplyPatch(plan); err != nil {
		t.Fatal(err)
	}
	call(43)
}
