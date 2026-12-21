package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/d7z-team/mini-go/runtime/bytecode"
	"github.com/d7z-team/mini-go/tooling/fileoutput"
	"github.com/d7z-team/mini-go/tooling/fixtures"
	"github.com/d7z-team/mini-go/tooling/runtimecheck"
)

func runRuntimeManifest(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("runtime-manifest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "testdata/runtime", "shared runtime fixture directory")
	image := flags.String("check-image", "", "verify an image against the recorded digest and toolchain")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("runtime-manifest accepts no positional arguments")
	}
	corpus := os.DirFS(*root)
	if *image != "" {
		data, err := fs.ReadFile(corpus, "manifest.json")
		if err != nil {
			return err
		}
		var manifest fixtures.Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			return err
		}
		entry, found := manifest.Files[*image]
		if !found || entry.Kind != "image-and-observation" || entry.CompilerID != bytecode.CompilerIdentity {
			return fmt.Errorf("runtime image %q is not recorded for this toolchain; run make generate", *image)
		}
		return manifest.ValidateFile(corpus, *image)
	}
	data, err := runtimecheck.GenerateManifest(corpus, os.DirFS(filepath.Join(*root, "../syntax/oracle/vm")))
	if err != nil {
		return err
	}
	return writeGeneratedFile(filepath.Join(*root, "manifest.json"), data)
}

func runRuntimeStateVectors(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("runtime-state-vectors", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("out", "", "generated owner state observations")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *output == "" || flags.NArg() == 0 {
		return errors.New("runtime-state-vectors requires -out and artifact files")
	}
	inputs := make(map[string][]byte)
	for _, path := range flags.Args() {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if _, found := inputs[name]; found {
			return fmt.Errorf("duplicate state case %q", name)
		}
		inputs[name] = data
	}
	data, err := runtimecheck.GenerateStateVectors(context.Background(), inputs)
	if err != nil {
		return err
	}
	return writeGeneratedFile(*output, data)
}

func runRuntimeContract(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("runtime-contract", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("out", "", "generated Rust contract declarations")
	typeScriptOutput := flags.String("typescript-out", "", "generated TypeScript contract declarations")
	vectors := flags.String("vectors", "", "canonical wire verification inputs")
	root := flags.String("root", ".", "repository root")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *output == "" {
		return errors.New("runtime-contract requires -out")
	}
	sources := os.DirFS(*root)
	rust, err := runtimecheck.GenerateRustContract(sources)
	if err != nil {
		return err
	}
	files := []fileoutput.File{{Path: *output, Data: rust}}
	if *typeScriptOutput != "" {
		ts, err := runtimecheck.GenerateTypeScriptContract(sources)
		if err != nil {
			return err
		}
		files = append(files, fileoutput.File{Path: *typeScriptOutput, Data: ts})
	}
	if *vectors != "" {
		wire, err := runtimecheck.GenerateWireVectors()
		if err != nil {
			return err
		}
		files = append(files, fileoutput.File{Path: *vectors, Data: wire})
	}
	return fileoutput.WriteBatch(0o644, files...)
}

func runRuntimeVectorGeneration(command string, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("out", "", "generated gzip runtime observations")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *output == "" {
		return fmt.Errorf("%s requires -out", command)
	}
	var data []byte
	var err error
	switch command {
	case "runtime-vectors":
		data, err = runtimecheck.GenerateExecutionVectors(os.DirFS("testdata/runtime/source"), os.DirFS("testdata/syntax/oracle/vm"))
	case "runtime-stdlib-vectors":
		data, err = runtimecheck.GenerateStdlibVectors()
	default:
		return fmt.Errorf("unknown runtime vector command %q", command)
	}
	if err != nil {
		return err
	}
	return writeGeneratedGzip(*output, data)
}
