package main

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/workspace"
)

type sourceOptions struct {
	module   string
	mappings []workspace.DirectorySource
}

func (options *sourceOptions) flags(flags *flag.FlagSet) {
	flags.StringVar(&options.module, "module", "", "logical import prefix for the source directory (default app)")
	flags.Func("source", "additional import/path=directory source mapping; repeatable", func(value string) error {
		module, directory, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(module) == "" || strings.TrimSpace(directory) == "" {
			return fmt.Errorf("invalid source mapping %q; want import/path=directory", value)
		}
		options.mappings = append(options.mappings, workspace.DirectorySource{Module: module, Directory: directory})
		return nil
	})
}

func (options sourceOptions) load(environment commandEnvironment, explicit bool) (workspace.Directory, error) {
	if !explicit {
		return workspace.LoadSources(environment.context(), environment.workingDir, options.module, options.mappings)
	}
	if options.module != "" {
		return workspace.Directory{}, errors.New("-module requires directory input")
	}
	if len(options.mappings) == 0 {
		return workspace.Directory{}, nil
	}
	// A file has no source directory of its own. Resolve all mappings against
	// the command's working directory before using the first one as the root.
	mappings := slices.Clone(options.mappings)
	for i, mapping := range mappings {
		if strings.TrimSpace(mapping.Module) == "" || strings.TrimSpace(mapping.Directory) == "" {
			return workspace.Directory{}, errors.New("source requires a module and directory")
		}
		mappings[i].Directory = environment.path(mapping.Directory)
	}
	return workspace.LoadSources(environment.context(), mappings[0].Directory, mappings[0].Module, mappings[1:])
}
