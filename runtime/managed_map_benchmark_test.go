package runtime

import (
	"strconv"
	"testing"
)

func BenchmarkManagedMapLookup(b *testing.B) {
	for _, keyType := range []string{"Int", "String"} {
		b.Run(keyType, func(b *testing.B) {
			module := newManagedValueTestModule()
			module.vm.revision.Store(&instanceRevision{root: module})
			b.Cleanup(module.vm.heap.close)
			value, err := newMapValueWithCapacityBatch(module, "Map<"+keyType+", Int>", nil, 64, nil)
			if err != nil {
				b.Fatal(err)
			}
			keys := make([]vmMapKey, 64)
			for i := range keys {
				key := newVMValue("Int", int64(i))
				if keyType == "String" {
					key = newVMValue("String", "key-"+strconv.Itoa(i))
				}
				if _, err := setIndexValue(module, value, key, newVMValue("Int", int64(i))); err != nil {
					b.Fatal(err)
				}
				keys[i], err = module.mapKey(key)
				if err != nil {
					b.Fatal(err)
				}
			}
			data, ok := materializeManagedMap(value)
			if !ok {
				b.Fatal("map did not materialize")
			}
			before := module.vm.heap.stats()
			index := 0
			b.ReportAllocs()
			for b.Loop() {
				value, found := data.managed.loadValue(keys[index])
				got, numeric := value.signedValue()
				if !found || !numeric || got != int64(index) {
					b.Fatalf("lookup %d = %d, present=%t numeric=%t", index, got, found, numeric)
				}
				index = (index + 1) % len(keys)
			}
			after := module.vm.heap.stats()
			if after.totalAllocatedBytes != before.totalAllocatedBytes || after.allocations != before.allocations {
				b.Fatal("map lookup allocated guest storage")
			}
		})
	}
}
