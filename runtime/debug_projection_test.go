package runtime

import (
	"strconv"
	"testing"
)

func TestDebugVariablesQuoteBytes(t *testing.T) {
	const raw = "\xff\x00\ufffd"
	const tagged = "struct{X:Int `/w==`}"
	obj := newVMValue(tagged, &vmStruct{})
	execution := &Execution{state: ExecutionPaused, debugInspection: &debugInspection{
		references: map[int]debugReference{1: {bindings: []debugLocal{
			{Name: "s", Type: "String", Value: newVMValue("String", raw)},
			{Name: "obj", Type: tagged, Value: obj},
		}}},
	}}
	values, err := execution.DebugVariables(1, 0, 0)
	if err != nil || len(values) != 2 || values[0].Value != `"\xff\x00�"` ||
		values[1].Type != `struct{X:Int "\xff"}` || values[1].Value != values[1].Type+"(fields=0)" {
		t.Fatalf("variables = %+v, %v", values, err)
	}
}

func TestDebugInterfaceSlicePreservesElements(t *testing.T) {
	value := newVMValue("Any", newSliceValue("Slice<Int>", []vmValue{newVMValue("Int", int64(7)), newVMValue("Int", int64(11))}))
	projected := projectDebugValue(value)
	if projected.Type != "Any" || projected.Kind != ValueArray || projected.Text != "Any(len=2)" || len(projected.Items) != 2 {
		t.Fatalf("slice projection = %+v", projected)
	}
	for i, want := range []int64{7, 11} {
		item := projected.Items[i]
		if item.Kind != ValueInt64 || item.Int64 == nil || *item.Int64 != want {
			t.Fatalf("slice element %d = %+v, want %d", i, item, want)
		}
	}
}

func TestDebugVariablesExpandDynamicCollectionsAndReuseReferences(t *testing.T) {
	module := newManagedValueTestModule()
	defer module.vm.heap.close()
	slice, err := module.importDetachedValue(newSliceValue("Slice<Int>", []vmValue{newVMValue("Int", int64(7)), newVMValue("Int", int64(11))}), map[uintptr]guestRef{})
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := newMapValueWithCapacityBatch(module, "Map<Int, Int>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, mapping, newVMValue("Int", int64(17)), newVMValue("Int", int64(9))); err != nil {
		t.Fatal(err)
	}
	for _, value := range []vmValue{slice, newVMValue("Any", slice), mapping, newVMValue("Any", mapping)} {
		execution := &Execution{state: ExecutionPaused, nextDebugReference: 1, debugInspection: &debugInspection{
			references: map[int]debugReference{1: {bindings: []debugLocal{{Name: "value", Type: value.Type.String(), Value: value}}}},
			objects:    make(map[debugObjectIdentity]int),
		}}
		var reference int
		for range 3 {
			variables, err := execution.DebugVariables(1, 0, 0)
			if err != nil || len(variables) != 1 || variables[0].VariablesReference == 0 {
				t.Fatalf("collection %s = %+v, %v", value.Type, variables, err)
			}
			variable := variables[0]
			if reference != 0 && reference != variable.VariablesReference {
				t.Fatalf("repeated inspection changed reference: %d -> %d", reference, variable.VariablesReference)
			}
			reference = variable.VariablesReference
			children, err := execution.DebugVariables(reference, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if variable.IndexedVariables != 0 {
				if variable.IndexedVariables != 2 || variable.NamedVariables != 0 || len(children) != 2 || children[0].Value != "7" || children[1].Value != "11" {
					t.Fatalf("slice children = %+v, %+v", variable, children)
				}
			} else if variable.NamedVariables != 1 || len(children) != 1 || children[0].Name != "[17]" || children[0].Value != "9" {
				t.Fatalf("map children = %+v, %+v", variable, children)
			}
		}
	}
}

func TestExecutionSchemaProjectsUnwrappedResourceLimit(t *testing.T) {
	projected, err := ProjectExecutionError(ResourceLimitError{
		Code:    "execution.allocation_limit",
		Message: "execution allocation byte limit exceeded: max 1039",
	})
	if err != nil {
		t.Fatalf("ProjectExecutionError failed: %v", err)
	}
	if projected.Kind != ErrorRuntime || projected.Code != "execution.allocation_limit" {
		t.Fatalf("projected resource limit = (%s, %s), want (runtime, execution.allocation_limit)", projected.Kind, projected.Code)
	}
}

func BenchmarkDebugSliceLastPage(b *testing.B) {
	for _, n := range []int{32, 65536} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			items := make([]vmValue, n)
			want := strconv.Itoa(n - 1)
			for i := range items {
				items[i] = newVMValue("Int", int64(i))
			}
			value := newSliceValue("Slice<Int>", items)
			e := &Execution{state: ExecutionPaused, debugInspection: &debugInspection{
				references: map[int]debugReference{1: {value: &value}},
			}}
			b.ReportAllocs()
			for b.Loop() {
				page, err := e.DebugVariables(1, n-2, 2)
				if err != nil || len(page) != 2 || page[1].Value != want {
					b.Fatalf("page=%v err=%v", page, err)
				}
			}
		})
	}
}
