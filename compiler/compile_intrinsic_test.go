package compiler

import (
	"strings"
	"testing"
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
	assembly, err := result.Disassemble()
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
		{"missing guard", "asm func leaf(s string) int { i := find_byte s,0,len(s),'b'; return i }\nfunc Main() int {return leaf(\"abc\")}", "compiler.asm.guard"},
		{"assignment outside block", "func Main() int { x:=1; return asm{x=2; yield x} }", "semantic.asm.assignment"},
		{"function return in block", "func Main() int {return asm { return 1; yield 2 }}", "semantic.asm.return"},
		{"missing result on branch", "func Main(ok bool) int {return asm { if ok {yield 1} }}", "hirgen.asm.yield"},
		{"out of block goto", "func Main() int {x:=asm {goto outside; yield 3};outside: return x}", "ast.branch.goto.label.unknown"},
		{"operand type", "asm func k(s int) int {v:=find_byte s,0,1,'b';return v}", "semantic.assign.type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := "package p\n" + test.source + "\n"
			result, err := compileTestSource("p", "ops.mgo", src)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range result.Diagnostics {
				if string(d.Code) == test.code {
					if d.Primary.Start.File != "ops.mgo" || d.Primary.Start.Offset <= 0 {
						t.Fatalf("missing source span: %+v", d)
					}
					if test.code == "compiler.asm.guard" && !strings.Contains(d.Message, "find_byte") {
						t.Fatalf("guard: %+v", d)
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
asm op add(T T, y T) T { version 1; cost 3 }
func Add(T T, y T) T { return asm { x := add T, y; yield x } else { yield T + y } }`)
	if err != nil || !result.OK() {
		t.Fatalf("compile: %v %v", err, result.Diagnostics)
	}
}

func TestInstructionImportsFollowUsage(t *testing.T) {
	result, err := compileTestWorkspace([]SourcePackage{
		{ModulePath: "ops", Files: []SourceFile{{Path: "ops.mgo", Text: `package ops
asm op add(x int) int { version 1; cost 3 }
asm op double(x int) int { version 1; cost 4 }
asm op probe() int { version 1; cost 2 }`}}},
		{ModulePath: "app", Files: []SourceFile{{Path: "app.mgo", Text: `package app
import "ops"
asm func Double(x int) int { result := ops.double x; return result }
asm func Available() bool { ok := has_ops ops.probe; return ok }`}}},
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
