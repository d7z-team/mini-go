package runtime

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func snapshotMap(t *testing.T, data *vmMap) map[vmMapKey]vmMapEntry {
	t.Helper()
	entries, err := data.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestManagedMapIndexRehashDeleteAndReinsertPreserveIdentityRules(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, Int>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize as managed storage")
	}
	encodedKey := vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 17}
	var oldIdentity uint64
	for key := int64(0); key <= int64(managedMapSlabEntries); key++ {
		if _, err := setIndexValue(module, value, newVMValue("Int", key), newVMValue("Int", key+100)); err != nil {
			t.Fatalf("insert %d: %v", key, err)
		}
		if key == encodedKey.Int64 {
			oldIdentity = snapshotMap(t, managed)[encodedKey].identity
		}
	}
	if _, err := module.vm.heap.collect([]guestRef{value.ref}, true); err != nil {
		t.Fatal(err)
	}
	if entry, found := managed.loadIdentity(oldIdentity); !found || entry.Value.materializedData() != int64(117) {
		t.Fatalf("identity after growth = %d, entry=%v, found=%v", oldIdentity, entry, found)
	}
	entry, found := managed.loadValue(encodedKey)
	if !found || entry.materializedData() != int64(117) {
		t.Fatalf("indexed lookup = %#v, found=%v", entry, found)
	}
	before := snapshotMap(t, managed)
	key := newVMValue("Int", encodedKey.Int64)
	if _, err := setIndexValue(module, value, key, newVMValue("Int", int64(100))); err != nil {
		t.Fatal(err)
	}
	if updated, ok := managed.loadIdentity(oldIdentity); !ok || updated.Value.materializedData() != int64(100) {
		t.Fatalf("entry after replacement = %v, present=%v", updated, ok)
	}
	if err := deleteValue(module, value, key); err != nil {
		t.Fatal(err)
	}
	if _, found := managed.loadValue(encodedKey); found {
		t.Fatal("deleted map key remained in bucket index")
	}
	if _, err := setIndexValue(module, value, key, newVMValue("Int", int64(217))); err != nil {
		t.Fatal(err)
	}
	if _, live := managed.loadIdentity(oldIdentity); live {
		t.Fatalf("reinserted entry resolved through stale identity %d", oldIdentity)
	}
	entry, found = managed.loadValue(encodedKey)
	newIdentity := snapshotMap(t, managed)[encodedKey].identity
	if !found || entry.materializedData() != int64(217) || newIdentity == 0 || newIdentity == oldIdentity {
		t.Fatalf("reinserted entry = %#v, old identity=%d", entry, oldIdentity)
	}
	if err := managed.clear(); err != nil {
		t.Fatal(err)
	}
	if _, live := managed.loadIdentity(newIdentity); live || managed.length() != 0 || len(managed.entryIdentities()) != 0 {
		t.Fatalf("cleared map retained identity %d or live entries", newIdentity)
	}
	if len(before) != int(managedMapSlabEntries)+1 || before[encodedKey].Value.materializedData() != int64(117) {
		t.Fatal("snapshot changed after map mutation")
	}
}

