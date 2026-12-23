package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/d7z-team/mini-go/ffi"
)

type instanceLifecycle uint32

const (
	instanceOpen instanceLifecycle = iota
	instanceFaulted
	instanceClosing
	instanceClosed
)

// ErrInstanceFaulted reports that an unrecovered panic or runtime failure left
// the instance state unsuitable for another execution or patch.
var ErrInstanceFaulted = errors.New("runtime instance is faulted")

type Instance struct {
	vm               *vm
	parallelism      int
	executor         *Executor
	driveMu          sync.Mutex
	batch            *taskBatch
	active           atomic.Pointer[Execution]
	lifecycle        atomic.Uint32
	terminalMu       sync.RWMutex
	terminalErr      error
	debugMu          sync.RWMutex
	debugPaused      *Execution
	doneOnce         sync.Once
	done             chan struct{}
	supervisor       atomic.Pointer[executionJob]
	supervisorRetry  atomic.Bool
	patchMu          sync.Mutex
	pendingPatch     *PatchPlan
	shutdownOnce     sync.Once
	shutdownDone     chan struct{}
	shutdownErr      error
	hostCapabilities map[string]struct{}
	releaseAdmission func()
	serviceBudget    *ServiceBudget
}

func (p *Program) Instantiate(ctx context.Context, options InstanceOptions) (_ *Instance, err error) {
	origin := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p == nil || p.code == nil || p.code.root == nil {
		return nil, errors.New("nil program")
	}
	if err := options.validate(); err != nil {
		return nil, err
	}
	executor := options.Executor
	if executor == nil {
		executor = defaultExecutor()
	}
	installed := make(map[string]struct{})
	if bridge, ok := options.FFI.(ffi.CapabilityBridge); ok {
		for _, capability := range bridge.HostCapabilities() {
			if strings.TrimSpace(capability) != capability || capability == "" {
				return nil, fmt.Errorf("FFI bridge advertises invalid host capability %q", capability)
			}
			if _, duplicate := installed[capability]; duplicate {
				return nil, fmt.Errorf("FFI bridge advertises duplicate host capability %q", capability)
			}
			installed[capability] = struct{}{}
		}
	}
	for _, capability := range p.code.image.Capabilities {
		if _, ok := installed[capability]; !ok {
			return nil, fmt.Errorf("program requires unavailable host capability %q", capability)
		}
	}

	var release func()
	if options.Budget != nil {
		release, err = options.Budget.instances.reserve(ctx, 1)
		if err != nil {
			return nil, err
		}
	}
	// The constructor owns these resources until registration. An executor
	// can start shutting the instance down as soon as it becomes visible.
	var machine *vm
	registered := false
	defer func() {
		if registered {
			return
		}
		if machine != nil {
			if machine.ffiSession != nil {
				err = errors.Join(err, machine.ffiSession.Shutdown(context.Background()))
			}
			machine.closeRevisions()
			machine.debugger.mu.Lock()
			machine.debugger.bound = false
			machine.debugger.mu.Unlock()
		}
		if release != nil {
			release()
		}
	}()

	machine, err = p.newVM(options, origin)
	if err != nil {
		return nil, err
	}
	if _, err := machine.revision.Load().ensureManagedAnchor(); err != nil {
		return nil, err
	}
	if options.FFI != nil {
		session, err := options.FFI.Open(ctx)
		if err != nil {
			return nil, fmt.Errorf("open FFI session: %w", err)
		}
		if session == nil {
			return nil, errors.New("FFI bridge returned a nil session")
		}
		machine.ffiSession = session
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.Clock == nil && p.code.readsClock {
		if source, ok := machine.ffiSession.(ffi.ClockSession); ok {
			if err := machine.sampleClock(ctx, source); err != nil {
				return nil, fmt.Errorf("sample instance clock: %w", err)
			}
		}
	}

	instance := &Instance{
		vm: machine, executor: executor, parallelism: max(1, options.Parallelism),
		done: make(chan struct{}), shutdownDone: make(chan struct{}),
		hostCapabilities: installed, releaseAdmission: release, serviceBudget: options.Budget,
	}
	machine.instance = instance
	instance.supervisor.Store(executor.pool.job(instance.supervise))
	_, hasInit := p.code.root.Functions[moduleInitFunctionID]
	if err := executor.register(instance); err != nil {
		return nil, err
	}
	registered = true
	if hasInit {
		execution, startErr := instance.start(ctx, false, machine.prepareRootInitialization)
		if startErr == nil {
			_, startErr = execution.Wait(ctx)
		}
		if startErr != nil {
			_ = instance.Shutdown(context.Background())
			return nil, fmt.Errorf("initialize root module: %w", startErr)
		}
	}
	return instance, nil
}

func (options InstanceOptions) validate() error {
	if err := validateLimits(options.Limits); err != nil {
		return err
	}
	if interval := options.GuestProfile.SampleEvery; interval != 0 && interval&(interval-1) != 0 {
		return errors.New("guest profile sample interval must be a power of two")
	}
	if options.GuestProfile.MaxEntries < 0 {
		return errors.New("guest profile entry limit cannot be negative")
	}
	if options.Parallelism < 0 {
		return errors.New("instance parallelism cannot be negative")
	}
	if executor := options.Executor; executor != nil {
		if executor.pool == nil || executor.workers <= 0 {
			return errors.New("runtime executor is unavailable")
		}
		// Avoid opening a session on a closed executor. Registration checks
		// again under the same lock in case shutdown started during setup.
		executor.mu.Lock()
		closing := executor.closing
		executor.mu.Unlock()
		if closing {
			return errExecutorClosing
		}
	}
	return nil
}
