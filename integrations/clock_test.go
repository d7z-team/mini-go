package integrations_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/ffi"
	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/rpc/router"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
	"github.com/d7z-team/mini-go/stdlib/host/clock"
)

type clockHandler func(context.Context) (int64, int32, error)

func (f clockHandler) Sample(ctx context.Context) (int64, int32, error) { return f(ctx) }

type clockBinder struct {
	rpc.Binder
	binds atomic.Int32
}

func (b *clockBinder) Bind(ctx context.Context, req rpc.BindRequest) (*rpc.RouteSet, error) {
	b.binds.Add(1)
	if b.Binder == nil {
		return nil, rpc.StatusError{Code: rpc.CodePermissionDenied}
	}
	return b.Binder.Bind(ctx, req)
}

func clockProgram(t *testing.T, dir string) *runtime.Program {
	t.Helper()
	const module = "integration/clock"
	engine := newIntegrationEngine(t, dir, module, target.Target{})
	program, report, err := engine.CompileContext(t.Context(), module, minigo.EntryPoint{Name: "read", Function: "Main"})
	if err != nil || !report.OK() {
		t.Fatalf("compile: %v %v", report.Diagnostics, err)
	}
	if caps := program.RequiredHostCapabilities(); len(caps) != 0 {
		t.Fatalf("clock must be optional: %v", caps)
	}
	return program
}