func TestManagedMapScalarUpdateAtGuestLimit(t *testing.T) {
	for _, tc := range []struct {
		typ string
		key vmValue
	}{
		{"Map<Int, Int>", newVMValue("Int", int64(7))},
		{"Map<String, Int>", newVMValue("String", "a\x00b")},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			module := newManagedValueTestModule()
			value, err := newMapValueWithCapacityBatch(module, tc.typ, nil, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := setIndexValue(module, value, tc.key, newVMValue("Int", int64(1))); err != nil {
				t.Fatal(err)
			}
			before := module.vm.heap.stats()
			module.vm.heap.maxGuestBytes = before.occupiedBytes
			if _, err := setIndexValue(module, value, tc.key, newVMValue("Int", int64(42))); err != nil {
				t.Fatalf("overwrite existing key: %v", err)
			}
			if tc.key.Type.Primitive(types.PrimitiveString) {
				if _, err := setIndexValue(module, value, newVMValue("String", "another"), newVMValue("Int", int64(99))); err == nil {
					t.Fatal("expected new key to require storage")
				}
			}
			managed, ok := materializeManagedMap(value)
			if !ok {
				t.Fatal("map storage missing")
			}
			key, err := module.normalizedMapKey(value, tc.key)
			if err != nil {
				t.Fatal(err)
			}
			entry, found := managed.loadValue(key)
			if !found || entry.materializedData() != int64(42) || len(snapshotMap(t, managed)) != 1 {
				t.Fatalf("unexpected contents: %#v", snapshotMap(t, managed))
			}
			after := module.vm.heap.stats()
			if after.occupiedBytes != before.occupiedBytes || after.reservedBytes != 0 || after.allocations != before.allocations {
				t.Fatalf("overwrite changed storage accounting: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestManagedMapIdentityCarriesFullPreparedTypeID(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, String>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	want, err := module.vm.valueLayouts.layoutFor(value.Type)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := module.vm.heap.resolveObject(value.ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := module.vm.heap.layouts[entry.layout].typeID; got != want.ID {
		t.Fatalf("managed map type id = %d, want %d", got, want.ID)
	}
}

func TestManagedMapStorageOwnsKeyAndValueTypeClosures(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Array<2, Int>, Array<2, Int>>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	managed, ok := materializeManagedMap(value)
	if !ok || managed == nil {
		t.Fatal("map did not materialize")
	}
	if managed.keyType.table() == value.Type.table() || managed.valueType.table() == value.Type.table() {
		t.Fatal("managed map retained the source type table")
	}
}

func TestManagedMapMetadataRetainsNestedPreparedLayouts(t *testing.T) {
	module := newManagedValueTestModule()
	typ := "Int"
	var outer vmValue
	var ids []uint32
	for range 12 {
		typ = "Map<Int," + typ + ">"
		var err error
		outer, err = newMapValueWithCapacityBatch(module, typ, nil, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		layout, err := module.vm.valueLayouts.layoutFor(outer.Type)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, layout.ID)
	}
	if _, err := module.vm.heap.collect([]guestRef{outer.ref}, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, ok := module.vm.valueLayouts.byID(id); !ok {
			t.Fatalf("live map descriptor lost nested layout %d", id)
		}
	}
	if _, err := module.vm.heap.collect(nil, true); err != nil {
		t.Fatal(err)
	}
	if len(module.vm.valueLayouts.mapLayouts) != 0 {
		t.Fatal("unowned map metadata remained after major collection")
	}
}

func TestManagedMapRollsBackIdentityWhenBackingAdmissionFails(t *testing.T) {
	module := newManagedValueTestModule()
	// The identity record fits, but its entry and index records do not. A
	// failed composite build must release the already-published identity too.
	module.vm.heap.maxGuestBytes = 16
	if _, err := newMapValueWithCapacityBatch(module, "Map<Int, Int>", nil, 1, nil); err == nil {
		t.Fatal("map construction unexpectedly succeeded past the guest budget")
	}
	stats := module.vm.heap.stats()
	if stats.occupiedBytes != 0 || stats.reservedBytes != 0 {
		t.Fatalf("failed map construction retained admission: occupied=%d reserved=%d", stats.occupiedBytes, stats.reservedBytes)
	}
}

func TestManagedMapGrowthFailurePreservesExistingEntries(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, Int>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key := int64(0); key < 64; key++ {
		if _, err := setIndexValue(module, value, newVMValue("Int", key), newVMValue("Int", key+100)); err != nil {
			t.Fatalf("insert %d: %v", key, err)
		}
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize")
	}
	before := module.vm.heap.stats()
	module.vm.heap.maxGuestBytes = before.occupiedBytes
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(64)), newVMValue("Int", int64(164))); err == nil {
		t.Fatal("65th entry unexpectedly grew a map at the hard budget")
	}
	if got := managed.length(); got != 64 {
		t.Fatalf("failed growth changed map length: %d", got)
	}
	entry, found := managed.loadValue(vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 63})
	if !found || entry.materializedData() != int64(163) {
		t.Fatalf("failed growth damaged existing entry: %#v found=%t", entry, found)
	}
	if _, found := managed.loadValue(vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 64}); found {
		t.Fatal("failed growth published the new entry")
	}
	if stats := module.vm.heap.stats(); stats.occupiedBytes != before.occupiedBytes || stats.reservedBytes != before.reservedBytes {
		t.Fatalf("failed growth changed ledger: before=%+v after=%+v", before, stats)
	}
}

func TestManagedMapGrowthFailureReleasesNestedStringForImmediateRetry(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, String>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key := int64(0); key < 64; key++ {
		if _, err := setIndexValue(module, value, newVMValue("Int", key), newVMValue("String", "value")); err != nil {
			t.Fatalf("insert %d: %v", key, err)
		}
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize")
	}
	before := module.vm.heap.stats()
	stringLogical := ir.StorageRecordHeaderBytes + uint64(len("retry"))
	slabLogical := ir.StorageRecordHeaderBytes + uint64(managedMapSlabEntries)*
		(ir.StorageMapEntryBytes+managed.keyLayout.Logical+managed.valueLayout.Logical)
	module.vm.heap.maxGuestBytes = before.occupiedBytes + stringLogical + slabLogical
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(64)), newVMValue("String", "retry")); err == nil {
		t.Fatal("65th entry unexpectedly grew the map")
	}
	failed := module.vm.heap.stats()
	if failed.occupiedBytes != before.occupiedBytes || failed.reservedBytes != before.reservedBytes {
		t.Fatalf("failed growth retained nested backing: before=%+v after=%+v", before, failed)
	}
	if managed.length() != 64 {
		t.Fatalf("failed growth changed map length: %d", managed.length())
	}
	module.vm.heap.maxGuestBytes = 0
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(64)), newVMValue("String", "retry")); err != nil {
		t.Fatalf("immediate retry after failed growth: %v", err)
	}
	entry, found := managed.loadValue(vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 64})
	if !found || entry.materializedData() != "retry" {
		t.Fatalf("retried map value = %#v, found=%t", entry, found)
	}
}

