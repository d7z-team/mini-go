package runtime

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/d7z-team/mini-go/compiler/types"
)

type moduleRegistry struct {
	modules   map[string]*moduleInstance
	instances map[types.TypeKey]*moduleInstance
	revision  uint64
}

type moduleInitState uint8

const (
	moduleUninitialized moduleInitState = iota
	moduleInitializing
	moduleReady
	moduleFailed
)

type moduleState struct {
	ready     atomic.Bool
	globals   map[string]*slot
	initState moduleInitState
	initErr   error
	initTask  *executionTask
}

func (s *moduleState) beginInitialization() {
	s.initState = moduleInitializing
	s.initErr = nil
}

func (s *moduleState) finishInitialization(err error) {
	if s.initState != moduleInitializing {
		return
	}
	if err != nil {
		s.initState = moduleFailed
		s.initErr = err
	} else {
		s.initState = moduleReady
		s.ready.Store(true)
	}
	s.initTask = nil
}

type moduleInstance struct {
	executable             *executable
	registry               *moduleRegistry
	revision               *instanceRevision
	vm                     *vm
	state                  *moduleState
	constantData           []cachedConstant
	globalCells            []*slot
	framePoolMu            sync.Mutex
	framePools             map[string][]*frame
	framePoolBytes         int64
	framePoolPhysicalBytes int64
	framePoolResidentBytes uint64

	localizeTypeCache            metadataCache[string, string]
	qualifyTypeCache             metadataCache[string, string]
	qualifiedTypeCache           metadataCache[string, qualifiedTypeResolution]
	underlyingTypeCache          metadataCache[string, typeTextResolution]
	interfaceTypeCache           metadataCache[string, typeTextResolution]
	typeIdentityCache            metadataCache[string, typeTextResolution]
	runtimeTypeCache             metadataCache[string, vmType]
	runtimeTypes                 metadataCache[types.TypeRef, vmType]
	resolvedRuntimeTypes         metadataCache[types.TypeRef, vmType]
	zeroValueCache               metadataCache[types.TypeRef, vmValue]
	structFieldsCache            metadataCache[string, structFieldsResolution]
	structSchemaCache            metadataCache[string, *structSchema]
	interfaceMethodsCache        metadataCache[vmType, methodSetResolution]
	declaredMethodSetCache       metadataCache[string, methodSetResolution]
	valueMethodSetCache          metadataCache[string, methodSetResolution]
	methodFunctionCache          metadataCache[string, methodFunctionResolution]
	interfaceCalls               []atomic.Pointer[interfaceCallCache]
	interfaceImplementationCache metadataCache[[2]vmType, boolResolution]
	typeInfoCache                metadataCache[types.TypeID, TypeInfo]
}

type cachedConstant struct {
	mu     sync.Mutex
	result atomic.Pointer[constantResult]
}

type constantResult struct {
	value vmValue
	err   error
}

type qualifiedTypeResolution struct {
	module   *moduleInstance
	name     string
	revision uint64
	found    bool
}

type typeTextResolution struct {
	text     string
	revision uint64
	found    bool
}

type structFieldsResolution struct {
	fields []TypeFieldInfo
	found  bool
}

type methodSetResolution struct {
	methods  map[string]string
	revision uint64
}

type methodFunctionResolution struct {
	module       *moduleInstance
	functionID   string
	signature    string
	receiverType string
	revision     uint64
	found        bool
}

type boolResolution struct {
	value    bool
	revision uint64
}

func (m *moduleInstance) formatType(ref types.TypeRef) string {
	return m.runtimeType(ref).String()
}

func (m *moduleInstance) runtimeType(ref types.TypeRef) vmType {
	if m == nil || m.executable == nil {
		return runtimeTypeWithTable(ref, nil)
	}
	if typ, ok := m.executable.runtimeTypes[ref]; ok {
		return typ
	}
	if runtimeType, ok := m.runtimeTypes.load(ref); ok {
		return runtimeType
	}
	runtimeType := runtimeTypeWithTable(ref, &m.executable.Artifact.TypeTable)
	runtimeType = runtimeType.withDisplay(types.FormatWithTable(&m.executable.Artifact.TypeTable, ref), runtimeType.isStandalone())

	m.runtimeTypes.store(ref, runtimeType)
	return runtimeType
}

