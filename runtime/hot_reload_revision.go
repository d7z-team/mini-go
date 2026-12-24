package runtime

import (
	"errors"
	"slices"
	"sync"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type instanceRevision struct {
	availableOps    []bool
	handlers        []func(OpFrame)
	disabledOps     ir.Extensions
	mu              sync.Mutex
	anchorMu        sync.Mutex
	anchor          guestRef
	anchorReclaimed bool
	owner           *vm
	generation      uint64
	code            *programCode
	symbols         *symbolIndex
	root            *moduleInstance
	modules         *moduleRegistry
	moduleOrder     []*moduleInstance
	entry           string
	pins            int
	rootRetained    bool
	retired         bool
	closed          bool
}

func (revision *instanceRevision) retain() bool {
	if revision == nil {
		return false
	}
	revision.mu.Lock()
	if revision.closed {
		revision.mu.Unlock()
		return false
	}
	revision.pins++
	revision.mu.Unlock()
	return true
}

func (revision *instanceRevision) release() {
	if revision == nil {
		return
	}
	revision.mu.Lock()
	if revision.pins > 0 {
		revision.pins--
	}
	if revision.pins == 0 && revision.retired && revision.owner != nil {
		revision.owner.retentionCollectionRequested.Store(true)
	}
	revision.closeReadyLocked()
	closed := revision.closed
	revision.mu.Unlock()
	if closed && revision.owner != nil {
		revision.owner.removeRetiredRevision(revision)
	}
}

func (revision *instanceRevision) closeReadyLocked() {
	if revision == nil || revision.closed || !revision.retired || revision.rootRetained || revision.pins != 0 {
		return
	}
	revision.closed = true
	revision.releasePayloadLocked()
}

func (revision *instanceRevision) retire(rootRetained bool) {
	if revision == nil {
		return
	}
	revision.mu.Lock()
	revision.retired = true
	revision.rootRetained = rootRetained
	revision.closeReadyLocked()
	revision.mu.Unlock()
}

func (revision *instanceRevision) setRootRetained(retained bool) {
	if revision == nil {
		return
	}
	revision.mu.Lock()
	revision.rootRetained = retained
	revision.closeReadyLocked()
	revision.mu.Unlock()
}

func (revision *instanceRevision) close() {
	if revision == nil {
		return
	}
	revision.mu.Lock()
	if revision.closed {
		revision.mu.Unlock()
		return
	}
	revision.closed = true
	revision.releasePayloadLocked()
	revision.mu.Unlock()
}

func (revision *instanceRevision) releasePayloadLocked() {
	for _, module := range revision.moduleOrder {
		if module == nil {
			continue
		}
		module.framePoolMu.Lock()
		for _, frames := range module.framePools {
			for _, frame := range frames {
				frame.discardStorage()
			}
		}
		if module.framePoolPhysicalBytes != 0 {
			if module.vm != nil {
				module.vm.idleFrameBytes.Add(-module.framePoolPhysicalBytes)
			}
			module.framePoolPhysicalBytes = 0
		}
		module.framePoolBytes = 0
		if module.framePoolResidentBytes != 0 && module.vm != nil && module.vm.heap != nil {
			heap := module.vm.heap
			heap.mu.Lock()
			if !heap.closed {
				heap.counters.residentPageBytes -= module.framePoolResidentBytes
			}
			heap.mu.Unlock()
			module.framePoolResidentBytes = 0
		}
		module.framePools = nil
		module.framePoolMu.Unlock()
		module.interfaceCalls = nil
	}
	revision.code = nil
	revision.symbols = nil
	revision.root = nil
	revision.handlers = nil
	revision.availableOps = nil
	revision.modules = nil
	clear(revision.moduleOrder)
	revision.moduleOrder = nil
}

func (code *programCode) bindOperations(disabled ir.Extensions, set *InstructionSet) ([]bool, []func(OpFrame), error) {
	disabled = disabled.Union(code.disabledExtensions)
	handlers := make([]func(OpFrame), len(code.instructions))
	var keys []string
	if set != nil && len(code.instructions) != 0 {
		var blocked []string
		if !disabled.Empty() {
			blocked = disabled.Names()
		}
		for i, spec := range code.instructions {
			handler, err := set.handler(spec)
			if err != nil {
				return nil, nil, err
			}
			if _, denied := slices.BinarySearch(blocked, spec.Key); denied || handler == nil {
				continue
			}
			handlers[i] = handler
			keys = append(keys, spec.Key)
		}
	}
	external, err := ir.OperationExtensions(keys)
	if err != nil {
		return nil, nil, err
	}
	implemented := code.implementedExtensions.Union(external)
	available := make([]bool, len(code.queries))
	for i, query := range code.queries {
		available[i] = query.Intersection(implemented) == query && query.Intersection(disabled).Empty()
	}
	return available, handlers, nil
}

func (vm *vm) newRevision(program *Program, previous *instanceRevision, disabled ir.Extensions) (*instanceRevision, error) {
	code := program.code
	available, handlers, err := code.bindOperations(disabled, vm.instructions)
	if err != nil {
		return nil, err
	}
	revision := &instanceRevision{
		availableOps: available, handlers: handlers, disabledOps: disabled,
		owner: vm, generation: 1, code: code, symbols: program.symbols,
		modules: newModuleRegistry(), moduleOrder: make([]*moduleInstance, len(code.moduleOrder)),
	}
	var oldModules *moduleRegistry
	if previous != nil {
		revision.generation = previous.generation + 1
		oldModules = previous.modules
	}
	if entry, ok := code.image.DefaultEntry(); ok {
		revision.entry = code.entries[entry.Name]
	}
	for index, path := range code.moduleOrder {
		old, _ := oldModules.module(path)
		module := newModuleInstance(code.modules[path], old)
		module.revision = revision
		module.vm = vm
		if err := revision.modules.addModule(module); err != nil {
			return nil, err
		}
		revision.moduleOrder[index] = module
		if path == code.image.Root {
			revision.root = module
		}
	}
	if revision.root == nil {
		return nil, errors.New("target revision has no root module")
	}
	return revision, nil
}

// Revision returns the revision currently used for new calls.
func (i *Instance) Revision() RevisionInfo {
	if i == nil || i.vm == nil {
		return RevisionInfo{}
	}
	revision := i.vm.revision.Load()
	if revision == nil || revision.code == nil {
		return RevisionInfo{}
	}
	return RevisionInfo{Generation: revision.generation, Hash: revision.code.image.Hash, SymbolsHash: revision.symbolsHash()}
}

func (revision *instanceRevision) symbolsHash() string {
	if revision == nil || revision.symbols == nil {
		return ""
	}
	return revision.symbols.hash
}
