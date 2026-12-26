package compiler

import (
	"strings"
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestCompileMutexMethodsUseRuntimeSynchronization(t *testing.T) {
	result, err := compileTestPackage(SourcePackage{ModulePath: "sync", Files: []SourceFile{{Path: "mutex.mgo", Text: `package sync
type Mutex struct { state chan bool }
func (m *Mutex) Lock() { runtimeMutexLock(&m.state) }
func (m *Mutex) TryLock() bool { return runtimeMutexTryLock(&m.state) }
func (m *Mutex) Unlock() { runtimeMutexUnlock(&m.state) }
`}, {Path: "intrinsic.mgo", Text: `package sync
func runtimeMutexLock(state *chan bool) { panic("intrinsic") }
func runtimeMutexTryLock(state *chan bool) bool { panic("intrinsic") }
func runtimeMutexUnlock(state *chan bool) { panic("intrinsic") }
`}}})
	if err != nil || !result.OK() {
		t.Fatalf("compile: %v %#v", err, result.Diagnostics)
	}
	assembly, err := ir.Disassemble(&result.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"mutex_lock", "mutex_try_lock", "mutex_unlock"} {
		if !strings.Contains(assembly, id) {
			t.Fatalf("missing %s lowering:\n%s", id, assembly)
		}
	}
}

func TestAssemblySourceDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name, source, code string
	}{
		{"operand type", "func Main(s int) int {return asm find_byte s,'b'}", "semantic.assign.type"},
		{"arity", "func Main() int {return asm find_byte 0}", "semantic.asm.arity"},
		{"unknown", "func Main() int {return asm missing}", "semantic.asm.op"},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := "package p\nasm op find_byte(s string, key byte) int\n" + test.source + "\n"
			result, err := compileTestSource("p", "ops.mgo", src)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range result.Diagnostics {
				if string(d.Code) == test.code {
					if d.Primary.Start.File != "ops.mgo" || d.Primary.Start.Offset <= 0 {
						t.Fatalf("missing source span: %+v", d)
					}
					return
				}
			}
			t.Fatalf("want %s: %+v", test.code, result.Diagnostics)
		})
	}
}

func TestSignatureNamesEnterScopeTogether(t *testing.T) {
	result, err := compileTestSource("p", "types.mgo", `package p
type T int
asm op add(T T, y T) T
func Add(T T, y T) T { return asm add T, y }`)
	if err != nil || !result.OK() {
		t.Fatalf("compile: %v %v", err, result.Diagnostics)
	}
}

func TestInstructionImportsFollowUsage(t *testing.T) {
	result, err := compileTestWorkspace([]SourcePackage{
		{ModulePath: "vm/asm", Files: []SourceFile{{Path: "asm.mgo", Text: "package asm\nfunc Has(ops ...any) bool {return false}"}}},
		{ModulePath: "ops", Files: []SourceFile{{Path: "ops.mgo", Text: `package ops
asm op add(x int) int
asm op double(x int) int
asm op probe() int`}}},
		{ModulePath: "app", Files: []SourceFile{{Path: "app.mgo", Text: `package app
import "ops"
import "vm/asm"
func Double(x int) int {return asm ops.double x}
func Available() bool {return asm.Has(ops.probe)}`}}},
	})
	if err != nil || !result.OK() {
		t.Fatalf("compile: %v %v", err, result.Diagnostics)
	}
	if got := result.Packages["ops"].CopyExports().Instructions; len(got) != 3 {
		t.Fatalf("definitions: %v", got)
	}
	caller := result.Packages["app"].Code().Copy()
	if got := caller.Instructions; len(got) != 2 || got[0].Key != "ops#double@1" || got[1].Key != "ops#probe@1" {
		t.Fatalf("direct and queried instructions: %v", got)
	}
}

func TestInstructionQuerySymbols(t *testing.T) {
	for _, name := range []string{"probe", "helper", "jump", "1", ""} {
		result, err := compileTestWorkspace([]SourcePackage{
			{ModulePath: "vm/asm", Files: []SourceFile{{Path: "asm.mgo", Text: "package asm\nfunc Has(ops ...any) bool {return false}"}}},
			{ModulePath: "app", Files: []SourceFile{{Path: "app.mgo", Text: `package app
import q "vm/asm"
func helper(){}
asm op probe() int
func Available(probe int)bool{return q.Has(` + name + `)}`}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "semantic.asm.query" {
			t.Errorf("symbol %q: %v", name, result.Diagnostics)
		}
	}
}

func TestCompileRejectsIntrinsicFunctionEscape(t *testing.T) {
	result, err := compileTestSource("reflect", "intrinsic.mgo", `package reflect
func runtimeTypeOf(value any) any { return value }
var escaped = runtimeTypeOf
func Main() {}
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Code == "hirgen.intrinsic.escape" {
			return
		}
	}
	t.Fatalf("missing intrinsic escape diagnostic: %#v", result.Diagnostics)
}