func TestManagedMapRetiredGenerationIsNeverReused(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, Int>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(1)), newVMValue("Int", int64(11))); err != nil {
		t.Fatal(err)
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize")
	}
	header, err := managed.readHeader()
	if err != nil {
		t.Fatal(err)
	}
	entry := snapshotMap(t, managed)[vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 1}]
	if entry.identity == 0 {
		t.Fatal("initial entry missing")
	}
	slab, offset, err := managed.location(header, uint32(entry.identity))
	if err != nil {
		t.Fatal(err)
	}
	if err := managed.writeWord(slab, offset+4, ^uint32(0)); err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(module, value, newVMValue("Int", int64(1))); err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(2)), newVMValue("Int", int64(22))); err != nil {
		t.Fatal(err)
	}
	newEntry := snapshotMap(t, managed)[vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 2}]
	if newEntry.identity == 0 || uint32(newEntry.identity) == uint32(entry.identity) {
		t.Fatalf("retired entry was reused: old=%d new=%d", entry.identity, newEntry.identity)
	}
}

func TestManagedMapStoresEntriesInTypedPagesAndTracesChildren(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValue(module, "Map<String, String>", []vmValue{
		newVMValue("String", "left"), newVMValue("String", "right"),
	})
	if err != nil {
		t.Fatal(err)
	}
	managed, ok := value.payload().(*vmMap)
	if !ok || managed == nil {
		t.Fatalf("map payload = %#v", value.payload())
	}
	if len(managed.heap.pages) == 0 {
		t.Fatal("map did not allocate managed pages")
	}
	if _, err := module.vm.heap.collect([]guestRef{value.ref}, true); err != nil {
		t.Fatal(err)
	}
	entries := snapshotMap(t, managed)
	if len(entries) != 1 {
		t.Fatalf("map entries after collection = %d", len(entries))
	}
	for _, entry := range entries {
		if entry.Key.materializedData() != "left" || entry.Value.materializedData() != "right" {
			t.Fatalf("map entry after collection = %#v", entry)
		}
	}
}

func TestManagedMapReferencesKeepYoungBackingAlive(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, Slice<Int>>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, value, newVMValue("Int", int64(1)), newOwnedSliceValue("Slice<Int>", []vmValue{newVMValue("Int", int64(7))})); err != nil {
		t.Fatal(err)
	}
	if _, err := module.vm.heap.collect([]guestRef{value.ref}, true); err != nil {
		t.Fatal(err)
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize after collection")
	}
	entry, found := managed.loadValue(vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 1})
	if !found {
		t.Fatal("collected entry missing")
	}
	slice, ok := entry.payload().(*vmSlice)
	if !ok || slice == nil || slice.valueAt(0).materializedData() != int64(7) {
		t.Fatalf("map value lost its backing after collection: %#v", entry)
	}
}

func TestManagedMapMutationUsesCurrentWorkerBatch(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := newMapValueWithCapacityBatch(module, "Map<Int, Slice<Int>>", nil, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := module.vm.heap.acquireBatch(managedBatchCredit, managedBatchHandles)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValueWithBatch(module, value, newVMValue("Int", int64(1)), newOwnedSliceValue("Slice<Int>", []vmValue{newVMValue("Int", int64(9))}), batch); err != nil {
		batch.abortUnfinished()
		_ = batch.flush()
		t.Fatal(err)
	}
	if batch.committed == 0 {
		batch.abortUnfinished()
		_ = batch.flush()
		t.Fatal("map mutation bypassed the current worker batch")
	}
	if err := batch.flush(); err != nil {
		t.Fatal(err)
	}
	managed, ok := materializeManagedMap(value)
	if !ok {
		t.Fatal("map did not materialize")
	}
	entry, found := managed.loadValue(vmMapKey{Kind: vmMapKeyInt, TypeIdentity: "Int", Int64: 1})
	if !found {
		t.Fatal("batch mutation did not publish map entry")
	}
	slice, ok := entry.payload().(*vmSlice)
	if !ok || slice == nil || slice.valueAt(0).materializedData() != int64(9) {
		t.Fatalf("batch mutation produced invalid map value: %#v", entry)
	}
}
