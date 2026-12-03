package cache

import (
	"testing"

	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func TestCompiledPackageValidatesBindings(t *testing.T) {
	artifact := ir.NewArtifact("sample", "sample")
	code := mustFreezePackage(t, artifact)
	symbols, data := mustPackageSymbols(t, artifact), mustPackageData(t, artifact)
	for _, invalid := range []string{"code", "symbols", "exports"} {
		t.Run(invalid, func(t *testing.T) {
			value, syms, exports := code, symbols, data
			switch invalid {
			case "code":
				value = ir.Package{}
			case "symbols":
				syms.ModulePath = "other"
			case "exports":
				exports.ArtifactHash = "invalid"
			}
			if _, err := NewCompiledPackage(value, syms, exports); err == nil {
				t.Fatal("accepted inconsistent package bindings")
			}
		})
	}
}

func TestCompileStoresRejectInvalidEntryWithoutPublishing(t *testing.T) {
	compiled := mustCompiledPackage(t, ir.NewArtifact("sample", "sample"))
	action := testCacheAction("sample", "sample", nil, nil)
	for _, backend := range []string{"transient", "serialized"} {
		for _, invalid := range []string{"package", "action"} {
			t.Run(backend+"/"+invalid, func(t *testing.T) {
				store := New(NewMemoryBackend())
				if backend == "transient" {
					local := NewTransient(TransientConfig{})
					t.Cleanup(local.Close)
					store = local
				}
				input, entry := action, compiled
				if invalid == "package" {
					entry = CompiledPackage{}
				} else {
					input.ModulePath = "other"
				}
				if _, err := store.StoreCompile(input.Prepare(), entry); err == nil {
					t.Fatal("accepted invalid cache entry")
				}
				if result, err := store.LookupCompileManifest(input.Prepare()); err != nil || result.Hit {
					t.Fatalf("failed write published state: %+v %v", result, err)
				}
			})
		}
	}
}
