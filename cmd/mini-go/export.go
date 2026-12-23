package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/service"
	"github.com/d7z-team/mini-go/runtime/bytecode"
	"github.com/d7z-team/mini-go/tooling/fileoutput"
)

func runBuild(environment commandEnvironment, args []string, stderr io.Writer) error {
	options, operands, err := parseBuildOptions("build", args, stderr)
	if err != nil {
		return err
	}
	if options.imagePath == "" {
		return errors.New("build requires -o image-file")
	}
	options.symbols = options.symbolsPath != ""
	build, err := loadBuildContext(environment, options, operands)
	if err != nil {
		return err
	}
	if len(build.roots) != 1 {
		return errors.New("build requires exactly one root package")
	}
	root := build.roots[0]
	var entries []compiler.EntryPoint
	for _, value := range options.entries {
		name, function, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(function) == "" {
			return fmt.Errorf("invalid entry %q; want name=function", value)
		}
		entries = append(entries, compiler.EntryPoint{Name: name, ModulePath: root, Function: function})
	}
	session, err := build.openCompiler()
	if err != nil {
		return err
	}
	defer session.Close()
	prepared, err := session.PrepareContext(environment.context(), root, entries)
	if err != nil {
		return err
	}
	if !prepared.Checked.OK() || prepared.Image == nil {
		writeDiagnostics(stderr, prepared.Checked.Diagnostics)
		return errors.New("compilation failed")
	}
	image, err := bytecode.EncodeExecutionImage(prepared.Image)
	if err != nil {
		return err
	}
	files := []fileoutput.File{{Path: environment.path(options.imagePath), Data: image}}
	if options.symbolsPath != "" {
		symbols, err := bytecode.EncodeProgramSymbols(prepared.Symbols)
		if err != nil {
			return err
		}
		files = append(files, fileoutput.File{Path: environment.path(options.symbolsPath), Data: symbols})
	}
	if options.sourcesPath != "" {
		mapping, err := service.SourceMap(build.project.Sources, prepared.Checked.Order, prepared.Checked.Target, nil)
		if err != nil {
			return err
		}
		data, err := json.Marshal(mapping)
		if err != nil {
			return err
		}
		files = append(files, fileoutput.File{Path: environment.path(options.sourcesPath), Data: data})
	}
	return fileoutput.WriteBatch(0o644, files...)
}
