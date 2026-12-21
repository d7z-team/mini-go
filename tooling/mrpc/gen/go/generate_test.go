package gogen

import (
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

func TestGeneratedBindingPreservesDocumentationAndRuntimeDependency(t *testing.T) {
	file, diagnostics := mrpc.Parse(mrpc.Source{Path: "files.mrpc", Text: `syntax = "mrpc/v1";
namespace example.files.v1;
option go_package = "example/files;files";
// Info describes one file.
message Info { name string = 1; size int64 = 2; }
resource File { Read(size int64 = 1) returns (data []uint8 = 1); }
service Files { Open(name string = 1) returns (file File = 1, info Info = 2); }
`})
	if mrpc.HasErrors(diagnostics) {
		t.Fatalf("parse: %#v", diagnostics)
	}
	catalog, err := mrpc.NewCatalog([]mrpc.File{file})
	if err != nil {
		t.Fatal(err)
	}
	generated, err := Generate(catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(generated)
	for _, expected := range []string{
		`minigorpc "github.com/d7z-team/mini-go/rpc"`,
		"// Info describes one file.",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("generated Go misses %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "github.com/d7z-team/mini-go/tooling/") {
		t.Fatalf("generated Go imports tooling package:\n%s", text)
	}
}

func TestGenerateRejectsMutatedCatalogIdentity(t *testing.T) {
	file, diagnostics := mrpc.Parse(mrpc.Source{Path: "service.mrpc", Text: `syntax = "mrpc/v1";
namespace example.service.v1;
option go_package = "example/service;service";
service Service { Ping() returns (); }
`})
	if mrpc.HasErrors(diagnostics) {
		t.Fatal(diagnostics)
	}
	catalog, err := mrpc.NewCatalog([]mrpc.File{file})
	if err != nil {
		t.Fatal(err)
	}
	catalog.ContractID = "mutated"
	if _, err := Generate(catalog, Options{}); err == nil {
		t.Fatal("Generate accepted a catalog with a stale identity")
	}
}
