package gogen

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

func TestImportedBindingsRoundTripAndReleaseResources(t *testing.T) {
	dependencyFile, diagnostics := mrpc.Parse(mrpc.Source{Path: "model.mrpc", Text: `syntax = "mrpc/v1";
namespace example.model.v1;
option go_package = "example/model;model";
option go_prefix = "API";
enum State { Unknown = 0; Ready = 1; }
// Record contains samples used by math.Log.
message Record { cells [][]bytestring = 1; labels optional[map[string]bytestring] = 2; next optional[optional[bytestring]] = 3; }
resource File { State() returns (state State = 1); }
`})
	if mrpc.HasErrors(diagnostics) {
		t.Fatal(diagnostics)
	}
	dependency, err := mrpc.NewCatalog([]mrpc.File{dependencyFile})
	if err != nil {
		t.Fatal(err)
	}
	rootFile, diagnostics := mrpc.Parse(mrpc.Source{Path: "service.mrpc", Text: `syntax = "mrpc/v1";
namespace example.service.v1;
option go_package = "example/service;service";
import fmt "example/model.mrpc";
service Service {
  Echo(record fmt.Record = 1) returns (record fmt.Record = 1);
  Open(result fmt.State = 1) returns (values fmt.File = 1);
  Use(ctx fmt.File = 1) returns (err fmt.State = 1);
  Fail(file fmt.File = 1) returns (existing fmt.File = 1, fresh fmt.File = 2, state fmt.State = 3);
}
`})
	if mrpc.HasErrors(diagnostics) {
		t.Fatal(diagnostics)
	}
	root, err := mrpc.NewCatalogWithDependencies([]mrpc.File{rootFile}, map[string]mrpc.Catalog{"example/model.mrpc": dependency})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repo, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	mod := "module example\n\ngo 1.26\n\nrequire github.com/d7z-team/mini-go v0.0.0\nreplace github.com/d7z-team/mini-go => " + filepath.ToSlash(repo) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, catalog := range map[string]mrpc.Catalog{"model": dependency, "service": root} {
		generated, err := Generate(catalog, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "binding.go"), generated, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lifecycle, err := os.ReadFile("testdata/service_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "service", "binding_test.go"), lifecycle, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "go", "test", "-race", "-mod=mod", "./...")
	command.Dir = dir
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated packages: %v\n%s", err, output)
	}
}
