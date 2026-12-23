package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/d7z-team/mini-go/tooling/fileoutput"
	sourceformat "github.com/d7z-team/mini-go/tooling/format"
	"github.com/d7z-team/mini-go/tooling/mrpc"
	gogen "github.com/d7z-team/mini-go/tooling/mrpc/gen/go"
	mgogen "github.com/d7z-team/mini-go/tooling/mrpc/gen/mgo"
	rustgen "github.com/d7z-team/mini-go/tooling/mrpc/gen/rust"
	typescriptgen "github.com/d7z-team/mini-go/tooling/mrpc/gen/typescript"
)

func runRPC(environment commandEnvironment, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "diff" {
		return runRPCDiff(environment, args[1:], stdout)
	}
	if len(args) == 0 || args[0] != "generate" {
		return errors.New("usage: mini-go [-C directory] rpc generate [flags] file.mrpc [...]\n       mini-go [-C directory] rpc diff OLD NEW")
	}
	flags := flag.NewFlagSet("mini-go rpc generate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	siblings := flags.Bool("siblings", false, "include files in the same directory and namespace as the given contract")
	mgoOutput := flags.String("mgo-out", "", "generated Mini-Go source")
	goOutput := flags.String("go-out", "", "generated Go source")
	rustOutput := flags.String("rust-out", "", "generated Rust module source")
	rustModule := flags.String("rust-module", "", "Rust module path; defaults to rust_module option")
	rustRuntime := flags.String("rust-runtime", "", "Rust runtime crate path; defaults to rust_runtime option")
	rustPrefix := flags.String("rust-prefix", "", "prefix for generated Rust declarations")
	typescriptOutput := flags.String("ts-out", "", "generated TypeScript ESM source")
	typescriptRuntime := flags.String("ts-runtime", "", "TypeScript RPC SDK module; defaults to ts_runtime option")
	typescriptPrefix := flags.String("ts-prefix", "", "prefix for generated TypeScript declarations")
	mgoPackage := flags.String("mgo-package", "", "Mini-Go output package; defaults to mgo_package option")
	goPackage := flags.String("go-package", "", "Go output package; defaults to go_package option")
	goPrefix := flags.String("go-prefix", "", "prefix for generated Go declarations")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() == 0 || (strings.TrimSpace(*mgoOutput) == "" && strings.TrimSpace(*goOutput) == "" &&
		strings.TrimSpace(*rustOutput) == "" && strings.TrimSpace(*typescriptOutput) == "") {
		return errors.New("rpc generate requires contract files and at least one output")
	}
	if *siblings && flags.NArg() != 1 {
		return errors.New("rpc generate -siblings requires one contract file")
	}
	catalog, err := loadRPCCatalog(environment, flags.Args(), "", *siblings)
	if err != nil {
		return err
	}
	var outputs []fileoutput.File
	if output := strings.TrimSpace(*mgoOutput); output != "" {
		generated, err := mgogen.Generate(catalog, mgogen.Options{Package: *mgoPackage})
		if err != nil {
			return err
		}
		formatted := sourceformat.Source(catalog.Namespace, output, string(generated))
		if len(formatted.Diagnostics) != 0 {
			return fmt.Errorf("format generated Mini-Go MRPC: %s", formatted.Diagnostics[0].Message)
		}
		generated = []byte(formatted.Text)
		outputs = append(outputs, fileoutput.File{Path: environment.path(output), Data: generated})
	}
	if output := strings.TrimSpace(*goOutput); output != "" {
		generated, err := gogen.Generate(catalog, gogen.Options{Package: *goPackage, Prefix: *goPrefix})
		if err != nil {
			return err
		}
		outputs = append(outputs, fileoutput.File{Path: environment.path(output), Data: generated})
	}
	if output := strings.TrimSpace(*rustOutput); output != "" {
		generated, err := rustgen.Generate(catalog, rustgen.Options{Module: *rustModule, Runtime: *rustRuntime, Prefix: *rustPrefix})
		if err != nil {
			return err
		}
		command := exec.Command("rustfmt", "--edition", "2024", "--emit", "stdout", "--config", "skip_children=true")
		command.Stdin = bytes.NewReader(generated)
		var diagnostic bytes.Buffer
		command.Stderr = &diagnostic
		formatted, err := command.Output()
		if err != nil {
			return fmt.Errorf("format generated Rust MRPC: %w: %s", err, diagnostic.String())
		}
		outputs = append(outputs, fileoutput.File{Path: environment.path(output), Data: formatted})
	}
	if output := strings.TrimSpace(*typescriptOutput); output != "" {
		generated, err := typescriptgen.Generate(catalog, typescriptgen.Options{Runtime: *typescriptRuntime, Prefix: *typescriptPrefix})
		if err != nil {
			return err
		}
		outputs = append(outputs, fileoutput.File{Path: environment.path(output), Data: generated})
	}
	return fileoutput.WriteBatch(0o644, outputs...)
}

func loadRPCCatalog(environment commandEnvironment, names []string, root string, siblings bool) (mrpc.Catalog, error) {
	read := func(name string) (mrpc.Source, error) {
		data, err := os.ReadFile(environment.path(filepath.FromSlash(name)))
		return mrpc.Source{Path: filepath.ToSlash(filepath.Clean(name)), Text: string(data)}, err
	}
	sources := make([]mrpc.Source, 0, len(names))
	for _, name := range names {
		src, err := read(name)
		if err != nil {
			return mrpc.Catalog{}, err
		}
		sources = append(sources, src)
	}
	if siblings {
		entries, err := os.ReadDir(filepath.Dir(environment.path(names[0])))
		if err != nil {
			return mrpc.Catalog{}, err
		}
		sources, err = mrpc.NamespaceSources(sources[0], entries, nil, read)
		if err != nil {
			return mrpc.Catalog{}, err
		}
	}
	catalog, diagnostics, err := mrpc.LoadCatalog(sources, func(path string) (mrpc.Source, error) {
		name := filepath.FromSlash(path)
		data, readErr := os.ReadFile(environment.path(filepath.Join(root, name)))
		if root != "" && os.IsNotExist(readErr) {
			data, readErr = os.ReadFile(environment.path(name))
		}
		return mrpc.Source{Path: path, Text: string(data)}, readErr
	})
	if err != nil {
		return mrpc.Catalog{}, err
	}
	if mrpc.HasErrors(diagnostics) {
		return mrpc.Catalog{}, fmt.Errorf("validate MRPC: %s", diagnostics[0].Message)
	}
	return catalog, nil
}

func runRPCDiff(environment commandEnvironment, args []string, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: mini-go rpc diff OLD NEW (file, comma-separated files or directory)")
	}
	var catalogs [2]mrpc.Catalog
	for i, arg := range args {
		names := strings.Split(arg, ",")
		if len(names) == 1 {
			info, err := os.Stat(environment.path(arg))
			if err != nil {
				return err
			}
			if info.IsDir() {
				entries, err := os.ReadDir(environment.path(arg))
				if err != nil {
					return err
				}
				names = nil
				for _, entry := range entries {
					if !entry.IsDir() && filepath.Ext(entry.Name()) == ".mrpc" {
						names = append(names, filepath.Join(arg, entry.Name()))
					}
				}
			}
		}
		if len(names) == 0 {
			return fmt.Errorf("no MRPC files in %q", arg)
		}
		catalog, err := loadRPCCatalog(environment, names, filepath.Dir(names[0]), false)
		if err != nil {
			return err
		}
		catalogs[i] = catalog
	}
	_, err := io.WriteString(out, mrpc.Diff(catalogs[0], catalogs[1]))
	return err
}
