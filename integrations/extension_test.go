package integrations_test

import (
	"bytes"
	"context"
	"os"
	"slices"
	"testing"

	minigo "github.com/d7z-team/mini-go"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/extension"
	"github.com/d7z-team/mini-go/runtime"
	"github.com/d7z-team/mini-go/stdlib/host"
	service "github.com/d7z-team/mini-go/testdata/rpc/generated/go/service"
	"github.com/d7z-team/mini-go/tooling/rpccheck"
)

type tenantLaboratory struct {
	rpccheck.Laboratory
	id int64
}

func (l *tenantLaboratory) Wait(context.Context) (int64, error) { return l.id, nil }

func tenantExtensions(handler service.LaboratoryHandler) extension.Set {
	return extension.Set{
		{Library: func() (minigo.Library, error) {
			return minigo.NewStandardLibrary("extra", os.DirFS("testdata/extension/std"))
		}},
		{
			Library: func() (minigo.Library, error) {
				lib, err := minigo.NewModuleLibrary("lab", "rpcfixture/generated/mgo", os.DirFS("../testdata/rpc/generated/mgo"))
				if err != nil {
					return minigo.Library{}, err
				}
				return lib.WithRequirements(map[string][]minigo.HostCapability{
					"rpcfixture/generated/mgo/service": {"lab"},
				})
			},
			NewProvider: func() (host.Provider, error) {
				provider, err := service.NewLaboratoryProvider(handler)
				return host.Provider{Capability: "lab", RPC: provider}, err
			},
		},
	}
}

func TestExtensionProgramWithIndependentHosts(t *testing.T) {
	libraries, err := tenantExtensions(nil).Libraries()
	if err != nil {
		t.Fatal(err)
	}
	sources, err := workspace.DiscoverSourceTree(os.DirFS("testdata/extension/app"), ".", "app")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := minigo.New(minigo.Config{Sources: sources, Libraries: libraries})
	if err != nil {
		t.Fatal(err)
	}
	program, result, err := engine.Compile("app")
	if closeErr := engine.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || !result.OK() {
		t.Fatalf("compile: %v, %v", result.Diagnostics, err)
	}
	if got := program.RequiredHostCapabilities(); !slices.Equal(got, []string{"lab"}) {
		t.Fatalf("required capabilities = %v, want [lab]", got)
	}
	for i, want := range []string{"GoGo 1", "GoGo 2"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			extensions := tenantExtensions(&tenantLaboratory{id: int64(i + 1)})
			bridge, err := extensions.NewHost(host.DefaultOptions{Capabilities: []string{"console"}, Stdout: &output})
			if err != nil {
				t.Fatal(err)
			}
			defer bridge.Close()
			instance, err := program.Instantiate(t.Context(), runtime.InstanceOptions{FFI: bridge})
			if err != nil {
				t.Fatal(err)
			}
			defer instance.Close()
			if _, err := instance.CallMain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := output.String(); got != want+"\n" {
				t.Fatalf("host output = %q, want %q", got, want+"\n")
			}
		})
	}
}
