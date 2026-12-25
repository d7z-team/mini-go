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

// The heap holds its lock during reclaim. Defer byte release until collection ends.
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
	vm.releaseDynamicTypeLocked(key)
}

func (vm *vm) releaseDynamicTypeLocked(key string) {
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
	cost = min(cost, vm.dynamicTypeBytes)
	vm.dynamicTypeBytes -= cost
	vm.reflectMetadataReleases += cost
}

func (vm *vm) drainReflectMetadataReleases() {
	if vm == nil {
		return
	}
	vm.reflectMetadataMu.Lock()
	// Aborted inline writes get no reclaim callback. Check each new owner once.
	for ref := range vm.reflectTypeOwnerCandidates {
		delete(vm.reflectTypeOwnerCandidates, ref)
		if vm.heap != nil {
			if _, err := vm.heap.resolveObject(ref); err == nil {
				continue
			}
		}
		key := vm.reflectTypeOwners[ref]
		delete(vm.reflectTypeOwners, ref)
		if count := vm.reflectTypeOwnerCounts[key]; count > 1 {
			vm.reflectTypeOwnerCounts[key] = count - 1
		} else {
			delete(vm.reflectTypeOwnerCounts, key)
		}
	}
	// Constructors may cache a type without publishing it to guest storage.
	for key := range vm.reflectDynamicTypeCosts {
		if vm.reflectTypeOwnerCounts[key] == 0 {
			vm.releaseDynamicTypeLocked(key)
		}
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
