package mrpc

import (
	"errors"
	"fmt"
	"testing"
)

func TestLoadCatalogResolvesTransitiveImports(t *testing.T) {
	sources := map[string]string{
		"model.mrpc": `syntax = "mrpc/v2";
namespace example.model.v1;
option mgo_package = "example/model";
message Model { Name string = 1; }
`,
		"middle.mrpc": `syntax = "mrpc/v2";
namespace example.middle.v1;
option mgo_package = "example/middle";
import model "model.mrpc";
message Middle { Value model.Model = 1; }
`,
	}
	root := Source{Path: "root.mrpc", Text: `syntax = "mrpc/v2";
namespace example.root.v1;
option mgo_package = "example/root";
import middle "middle.mrpc";
service Root { Get(value middle.Middle = 1) returns (); }
`}
	catalog, diagnostics, err := LoadCatalog([]Source{root}, func(path string) (Source, error) {
		text, ok := sources[path]
		if !ok {
			return Source{}, errors.New("missing")
		}
		return Source{Path: path, Text: text}, nil
	})
	if err != nil || HasErrors(diagnostics) {
		t.Fatalf("LoadCatalog = %#v, %#v, %v", catalog, diagnostics, err)
	}
	middle := catalog.Dependencies["middle.mrpc"]
	if middle.Namespace != "example.middle.v1" || middle.Dependencies["model.mrpc"].Namespace != "example.model.v1" {
		t.Fatalf("dependencies = %#v", catalog.Dependencies)
	}
}

func TestLoadCatalogScopesImportsPerSource(t *testing.T) {
	roots := []Source{
		{Text: `syntax = "mrpc/v2"; namespace api.v1;
option reserve_reply = "Store.Fetch";
import model "item.mrpc";
service Store { Fetch() returns (item model.Item = 1, info Info = 2); }`},
		{Text: `syntax = "mrpc/v2"; namespace api.v1;
import model "meta.mrpc";
message Info { meta model.Meta = 1; }`},
	}
	dependencies := map[string]string{
		"item.mrpc": `syntax = "mrpc/v2"; namespace items.v1; message Item { data []uint8 = 1; }`,
		"meta.mrpc": `syntax = "mrpc/v2"; namespace meta.v1; message Meta { size int64 = 1; }`,
	}
	_, diagnostics, err := LoadCatalog(roots, func(path string) (Source, error) {
		return Source{Path: path, Text: dependencies[path]}, nil
	})
	if err != nil || HasErrors(diagnostics) {
		t.Fatalf("load in-memory sources: %v %+v", err, diagnostics)
	}
}

func TestLoadCatalogRejectsImportCycle(t *testing.T) {
	root := Source{Path: "root.mrpc", Text: `syntax = "mrpc/v2";
namespace example.root.v1;
import dependency "dependency.mrpc";
service Root { Get(value dependency.Value = 1) returns (); }
`}
	_, _, err := LoadCatalog([]Source{root}, func(path string) (Source, error) {
		return Source{Path: path, Text: `syntax = "mrpc/v2";
namespace example.dependency.v1;
import dependency "dependency.mrpc";
message Value { Name string = 1; }
`}, nil
	})
	if err == nil {
		t.Fatal("import cycle was accepted")
	}
}

func TestReserveReplyRequiresUniqueDataMethods(t *testing.T) {
	const service = `syntax = "mrpc/v2"; namespace sample.v1;
option reserve_reply = "%s";
import model "model.mrpc";
resource File { Read() returns (data []uint8 = 1); }
service Files { Open() returns (file File = 1); Remote() returns (file model.File = 1); }`
	model := Source{Path: "model.mrpc", Text: `syntax = "mrpc/v2"; namespace model.v1; resource File { Size() returns (n int64 = 1); }`}
	for _, target := range []string{"File.Read", "Files.Open", "Files.Remote", "File.Read File.Read", "File.Unknown"} {
		root := Source{Path: "service.mrpc", Text: fmt.Sprintf(service, target)}
		_, diagnostics, err := LoadCatalog([]Source{root}, func(string) (Source, error) { return model, nil })
		if err != nil {
			t.Fatal(err)
		}
		if target == "File.Read" {
			if HasErrors(diagnostics) {
				t.Fatal(diagnostics)
			}
		} else if len(diagnostics) != 1 || diagnostics[0].Code != "mrpc.option.reserve_reply" || diagnostics[0].Primary.Start.Line != 2 {
			t.Fatalf("reserve_reply %q: %+v", target, diagnostics)
		}
	}
}
