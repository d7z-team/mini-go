package runtime

import (
	"errors"
	"testing"

	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestManagedWaitableCapacityUsesElementStorageCost(t *testing.T) {
	for _, test := range []struct {
		typ   string
		width uint64
	}{
		{"Bool", 1},
		{"Int16", 2},
		{"Int", 8},
		{"String", 24},
		{"Array<3, Int>", 24},
		{"struct{Small:Bool,Wide:Int}", 9},
	} {
		t.Run(test.typ, func(t *testing.T) {
			module := newManagedValueTestModule()
			module.vm.heap.maxGuestBytes = 2*bytecode.StorageRecordHeaderBytes + bytecode.StorageChannelHeaderBytes + 5*test.width
			channel, err := makeWaitableValue(module, "Waitable<"+test.typ+">", newVMValue("Int", int64(5)))
			if err != nil {
				t.Fatal(err)
			}
			if got := module.vm.heap.stats().occupiedBytes; got != module.vm.heap.maxGuestBytes {
				t.Fatalf("channel storage = %d, want %d", got, module.vm.heap.maxGuestBytes)
			}
			if _, err := module.vm.heap.collect([]guestRef{channel.ref}, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedWaitableRingCopiesValuesAndTracesWrappedReferences(t *testing.T) {
	module := newManagedValueTestModule()
	const elem = "struct{Items:Array<2, Int>,Shared:Slice<Int>}"
	channel, err := makeWaitableValue(module, "Waitable<"+elem+">", newVMValue("Int", int64(2)))
	if err != nil {
		t.Fatal(err)
	}
	resource, err := waitableValueData(module, channel)
	if err != nil {
		t.Fatal(err)
	}
	module.vm.heap.poisonCollected = true
	for range 2 {
		if _, err := module.vm.heap.collect([]guestRef{channel.ref}, false); err != nil {
			t.Fatal(err)
		}
	}
	source := module.adoptValue(newRuntimeStructValue(module, elem, map[string]vmValue{
		"Items":  newVMValue("Array<2, Int>", []vmValue{newVMValue("Int", int64(7)), newVMValue("Int", int64(8))}),
		"Shared": newOwnedSliceValue("Slice<Int>", []vmValue{newVMValue("Int", int64(11))}),
	}))
	if err := module.vm.takeAllocationFailure(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := resource.appendBuffer(source); err != nil {
			t.Fatal(err)
		}
	}
	items, err := loadFieldValue(module, source, "Items")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, items, newVMValue("Int", int64(0)), newVMValue("Int", int64(99))); err != nil {
		t.Fatal(err)
	}
	first, ok, err := resource.tryReceive(nil)
	if err != nil || !ok {
		t.Fatalf("first receive: ok=%t err=%v", ok, err)
	}
	// Reuse the first ring slot while the received value remains live.
	if err := resource.appendBuffer(source); err != nil {
		t.Fatal(err)
	}
	if _, err := module.vm.heap.collect([]guestRef{channel.ref, first.ref}, false); err != nil {
		t.Fatal(err)
	}
	firstItems, err := loadFieldValue(module, first, "Items")
	if err != nil || firstItems.payload().(*vmArray).valueAt(0).materializedData() != int64(7) {
		t.Fatalf("received value was overwritten: %v", err)
	}
	shared, err := loadFieldValue(module, first, "Shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setIndexValue(module, shared, newVMValue("Int", int64(0)), newVMValue("Int", int64(13))); err != nil {
		t.Fatal(err)
	}
	// Only the channel remains a root; buffered aggregate references keep the
	// shared slice backing alive, independently of the source/received records.
	if _, err := module.vm.heap.collect([]guestRef{channel.ref}, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{7, 99} {
		value, ok, err := resource.tryReceive(nil)
		if err != nil || !ok {
			t.Fatalf("wrapped receive: ok=%t err=%v", ok, err)
		}
		items, err := loadFieldValue(module, value, "Items")
		if err != nil || items.payload().(*vmArray).valueAt(0).materializedData() != want {
			t.Fatalf("ring value = %v, want %d: %v", items, want, err)
		}
		shared, err := loadFieldValue(module, value, "Shared")
		if err != nil || shared.payload().(*vmSlice).valueAt(0).materializedData() != int64(13) {
			t.Fatalf("shared slice lost: %v", err)
		}
	}
}

func TestManagedWaitableReceiveCommitsWaitingSenderAfterSuccessfulCopy(t *testing.T) {
	module := newManagedValueTestModule()
	channel, err := makeWaitableValue(module, "Waitable<Array<2, Int>>", newVMValue("Int", int64(1)))
	if err != nil {
		t.Fatal(err)
	}
	resource, err := waitableValueData(module, channel)
	if err != nil {
		t.Fatal(err)
	}
	value := newVMValue("Array<2, Int>", []vmValue{newVMValue("Int", int64(7)), newVMValue("Int", int64(8))})
	if err := resource.appendBuffer(value); err != nil {
		t.Fatal(err)
	}
	next := newVMValue("Array<2, Int>", []vmValue{newVMValue("Int", int64(41)), newVMValue("Int", int64(42))})
	sender, err := module.vm.prepareChannelSelection(nil, module, []channelSelectCase{{channel: channel, send: true, value: next}})
	if err != nil {
		t.Fatal(err)
	}
	if sender.tryCommit() {
		t.Fatal("send committed into a full buffer")
	}
	sender.register()
	before := module.vm.heap.stats()
	module.vm.heap.maxGuestBytes = before.occupiedBytes
	if _, _, _, err := waitableTryRecvValue(module, channel); !errors.Is(err, errManagedCollection) {
		t.Fatalf("receive error = %v", err)
	}
	if sender.done || resource.selectHead == nil || resource.bufferLen() != 1 || module.vm.heap.stats().reservedBytes != 0 {
		t.Fatal("failed receive consumed buffer or leaked reservation")
	}
	module.vm.heap.maxGuestBytes = 0
	got, ok, _, err := waitableTryRecvValue(module, channel)
	if err != nil || !ok || got.payload().(*vmArray).valueAt(0).materializedData() != int64(7) {
		t.Fatalf("retry value = %v: %v", got, err)
	}
	if !sender.done || sender.err != nil || resource.selectHead != nil || resource.bufferLen() != 1 {
		t.Fatal("receive did not commit the waiting sender into the freed slot")
	}
	if err := waitableCloseValue(module, channel); err != nil {
		t.Fatal(err)
	}
	got, ok, _, err = waitableTryRecvValue(module, channel)
	if err != nil || !ok || got.payload().(*vmArray).valueAt(0).materializedData() != int64(41) {
		t.Fatalf("buffered value after close = %v: %v", got, err)
	}
}

func TestManagedWaitableRetainsBufferedStringAcrossCollection(t *testing.T) {
	module := newManagedValueTestModule()
	channel, err := makeWaitableValue(module, "Waitable<String>", newVMValue("Int", int64(2)))
	if err != nil {
		t.Fatal(err)
	}
	before := module.vm.heap.stats().occupiedBytes
	if ok, err := waitableTrySendValue(module, channel, newVMValue("String", "payload")); err != nil || !ok {
		t.Fatalf("send = %v, %v", ok, err)
	}
	if _, err := module.vm.heap.collect([]guestRef{channel.ref}, true); err != nil {
		t.Fatal(err)
	}
	value, ok, _, err := waitableTryRecvValue(module, channel)
	if err != nil || !ok || value.materializedData() != "payload" {
		t.Fatalf("receive = %#v, %v, %v", value, ok, err)
	}
	view, err := waitableValueData(module, channel)
	if err != nil {
		t.Fatal(err)
	}
	backing, _, _, _, _, err := view.managed.readState()
	if err != nil {
		t.Fatal(err)
	}
	slot := make([]byte, view.managed.layout.Stride)
	if err := module.vm.heap.read(backing, 0, slot); err != nil {
		t.Fatal(err)
	}
	for _, b := range slot {
		if b != 0 {
			t.Fatalf("consumed slot retained %x", slot)
		}
	}
	if _, err := module.vm.heap.collect([]guestRef{channel.ref}, true); err != nil {
		t.Fatal(err)
	}
	if got := module.vm.heap.stats().occupiedBytes; got != before {
		t.Fatalf("retained %d bytes, want %d", got, before)
	}
}

func TestImportClosedWaitableDrainsBufferedValues(t *testing.T) {
	src, dst := newManagedValueTestModule(), newManagedValueTestModule()
	ch, err := makeWaitableValue(src, "Waitable<Int>", newVMValue("Int", int64(1)))
	if err != nil {
		t.Fatal(err)
	}
	if sent, err := waitableTrySendValue(src, ch, newVMValue("Int", int64(42))); !sent || err != nil {
		t.Fatalf("send: %v, %v", sent, err)
	}
	if err := waitableCloseValue(src, ch); err != nil {
		t.Fatal(err)
	}
	resource, err := waitableValueData(src, ch)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := dst.importDetachedValue(newVMValue(ch.Type, resource), map[uintptr]guestRef{})
	if err != nil {
		t.Fatal(err)
	}
	value, ok, _, err := waitableTryRecvValue(dst, imported)
	if !ok || err != nil || value.materializedData() != int64(42) {
		t.Fatalf("buffered value: %v, %v, %v", value, ok, err)
	}
	if _, ok, closed, err := waitableTryRecvValue(dst, imported); ok || !closed || err != nil {
		t.Fatalf("drained: ok=%v closed=%v err=%v", ok, closed, err)
	}
}

func TestManagedWaitableIdentityCarriesFullPreparedTypeID(t *testing.T) {
	module := newManagedValueTestModule()
	value, err := makeWaitableValue(module, "Waitable<String>", newVMValue("Int", int64(1)))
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
		t.Fatalf("managed waitable type id = %d, want %d", got, want.ID)
	}
}

func TestManagedWaitableResourceOwnsItsTypeClosure(t *testing.T) {
	module := newManagedValueTestModule()
	channel, err := makeWaitableValue(module, "Waitable<Array<2, Int>>", newVMValue("Int", int64(1)))
	if err != nil {
		t.Fatal(err)
	}
	resource, ok := materializeManagedWaitable(channel)
	if !ok || resource == nil {
		t.Fatal("waitable did not materialize")
	}
	if resource.Type.table() == channel.Type.table() {
		t.Fatal("managed waitable resource retained the source type table")
	}
	info, ok := resource.Type.WaitableInfo()
	wantInfo, wantOK := channel.Type.WaitableInfo()
	if !ok || !wantOK || info.Elem.String() != wantInfo.Elem.String() {
		t.Fatalf("owned waitable type = %s, info=%+v", resource.Type, info)
	}
	if resource.ElemType.table() == channel.Type.table() {
		t.Fatal("managed waitable element retained the source type table")
	}
}

func TestManagedWaitableRollsBackIdentityWhenBackingAdmissionFails(t *testing.T) {
	module := newManagedValueTestModule()
	// Waitable identity publication precedes the variable-size backing record.
	module.vm.heap.maxGuestBytes = 16
	if _, err := makeWaitableValue(module, "Waitable<Int>", newVMValue("Int", int64(2))); err == nil {
		t.Fatal("waitable construction unexpectedly succeeded past the guest budget")
	}
	stats := module.vm.heap.stats()
	if stats.occupiedBytes != 0 || stats.reservedBytes != 0 {
		t.Fatalf("failed waitable construction retained admission: occupied=%d reserved=%d", stats.occupiedBytes, stats.reservedBytes)
	}
}

func TestManagedWaitableClosePreservesHostStateWhenPageWriteFails(t *testing.T) {
	module := newManagedValueTestModule()
	channel, err := makeWaitableValue(module, "Waitable<Int>", newVMValue("Int", int64(1)))
	if err != nil {
		t.Fatal(err)
	}
	resource, err := waitableValueData(module, channel)
	if err != nil || resource == nil {
		t.Fatalf("waitable resource was not materialized: %v", err)
	}
	if err := module.vm.heap.release(channel.ref); err != nil {
		t.Fatal(err)
	}
	if err := waitableCloseValue(module, channel); err == nil {
		t.Fatal("close unexpectedly succeeded after identity release")
	}
	if resource.Closed {
		t.Fatal("host waitable state changed after managed close failed")
	}
}
