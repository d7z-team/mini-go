package runtime

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

var reflectRuntimeTypeIdentity = types.TypeKey{ModulePath: "reflect", DeclID: "runtimeType"}

// The identity string backing outlives every inline copy of its type record.
func (vm *vm) trackReflectKeyBacking(ref guestRef, key string) {
	if !ref.valid() || key == "" {
		return
	}
	vm.reflectMetadataMu.Lock()
	defer vm.reflectMetadataMu.Unlock()
	if vm.reflectTypeOwners == nil {
		vm.reflectTypeOwners = make(map[guestRef]string)
		vm.reflectTypeOwnerCounts = make(map[string]uint32)
		vm.reflectTypeOwnerCandidates = make(map[guestRef]struct{})
	}
	if _, exists := vm.reflectTypeOwners[ref]; exists {
		return
	}
	vm.reflectTypeOwners[ref] = key
	vm.reflectTypeOwnerCounts[key]++
	vm.reflectTypeOwnerCandidates[ref] = struct{}{}
}

// reclaimReflectTypeOwner runs from the heap reclaim callback while the heap
// lock is held. It only updates side metadata and queues the logical control
// bytes for release; releasing through the heap here would deadlock.
func (vm *vm) reclaimReflectTypeOwner(ref guestRef) {
	if vm == nil || !ref.valid() {
		return
	}
	vm.reflectMetadataMu.Lock()
	defer vm.reflectMetadataMu.Unlock()
	delete(vm.reflectTypeOwnerCandidates, ref)
	key, exists := vm.reflectTypeOwners[ref]
	if !exists {
		return
	}
	delete(vm.reflectTypeOwners, ref)
	if count := vm.reflectTypeOwnerCounts[key]; count > 1 {
		vm.reflectTypeOwnerCounts[key] = count - 1
		return
	}
	delete(vm.reflectTypeOwnerCounts, key)
	cost, dynamic := vm.reflectDynamicTypeCosts[key]
	if !dynamic {
		return
	}
	delete(vm.reflectDynamicTypeCosts, key)
	vm.reflectTypes.delete(key)
	vm.reflectTypeValues.delete(key)
	if vm.dynamicTypeCount > 0 {
		vm.dynamicTypeCount--
	}
	if cost > 0 {
		if cost > vm.dynamicTypeBytes {
			cost = vm.dynamicTypeBytes
		}
		vm.dynamicTypeBytes -= cost
		vm.reflectMetadataReleases += cost
	}
}

// drainReflectMetadataReleases is called after managed collection has dropped
// the heap owner lock. Dynamic reflection metadata uses the same control
// ledger as other runtime-owned state, so its bytes must be released through
// the normal heap path rather than adjusting counters directly.
func (vm *vm) drainReflectMetadataReleases() {
	if vm == nil {
		return
	}
	vm.reflectMetadataMu.Lock()
	// Inline encoding can publish a concrete record before its enclosing
	// aggregate is committed. If that aggregate later aborts, no reclaim
	// callback is emitted for the reserved ticket; prune only those candidate
	// owner edges before deciding which metadata is unowned. Published records
	// are removed from this set by their heap reclaim callback.
	for ref := range vm.reflectTypeOwnerCandidates {
		delete(vm.reflectTypeOwnerCandidates, ref)
		key, exists := vm.reflectTypeOwners[ref]
		if !exists {
			continue
		}
		if vm.heap == nil {
			delete(vm.reflectTypeOwners, ref)
		} else if _, err := vm.heap.resolveObject(ref); err == nil {
			continue
		} else {
			delete(vm.reflectTypeOwners, ref)
		}
		if count := vm.reflectTypeOwnerCounts[key]; count > 1 {
			vm.reflectTypeOwnerCounts[key] = count - 1
		} else {
			delete(vm.reflectTypeOwnerCounts, key)
		}
	}
	// A dynamic type constructor may finish without publishing its Type into
	// guest storage. The cache is deliberately not a root, so an ownerless
	// entry is discarded at the same collection boundary as dead managed
	// records. This also prevents detached cache values from keeping metadata
	// alive indefinitely.
	for key, cost := range vm.reflectDynamicTypeCosts {
		if vm.reflectTypeOwnerCounts[key] != 0 {
			continue
		}
		delete(vm.reflectDynamicTypeCosts, key)
		vm.reflectTypes.delete(key)
		vm.reflectTypeValues.delete(key)
		if vm.dynamicTypeCount > 0 {
			vm.dynamicTypeCount--
		}
		if cost > vm.dynamicTypeBytes {
			cost = vm.dynamicTypeBytes
		}
		vm.dynamicTypeBytes -= cost
		vm.reflectMetadataReleases += cost
	}
	pending := vm.reflectMetadataReleases
	vm.reflectMetadataReleases = 0
	vm.reflectMetadataMu.Unlock()
	vm.releaseAllocationBytes(pending)
}

func (vm *vm) recordDynamicTypeCost(key string, bytes int64) {
	if vm == nil || strings.TrimSpace(key) == "" || bytes <= 0 {
		return
	}
	vm.reflectMetadataMu.Lock()
	if vm.reflectDynamicTypeCosts == nil {
		vm.reflectDynamicTypeCosts = make(map[string]int64)
	}
	vm.reflectDynamicTypeCosts[key] = bytes
	vm.reflectMetadataMu.Unlock()
}

func (vm *vm) clearReflectTypeMetadata() {
	if vm == nil {
		return
	}
	vm.reflectMetadataMu.Lock()
	vm.reflectTypeOwners = nil
	vm.reflectTypeOwnerCounts = nil
	vm.reflectTypeOwnerCandidates = nil
	vm.reflectDynamicTypeCosts = nil
	vm.reflectMetadataReleases = 0
	vm.reflectMetadataMu.Unlock()
}
