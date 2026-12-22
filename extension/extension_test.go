package extension_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/extension"
	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib/host"
)

func TestIndependentFactories(t *testing.T) {
	sourceErr := errors.New("source unavailable")
	providerErr := errors.New("provider unavailable")
	var loads, opens int
	extensions := extension.Set{{
		Library: func() (minigo.Library, error) {
			loads++
			return minigo.Library{}, sourceErr
		},
		NewProvider: func() (host.Provider, error) {
			opens++
			return host.Provider{}, providerErr
		},
	}}
	if _, err := extensions.Libraries(); !errors.Is(err, sourceErr) {
		t.Fatalf("load libraries: %v", err)
	}
	if _, err := extensions.NewHost(host.DefaultOptions{}); !errors.Is(err, providerErr) {
		t.Fatalf("open providers: %v", err)
	}
	if loads != 1 || opens != 1 {
		t.Fatalf("source loads = %d, provider opens = %d", loads, opens)
	}
}

func FuzzProviderCleanup(f *testing.F) {
	for _, stage := range []uint8{0, 2, 4, 5, 6} {
		f.Add(uint8(4), stage, uint8(2))
	}
	f.Fuzz(func(t *testing.T, size, stage, closeFault uint8) {
		count := int(size % 9)
		// Fail at a factory, default service setup, RPC setup, or only at close.
		stop := int(stage) % (count + 3)
		last := min(count, stop)
		failClose := int(closeFault) % (last + 1)
		openErr, closeErr := errors.New("open failed"), errors.New("close failed")
		var closed []int
		provider := func(id int) host.Provider {
			service := "example.v1::Service" + strconv.Itoa(id)
			p, err := rpc.NewProvider(rpc.MethodBinding{
				Method: rpc.Method{ID: service + ".Read", Service: service, Name: "Read", ContractHash: strings.Repeat("a", 64)},
				Invoke: func(context.Context, []rpc.Value) ([]rpc.Value, error) { return nil, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			return host.Provider{Capability: service, RPC: p, Close: func() error {
				closed = append(closed, id)
				if id == failClose {
					return closeErr
				}
				return nil
			}}
		}
		input := []host.Provider{provider(0), {Capability: "reserved"}}
		options := host.DefaultOptions{Providers: input[:1]}
		extensions := make(extension.Set, count)
		for i := range extensions {
			extensions[i].NewProvider = func() (host.Provider, error) {
				if i == stop {
					return host.Provider{}, openErr
				}
				return provider(i + 1), nil
			}
		}
		switch stop {
		case count:
			options.Capabilities = []string{"unknown"}
		case count + 1:
			options.MaxSessions = -1
		}
		h, err := extensions.NewHost(options)
		if stop == count+2 {
			if err != nil {
				t.Fatal(err)
			}
			err = h.Close()
			_ = h.Close()
		} else if h != nil || err == nil || (stop < count && !errors.Is(err, openErr)) {
			t.Fatalf("failure at %d: host=%v err=%v", stop, h, err)
		}
		if input[1].Capability != "reserved" {
			t.Fatal("host assembly overwrote caller's provider storage")
		}
		var want []int
		for id := last; id >= 0; id-- {
			want = append(want, id)
		}
		if !errors.Is(err, closeErr) || !slices.Equal(closed, want) {
			t.Fatalf("cleanup = %v, %v, want %v with close error", closed, err, want)
		}
	})
}
