package host

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib/host/clock"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
)

func testProvider(t *testing.T, service string) rpc.Provider {
	t.Helper()
	provider, err := rpc.NewProvider(rpc.MethodBinding{
		Method: rpc.Method{ID: service + ".Call", Service: service, Name: "Call", ContractHash: strings.Repeat("a", 64)},
		Invoke: func(context.Context, []rpc.Value) ([]rpc.Value, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestDefaultHostRollsBackInvalidFallback(t *testing.T) {
	fallback, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		options DefaultOptions
		want    string
	}{
		{DefaultOptions{FallbackContracts: []rpc.Contract{clock.Contract()}, Capabilities: []string{"console"}}, "require a fallback"},
		{DefaultOptions{Fallback: fallback, FallbackContracts: []rpc.Contract{{}}}, "fallback contract"},
	} {
		var closed int
		input := []Provider{{
			Capability: "custom", RPC: testProvider(t, "test::Custom"),
			Close: func() error { closed++; return nil },
		}, {Capability: "reserved"}}
		test.options.Providers = input[:1]
		h, err := NewDefault(test.options)
		if h != nil {
			_ = h.Close()
		}
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("host options %+v: got %v, want %q", test.options, err, test.want)
		}
		if closed != 1 {
			t.Errorf("provider closed %d times after %v", closed, err)
		}
		if input[1].Capability != "reserved" {
			t.Fatal("default service overwrote caller's provider storage")
		}
	}
}

func TestFallbackMethodScope(t *testing.T) {
	clockMethod := clock.ClockContract().Methods[0]
	processMethod := exechost.ProcessContract().Methods[0]
	ordinary := testProvider(t, "example::Service")
	other := ordinary.RPCContract().Methods[0]
	timeProvider, err := clock.NewClockProvider(clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	fallback, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, ordinary, timeProvider)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name                 string
		available, requested []rpc.Method
		want                 rpc.Code
	}{
		{"ordinary", nil, []rpc.Method{other}, ""},
		{"multiple contracts", []rpc.Method{clockMethod, other}, []rpc.Method{other, clockMethod}, ""},
		{"unscoped time", nil, []rpc.Method{clockMethod}, rpc.CodeUnimplemented},
		{"unscoped by ID", nil, []rpc.Method{{ID: clockMethod.ID}}, rpc.CodeUnimplemented},
		{"unscoped by service", nil, []rpc.Method{{Service: processMethod.Service}}, rpc.CodeUnimplemented},
		{"empty scope", []rpc.Method{}, []rpc.Method{other}, rpc.CodeUnimplemented},
		{"process only", []rpc.Method{processMethod}, []rpc.Method{clockMethod}, rpc.CodeUnimplemented},
		{"partial contract", []rpc.Method{clockMethod}, []rpc.Method{clockMethod, other}, rpc.CodeUnimplemented},
	} {
		t.Run(test.name, func(t *testing.T) {
			binder := fallbackBinder{Binder: fallback, methods: test.available}
			request := rpc.BindRequest{Contract: rpc.Contract{Protocol: rpc.ContractProtocol, Methods: test.requested}}
			routes, err := binder.Bind(t.Context(), request)
			if routes != nil {
				if closeErr := routes.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			if code, _ := rpc.CodeOf(err); code != test.want {
				t.Fatalf("binding: %v, want %s", err, test.want)
			}
		})
	}
}

func TestHostShutdownWaitsForBackendCleanup(t *testing.T) {
	provider := testProvider(t, "example::Service")
	started, release := make(chan struct{}), make(chan struct{})
	wantErr := errors.New("backend cleanup failed")
	host, err := New(Options{Providers: []Provider{{Capability: "test", RPC: provider, Close: func() error { close(started); <-release; return wantErr }}}})
	if err != nil {
		t.Fatal(err)
	}
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		unblock()
		_ = host.Close()
	})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := host.Shutdown(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-started
	if _, err := host.Open(context.Background()); err == nil {
		t.Fatal("opened host during cleanup")
	}
	if err := host.Shutdown(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("second wait = %v", err)
	}
	unblock()
	for range 2 {
		if err := host.Close(); !errors.Is(err, wantErr) {
			t.Fatalf("close = %v", err)
		}
	}
}

func TestHostOwnsCapabilityCleanupInReverseOrder(t *testing.T) {
	var closed []string
	providers := []Provider{
		{Capability: "first", RPC: testProvider(t, "test.host.v1::First"), Close: func() error { closed = append(closed, "first"); return nil }},
		{Capability: "second", RPC: testProvider(t, "test.host.v1::Second"), Close: func() error { closed = append(closed, "second"); return nil }},
	}
	host, err := New(Options{Required: []string{"first"}, Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	clear(providers)
	if got := host.HostCapabilities(); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("installed capabilities = %v", got)
	}
	session, err := host.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"second", "first"}; !slices.Equal(closed, want) {
		t.Fatalf("cleanup order = %v, want %v", closed, want)
	}
}

func TestHostConstructionRollsBackTransferredProviders(t *testing.T) {
	provider := testProvider(t, "test.host.v1::Service")
	for _, test := range []struct {
		name          string
		required      []string
		first, second string
		missingRPC    bool
		want          string
	}{
		{"empty_requirement", []string{""}, "first", "second", false, "non-empty capability"},
		{"duplicate_requirement", []string{"first", "first"}, "first", "second", false, "required more than once"},
		{"missing_provider", []string{"first", "db", "mail"}, "first", "second", false, `"db" has no provider`},
		{"empty_capability", nil, "", "second", false, "provider is incomplete"},
		{"unusable_capability", nil, "first ", "second", false, "invalid host capability"},
		{"missing_rpc", nil, "first", "second", true, "provider is incomplete"},
		{"duplicate_capability", nil, "first", "first", false, "multiple providers"},
		{"duplicate_rpc", nil, "first", "second", false, "multiple providers"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var closed []string
			options := Options{
				Required: test.required,
				Providers: []Provider{
					{Capability: test.first, RPC: provider, Close: func() error { closed = append(closed, "first"); return nil }},
					{Capability: test.second, RPC: provider, Close: func() error { closed = append(closed, "second"); return nil }},
				},
			}
			if test.missingRPC {
				options.Providers[1].RPC = nil
			}
			host, err := New(options)
			if host != nil {
				_ = host.Close()
				t.Fatal("construction returned a host for invalid providers")
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("New = %v, want %q", err, test.want)
			}
			if !slices.Equal(closed, []string{"second", "first"}) {
				t.Fatalf("rollback order = %v", closed)
			}
		})
	}
}
