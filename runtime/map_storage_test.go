package runtime

import (
	"sync"
	"testing"
)

func TestMapStorageConcurrentPublicationKeepsIdentity(t *testing.T) {
	for _, workers := range []int{1, 2, 4} {
		data := newVMMap(0)
		start := make(chan struct{})
		var group sync.WaitGroup
		for worker := range workers {
			group.Go(func() {
				<-start
				for index := worker; index < 64; index += workers {
					key := vmMapKey{Kind: vmMapKeyInt, Int64: int64(index)}
					value := newVMValue("Int", int64(index))
					if err := data.storeWithBatch(key, vmMapEntry{Key: value, Value: value}, nil); err != nil {
						t.Error(err)
					}
					for key, entry := range data.snapshot() {
						if entry.Key.materializedData() != key.Int64 || entry.Value.materializedData() != key.Int64 {
							t.Errorf("inconsistent entry for %v", key)
						}
					}
				}
			})
		}
		close(start)
		group.Wait()
		if data.length() != 64 {
			t.Fatalf("workers=%d: size=%d", workers, data.length())
		}
		before := data.snapshot()
		for key, entry := range before {
			if err := data.storeWithBatch(key, vmMapEntry{Key: entry.Key, Value: newVMValue("Int", int64(100))}, nil); err != nil {
				t.Fatal(err)
			}
			updated, ok := data.loadIdentity(entry.identity)
			if !ok || updated.Value.materializedData() != int64(100) {
				t.Fatal("replacement changed entry identity")
			}
			if err := data.deleteEntryWithBatch(key, nil); err != nil {
				t.Fatal(err)
			}
			if err := data.storeWithBatch(key, entry, nil); err != nil {
				t.Fatal(err)
			}
			if _, ok := data.loadIdentity(entry.identity); ok {
				t.Fatal("deleted identity resolved to a reinserted entry")
			}
		}
		if err := data.clearWithBatch(nil); err != nil {
			t.Fatal(err)
		}
		if data.length() != 0 || len(data.entryIdentities()) != 0 {
			t.Fatal("clear retained entries or identities")
		}
		if len(before) != 64 {
			t.Fatal("snapshot changed after map mutation")
		}
	}
}