func TestInstanceClockRouting(t *testing.T) {
	program := clockProgram(t, "../testdata/runtime/source/instance_clock")
	pure := clockProgram(t, "testdata/execution/pure_time")
	const day = 86400
	contracts := []rpc.Contract{clock.ClockContract()}
	for _, tc := range []struct {
		name                           string
		local, missing, injected, pure bool
		contracts                      []rpc.Contract
		want                           int64
		binds, calls                   int32
	}{
		{name: "connection only", want: 42},
		{name: "empty scope", contracts: []rpc.Contract{}, want: 42},
		{name: "missing", contracts: contracts, missing: true, want: 42, binds: 2},
		{name: "contract", contracts: contracts, want: 46, binds: 2, calls: 2},
		{name: "local priority", local: true, contracts: contracts, want: 44, calls: 2},
		{name: "explicit priority", injected: true, local: true, contracts: contracts, want: 48},
		{name: "pure computation", pure: true, contracts: contracts, want: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, observed atomic.Int32
			provider := func(days int64) rpc.Provider {
				p, err := clock.NewClockProvider(clockHandler(func(context.Context) (int64, int32, error) {
					calls.Add(1)
					return days * day, 123, nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			routes := router.NewDefault()
			defer routes.ForceShutdown(context.Background())
			if !tc.missing {
				if _, err := routes.Register(provider(4), router.RegistrationOptions{MaxLeases: 1}); err != nil {
					t.Fatal(err)
				}
			}
			fallback := &clockBinder{Binder: routes}
			config := host.Options{Fallback: fallback, FallbackContracts: tc.contracts, Observer: func(e rpc.CallEvent) {
				if e.Phase == "call" && e.Method.ID == "std.time.v1::Clock.Sample" {
					observed.Add(1)
				}
			}}
			if tc.local {
				config.Providers = []host.Provider{{Capability: "clock", RPC: provider(2)}}
			}
			bridge, err := host.New(config)
			if err != nil {
				t.Fatal(err)
			}
			defer bridge.Close()
			if (len(bridge.HostCapabilities()) > 0) != tc.local {
				t.Fatalf("local capabilities %v", bridge.HostCapabilities())
			}
			mux, err := ffi.NewMux(ffi.MuxRoute{Route: rpc.FFIRoute, Bridge: bridge})
			if err != nil {
				t.Fatal(err)
			}
			options := runtime.InstanceOptions{FFI: mux}
			if tc.injected {
				options.Clock = runtime.NewManualClock(time.Unix(6*day, 0))
			}
			p := program
			if tc.pure {
				p = pure
			}
			for range 2 {
				instance, err := p.Instantiate(t.Context(), options)
				if err != nil {
					t.Fatal(err)
				}
				defer instance.Close()
				for range 2 {
					result, err := instance.Call(t.Context(), "read")
					if err != nil {
						t.Fatal(err)
					}
					requireIntegrationInt(t, result.Values[0], tc.want)
				}
			}
			if fallback.binds.Load() != tc.binds || calls.Load() != tc.calls || observed.Load() != tc.calls {
				t.Fatalf("binds=%d samples=%d observed=%d", fallback.binds.Load(), calls.Load(), observed.Load())
			}
		})
	}
}

func TestClockSetupFailuresAndRecovery(t *testing.T) {
	program := clockProgram(t, "../testdata/runtime/source/instance_clock")
	incompatible := clock.ClockContract()
	incompatible.Methods[0].ContractHash = strings.Repeat("0", 64)
	for _, test := range []struct {
		contract rpc.Contract
		want     rpc.Code
		binds    int32
	}{
		{clock.ClockContract(), rpc.CodePermissionDenied, 1},
		{incompatible, rpc.CodeFailedPrecondition, 0},
	} {
		fallback := &clockBinder{}
		bridge, err := host.New(host.Options{FallbackContracts: []rpc.Contract{test.contract}, Fallback: fallback})
		if err != nil {
			t.Fatal(err)
		}
		instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{FFI: bridge})
		if instance != nil {
			_ = instance.Close()
		}
		if closeErr := bridge.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if code, _ := rpc.CodeOf(err); code != test.want || fallback.binds.Load() != test.binds {
			t.Fatalf("bind rejection: %v, binds=%d, want %s and %d binds", err, fallback.binds.Load(), test.want, test.binds)
		}
	}

	t.Run("invalid options before sampling", func(t *testing.T) {
		fallback := &clockBinder{}
		bridge, err := host.New(host.Options{Fallback: fallback, FallbackContracts: []rpc.Contract{clock.ClockContract()}})
		if err != nil {
			t.Fatal(err)
		}
		defer bridge.Close()
		_, err = program.Instantiate(t.Context(), runtime.InstanceOptions{FFI: bridge, Parallelism: -1})
		if err == nil || !strings.Contains(err.Error(), "parallelism") || fallback.binds.Load() != 0 {
			t.Fatalf("invalid options: err=%v binds=%d", err, fallback.binds.Load())
		}
	})

	const (
		success int32 = iota
		negativeNanos
		overflowNanos
		unsupportedCall
		lateSuccess
		deadline
		overBudget
	)
	var mode atomic.Int32
	entered := make(chan struct{}, 1)
	provider, err := clock.NewClockProvider(clockHandler(func(ctx context.Context) (int64, int32, error) {
		switch mode.Load() {
		case negativeNanos:
			return 0, -1, nil
		case overflowNanos:
			return 0, 1_000_000_000, nil
		case unsupportedCall:
			return 0, 0, rpc.StatusError{Code: rpc.CodeUnimplemented}
		case lateSuccess:
			entered <- struct{}{}
			<-ctx.Done()
			// A successful reply after cancellation must never seed the next instance.
			return 100 * 86400, 0, nil
		case deadline:
			<-ctx.Done()
			return 0, 0, ctx.Err()
		}
		return 86400, 0, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	routes := router.NewDefault()
	defer routes.ForceShutdown(context.Background())
	registration, err := routes.Register(provider, router.RegistrationOptions{MaxLeases: 1})
	if err != nil {
		t.Fatal(err)
	}
	budget, err := rpc.NewBudget(1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := host.New(host.Options{FallbackContracts: []rpc.Contract{clock.ClockContract()}, Fallback: routes, Budget: budget, MaxSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	// Deterministic fault injection against one host, one session slot and one lease.
	for _, fault := range []int32{
		lateSuccess, negativeNanos, success, unsupportedCall, deadline,
		success, overflowNanos, overBudget, lateSuccess, success,
	} {
		mode.Store(fault)
		options := runtime.InstanceOptions{FFI: bridge}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		if fault == lateSuccess {
			go func() {
				select {
				case <-entered:
					cancel()
				case <-ctx.Done():
				}
			}()
		} else if fault == deadline {
			options.Limits.MaxScopeDuration = 20 * time.Millisecond
		} else if fault == overBudget {
			options.Limits.MaxBoundaryBytes = 8
		}
		instance, err := program.Instantiate(ctx, options)
		cancel()
		if fault == success {
			if err != nil {
				t.Fatal(err)
			}
			result, err := instance.Call(t.Context(), "read")
			if err != nil {
				t.Fatal(err)
			}
			requireIntegrationInt(t, result.Values[0], 43)
			if err = instance.Close(); err != nil {
				t.Fatal(err)
			}
		} else if instance != nil || err == nil || fault == lateSuccess && !errors.Is(err, context.Canceled) || fault == deadline && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("fault %d: instance=%v error=%v", fault, instance != nil, err)
		}
		if bytes, calls := budget.Usage(); bytes != 0 || calls != 0 {
			t.Fatalf("fault %d retained budget %d/%d", fault, bytes, calls)
		}
		if status := registration.Status(); status.PendingBinds != 0 || status.ActiveLeases != 0 {
			t.Fatalf("fault %d: %+v", fault, status)
		}
	}
}
