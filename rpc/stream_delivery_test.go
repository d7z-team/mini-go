package rpc_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"testing"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/rpc/router"
	"github.com/d7z-team/mini-go/stdlib/host/console"
	oshost "github.com/d7z-team/mini-go/stdlib/host/os"
)

func TestStreamDeliveryThroughMountedEndpoints(t *testing.T) {
	for _, limit := range []int{4096, 16384, 8 << 20} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			ctx := t.Context()
			data := bytes.Repeat([]byte{0xff, 0, 1, 7, 9}, 70000)
			files := map[string][]byte{"file": data}
			for i := range 320 {
				files[fmt.Sprintf("dir/%04d", i)] = nil
			}
			backend, err := oshost.NewMemoryFilesystem(files)
			if err != nil {
				t.Fatal(err)
			}
			fs, err := oshost.NewFilesystemProvider(backend)
			if err != nil {
				t.Fatal(err)
			}
			input := bytes.NewReader(data)
			streams, err := console.NewFmtConsoleProvider(&console.Streams{Stdin: input})
			if err != nil {
				t.Fatal(err)
			}
			limits := rpc.Limits{MaxMessageBytes: limit, MaxFrameBytes: 1024, MaxInFlightBytes: 2 * limit}
			local, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{Limits: limits}, fs, streams)
			if err != nil {
				t.Fatal(err)
			}
			budget, err := rpc.NewBudget(32<<20, 8)
			if err != nil {
				t.Fatal(err)
			}
			// The endpoint, not the backend, is the tightest hop.
			upstream, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, fs, streams)
			if err != nil {
				t.Fatal(err)
			}
			peer, server := rpc.OpenTestEndpointPair(t, nil, upstream, rpc.EndpointOptions{Limits: limits, Budget: budget})
			proxy := router.NewDefault()
			t.Cleanup(func() { _ = proxy.Shutdown(context.Background()) })
			for _, provider := range []rpc.Provider{fs, streams} {
				if _, err := proxy.Mount(peer, provider.RPCContract(), router.RegistrationOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			mounted, _ := rpc.OpenTestEndpointPair(t, nil, proxy, rpc.EndpointOptions{Limits: rpc.Limits{MaxValueElements: 256}})
			for _, binder := range []rpc.Binder{local, peer, mounted} {
				client, err := oshost.BindOsFilesystemClient(ctx, binder, rpc.BindOptions{})
				if err != nil {
					t.Fatal(err)
				}
				file, fault, err := client.Open(ctx, "file", 0, 0)
				if err != nil || fault.Code != "" {
					t.Fatal(fault, err)
				}
				for _, size := range []int64{0, 127, 128, 16383, 16384, 1 << 30} {
					if _, _, err := file.Seek(ctx, 0, io.SeekStart); err != nil {
						t.Fatal(err)
					}
					part, fault, err := file.Read(ctx, size)
					if err != nil || fault.Code != "" || int64(len(part)) > size || len(part) > 256<<10 || size > 0 && len(part) == 0 || !bytes.Equal(part, data[:len(part)]) {
						t.Fatalf("%T read(%d): %d %v %v", binder, size, len(part), fault, err)
					}
					pos, _, err := file.Seek(ctx, 0, io.SeekCurrent)
					if err != nil || int64(len(part)) != pos {
						t.Fatalf("delivered %d bytes but cursor is %d: %v", len(part), pos, err)
					}
				}
				if err := file.Close(ctx); err != nil {
					t.Fatal(err)
				}
				dir, fault, err := client.Open(ctx, "dir", 0, 0)
				if err != nil || fault.Code != "" {
					t.Fatal(fault, err)
				}
				seen := 0
				for {
					page, fault, err := dir.ReadDir(ctx, 512)
					if err != nil {
						t.Fatal(err)
					}
					if fault.Code == "eof" {
						break
					}
					if len(page) == 0 || fault.Code != "" {
						t.Fatalf("empty page %v", fault)
					}
					for _, item := range page {
						if want := fmt.Sprintf("%04d", seen); item.Name != want {
							t.Fatalf("entry %q want %q", item.Name, want)
						}
						seen++
					}
				}
				if seen != 320 {
					t.Fatalf("received %d entries", seen)
				}
				if err := dir.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if err := client.Close(); err != nil {
					t.Fatal(err)
				}
				input.Reset(data)
				con, err := console.BindFmtConsoleClient(ctx, binder, rpc.BindOptions{})
				if err != nil {
					t.Fatal(err)
				}
				delivered, streamFault, err := con.Read(ctx, 1<<30)
				if err != nil || streamFault.Code != "" || len(delivered) == 0 || len(delivered) != len(data)-input.Len() {
					t.Fatalf("%T console read %d consumed %d: %v %v", binder, len(delivered), len(data)-input.Len(), streamFault, err)
				}
				if err := con.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := proxy.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := peer.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := server.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if n, active := budget.Usage(); n != 0 || active != 0 {
				t.Fatalf("stream cleanup retained %d bytes, %d calls", n, active)
			}
		})
	}
}

func TestStreamRejectsInsufficientRoomBeforeReading(t *testing.T) {
	input := bytes.NewReader([]byte("next"))
	provider, err := console.NewFmtConsoleProvider(&console.Streams{Stdin: input})
	if err != nil {
		t.Fatal(err)
	}
	local, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{Limits: rpc.Limits{MaxMessageBytes: 16}}, provider)
	if err != nil {
		t.Fatal(err)
	}
	client, err := console.BindFmtConsoleClient(t.Context(), local, rpc.BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _, err = client.Read(t.Context(), 5)
	if code, _ := rpc.CodeOf(err); code != rpc.CodeResourceExhausted || input.Len() != 4 {
		t.Fatalf("read left %d bytes, err = %v", input.Len(), err)
	}
}
