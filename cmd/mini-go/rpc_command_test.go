package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	sourceformat "github.com/d7z-team/mini-go/tooling/format"
)

func TestRPCGenerateDeterministicallyOverwritesBinding(t *testing.T) {
	directory := t.TempDir()
	writeCommandFile(t, directory, "service.mrpc", `syntax = "mrpc/v1"; namespace example.host.v1;
option go_package = "example/host;hostbindings";
service Clock { Now() returns (value int64 = 1); }`)
	outputPath := filepath.Join(directory, "bindings.go")
	mgoOutputPath := filepath.Join(directory, "bindings.mgo")
	args := []string{"generate", "-go-out", outputPath, "-mgo-out", mgoOutputPath, "-mgo-package", "host", "service.mrpc"}
	environment := testCommandEnvironment(t, directory)
	if err := runRPC(environment, args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	generated, err := os.ReadFile(outputPath)
	if err != nil || !bytes.Contains(generated, []byte("package hostbindings")) || !bytes.Contains(generated, []byte("NewClockProvider")) || !bytes.Contains(generated, []byte("BindClockClient")) {
		t.Fatalf("generated binding = %q, %v", generated, err)
	}
	generatedMGO, err := os.ReadFile(mgoOutputPath)
	if err != nil {
		t.Fatal(err)
	}
	formatted := sourceformat.Source("example.host.v1", mgoOutputPath, string(generatedMGO))
	if len(formatted.Diagnostics) != 0 || formatted.Text != string(generatedMGO) {
		t.Fatalf("generated MiniGo binding is not canonical: diagnostics=%v", formatted.Diagnostics)
	}
	if err := os.WriteFile(outputPath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runRPC(environment, args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	regenerated, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(regenerated, generated) {
		t.Fatal("regenerated binding differs")
	}
}

func TestRPCGenerateNamespaceSiblings(t *testing.T) {
	dir := t.TempDir()
	const header = `syntax = "mrpc/v1"; namespace shop.v1; option mgo_package = "shop"; `
	writeCommandFile(t, dir, "api/item.mrpc", header+`message Item { id int64 = 1; }`)
	writeCommandFile(t, dir, "api/cart.mrpc", header+`message Cart { value Item = 1; }`)
	writeCommandFile(t, dir, "api/unrelated.mrpc", `syntax = "mrpc/v1"; namespace other.v1; message Item {}`)
	env := testCommandEnvironment(t, dir)
	generate := func(inputs ...string) []byte {
		t.Helper()
		if err := runRPC(env, append([]string{"generate", "-mgo-out", "shop.mgo"}, inputs...), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "shop.mgo"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	want := generate("api/cart.mrpc", "api/item.mrpc")
	for _, file := range []string{"./api/cart.mrpc", "api/item.mrpc"} {
		if !bytes.Equal(generate("-siblings", file), want) {
			t.Fatalf("generation from %s differs from explicit roots", file)
		}
	}
}

func TestRPCGenerateRustFailurePreservesAllOutputs(t *testing.T) {
	if _, err := exec.LookPath("rustfmt"); err != nil {
		t.Skip("Rust formatting tool is not installed")
	}
	directory := t.TempDir()
	schema := `syntax = "mrpc/v1"; namespace example.tx.v1; option go_package = "example/tx;tx"; option rust_module = "crate::tx"; service Tx { Apply() returns (); }`
	writeCommandFile(t, directory, "service.mrpc", schema)
	goOutput, rustOutput := filepath.Join(directory, "binding.go"), filepath.Join(directory, "binding.rs")
	for _, path := range []string{goOutput, rustOutput} {
		if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"generate", "-go-out", goOutput, "-rust-out", rustOutput, "-rust-module", "crate::mod", "service.mrpc"}
	if err := runRPC(testCommandEnvironment(t, directory), args, io.Discard, io.Discard); err == nil {
		t.Fatal("invalid Rust module accepted")
	}
	for _, path := range []string{goOutput, rustOutput} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "original" {
			t.Fatalf("partial output %s: %q, %v", path, data, err)
		}
	}
	args[6] = "crate::tx"
	if err := runRPC(testCommandEnvironment(t, directory), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(rustOutput)
	if err != nil || !bytes.Contains(data, []byte("pub trait TxHandler")) {
		t.Fatalf("Rust output: %q, %v", data, err)
	}
	// Formatting failure occurs before committing even an otherwise valid Go target.
	t.Setenv("PATH", t.TempDir())
	if err := runRPC(testCommandEnvironment(t, directory), args, io.Discard, io.Discard); err == nil {
		t.Fatal("missing formatter accepted")
	}
	after, err := os.ReadFile(rustOutput)
	if err != nil || !bytes.Equal(after, data) {
		t.Fatalf("formatter failure changed output: %v", err)
	}
}

func TestRPCGenerateResolvesImportedContracts(t *testing.T) {
	directory := t.TempDir()
	files := map[string]string{
		"model.mrpc": `syntax = "mrpc/v1";
namespace example.model.v1;
option go_package = "example/model;model";
message Model { Name string = 1; }
`,
		"service.mrpc": `syntax = "mrpc/v1";
namespace example.service.v1;
option go_package = "example/service;service";
import model "model.mrpc";
service Service { Get(value model.Model = 1) returns (); }
`,
	}
	for name, text := range files {
		writeCommandFile(t, directory, name, text)
	}
	output := filepath.Join(directory, "binding.go")
	if err := runRPC(testCommandEnvironment(t, directory), []string{"generate", "-go-out", output, "service.mrpc"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	generated, err := os.ReadFile(output)
	if err != nil || !bytes.Contains(generated, []byte(`"example/model"`)) || !bytes.Contains(generated, []byte(`"example.model.v1.Model"`)) {
		t.Fatalf("generated imported binding = %q, %v", generated, err)
	}
}

func TestRPCGenerateDoesNotPartiallyCommitOutputs(t *testing.T) {
	directory := t.TempDir()
	contract := `syntax = "mrpc/v1"; namespace example.tx.v1; option go_package = "example/tx;tx"; service Tx { Apply() returns (); }`
	writeCommandFile(t, directory, "service.mrpc", contract)
	output := filepath.Join(directory, "binding.out")
	if err := os.WriteFile(output, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runRPC(testCommandEnvironment(t, directory), []string{
		"generate", "-go-out", output, "-mgo-out", output, "-mgo-package", "tx", "service.mrpc",
	}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("duplicate transaction output was accepted")
	}
	data, readErr := os.ReadFile(output)
	if readErr != nil || string(data) != "original" {
		t.Fatalf("output after failed transaction = %q, %v", data, readErr)
	}
}

func TestRPCGenerateTypeScriptSharesAtomicTransaction(t *testing.T) {
	directory := t.TempDir()
	contract := `syntax = "mrpc/v1"; namespace example.web.v1; option go_package = "example/web;web"; option ts_module = "./binding.js"; message Request { value int64 = 1; } service Web { Echo(request Request = 1) returns (request Request = 1); }`
	writeCommandFile(t, directory, "service.mrpc", contract)
	goOutput := filepath.Join(directory, "binding.go")
	typescriptOutput := filepath.Join(directory, "binding.ts")
	args := []string{"generate", "-go-out", goOutput, "-ts-out", typescriptOutput, "service.mrpc"}
	if err := runRPC(testCommandEnvironment(t, directory), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	generated, err := os.ReadFile(typescriptOutput)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]byte{[]byte("export interface Request"), []byte("createWebProvider"), []byte("class WebClient")} {
		if !bytes.Contains(generated, expected) {
			t.Fatalf("TypeScript output misses %q", expected)
		}
	}
	beforeGo, err := os.ReadFile(goOutput)
	if err != nil {
		t.Fatal(err)
	}
	failed := slices.Insert(args, len(args)-1, "-ts-prefix", "bad-")
	if err := runRPC(testCommandEnvironment(t, directory), failed, io.Discard, io.Discard); err == nil {
		t.Fatal("invalid TypeScript target accepted")
	}
	afterGo, goErr := os.ReadFile(goOutput)
	afterTypeScript, typescriptErr := os.ReadFile(typescriptOutput)
	if goErr != nil || typescriptErr != nil || !bytes.Equal(beforeGo, afterGo) || !bytes.Equal(generated, afterTypeScript) {
		t.Fatalf("failed TypeScript generation partially committed outputs: %v, %v", goErr, typescriptErr)
	}
}

func TestRPCDiffReportsTransitiveIdentities(t *testing.T) {
	dir := t.TempDir()
	for _, version := range []string{"old", "new"} {
		service := `syntax = "mrpc/v1"; namespace api.v1; import model "deps/model.mrpc"; resource Handle { Value() returns (value model.Item = 1); } service API { Open() returns (handle Handle = 1); }`
		model := `syntax = "mrpc/v1"; namespace model.v1; message Item { Value string = 1; }`
		if version == "new" {
			model = `syntax = "mrpc/v1"; namespace model.v1; message Item { Value int64 = 1; }`
		}
		writeCommandFile(t, dir, version+"/service.mrpc", service)
		writeCommandFile(t, dir, version+"/deps/model.mrpc", model)
	}
	var out bytes.Buffer
	if err := runCLI([]string{"-C", dir, "rpc", "diff", "old", "new"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"dependency deps/model.mrpc changed", "resource identity Handle", "~ message Item", "regenerate api.v1", "regenerate model.v1"} {
		if !bytes.Contains(out.Bytes(), []byte(part)) {
			t.Fatalf("missing %q in %s", part, out.String())
		}
	}
}

func TestRPCDiffReportsGeneratorOptions(t *testing.T) {
	dir := t.TempDir()
	const root = `syntax = "mrpc/v1"; namespace api.v1;
import model "deps/model.mrpc";
service Store { Open() returns (file model.File = 1); }`
	const header = `syntax = "mrpc/v1"; namespace model.v1; `
	const resource = `resource File { Read() returns (data []uint8 = 1); }`
	writeCommandFile(t, dir, "old/store.mrpc", root)
	writeCommandFile(t, dir, "new/store.mrpc", root)
	writeCommandFile(t, dir, "old/deps/model.mrpc", header+resource)
	writeCommandFile(t, dir, "new/deps/model.mrpc", header+`option reserve_reply = "File.Read"; `+resource)
	var out bytes.Buffer
	if err := runCLI([]string{"-C", dir, "rpc", "diff", "old/store.mrpc", "new/store.mrpc"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	const want = `namespace model.v1
option reserve_reply changed
contract ID unchanged
regenerate model.v1
namespace api.v1
dependency deps/model.mrpc changed
contract ID unchanged
regenerate api.v1
`
	if out.String() != want {
		t.Fatalf("rpc diff = %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := runCLI([]string{"-C", dir, "rpc", "diff", "new", "new"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if out.String() != "no changes\n" {
		t.Fatalf("rpc diff for identical inputs = %q", out.String())
	}
}