type functionRef struct {
	ModulePath string
	FunctionID string
	exact      *moduleInstance
	// captureSlots follows the callee declaration order and is the sole
	// runtime ownership of captured cells. Symbolic names are projected from
	// the callee declaration when a reflection/managed boundary needs them.
	captureSlots []*slot
}

func newModuleRegistry() *moduleRegistry {
	return &moduleRegistry{modules: make(map[string]*moduleInstance)}
}

func (r *moduleRegistry) addModule(instance *moduleInstance) error {
	if instance == nil || instance.executable == nil {
		return errors.New("nil module")
	}
	path := instance.executable.Artifact.Module.Path
	if path == "" {
		return errors.New("module missing path")
	}
	if r.modules == nil {
		r.modules = make(map[string]*moduleInstance)
	}
	if _, exists := r.modules[path]; exists {
		return fmt.Errorf("duplicate module %q", path)
	}
	instance.registry = r
	r.modules[path] = instance
	for _, node := range instance.executable.Artifact.TypeTable.MaterializedInstances(path) {
		previous := r.instances[node.Identity]
		if previous == nil || path == node.Identity.ModulePath ||
			previous.modulePath() != node.Identity.ModulePath && path < previous.modulePath() {
			if r.instances == nil {
				r.instances = make(map[types.TypeKey]*moduleInstance)
			}
			r.instances[node.Identity] = instance
		}
	}
	r.revision++
	return nil
}

func (r *moduleRegistry) module(path string) (*moduleInstance, bool) {
	if r == nil {
		return nil, false
	}
	module, ok := r.modules[path]
	return module, ok
}

// A fresh instance owns all globals. A patch keeps the cells for globals
// whose types still match so existing closures see the same storage.
func newModuleInstance(executable *executable, previous *moduleInstance) *moduleInstance {
	instance := &moduleInstance{
		interfaceCalls: make([]atomic.Pointer[interfaceCallCache], executable.InterfaceCallSites),
		executable:     executable,
		state:          &moduleState{globals: make(map[string]*slot, len(executable.Artifact.Globals))},
		constantData:   make([]cachedConstant, len(executable.Artifact.Constants)),
		globalCells:    make([]*slot, len(executable.Artifact.Globals)),
		framePools:     make(map[string][]*frame),
	}
	if previous != nil {
		instance.state.initState = previous.state.initState
		instance.state.initErr = previous.state.initErr
		instance.state.ready.Store(previous.state.initState == moduleReady)
	}
	for i, global := range executable.Artifact.Globals {
		typ := instance.runtimeType(global.Type)
		var cell *slot
		if previous != nil {
			cell = previous.state.globals[global.ID]
		}
		if cell == nil || cell.typ.String() != typ.String() {
			_, variadic, _ := instance.functionTypeInfo(global.Type)
			cell = newSlot(typ, instance, variadic)
			if executable.StableGlobals[global.ID] {
				cell.stable = &stableGlobal{}
			}
		}
		instance.state.globals[global.ID] = cell
		instance.globalCells[i] = cell
	}
	return instance
}

func (m *moduleInstance) constantValueAt(index int) (vmValue, error) {
	entry := &m.constantData[index]
	if result := entry.result.Load(); result != nil {
		return result.value, result.err
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if result := entry.result.Load(); result != nil {
		return result.value, result.err
	}
	constant := m.executable.Artifact.Constants[index]
	value, err := m.decodeConstant(m.runtimeType(constant.Type), constant.Value)
	if err != nil {
		err = fmt.Errorf("constant %s: %w", constant.ID, err)
	}
	entry.result.Store(&constantResult{value: value, err: err})
	return value, err
}

func (m *moduleInstance) constantValue(id string) (vmValue, bool, error) {
	if m == nil {
		return vmValue{}, false, errors.New("nil module")
	}
	index, ok := m.executable.Constants[id]
	if !ok {
		return vmValue{}, false, nil
	}
	value, err := m.constantValueAt(index)
	return value, true, err
}
