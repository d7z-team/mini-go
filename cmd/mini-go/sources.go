package main

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/target"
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

// A named file or loose editor buffer has no sibling packages. Only explicit
// mappings contribute imports, relative to the command's working directory.
func (options sourceOptions) fileProject(environment commandEnvironment, root string, files workspace.SourceSet, buildTarget target.Target) (workspace.Directory, error) {
	if options.module != "" {
		return workspace.Directory{}, errors.New("-module requires directory input")
	}
	project := workspace.Directory{
		Root: root, ModulePath: workspace.CommandLinePackage,
		Sources: files, Documents: files, Locations: &workspace.SourceLocations{},
	}
	if len(options.mappings) > 0 {
		mappings := slices.Clone(options.mappings)
		for i, mapping := range mappings {
			if strings.TrimSpace(mapping.Module) == "" || strings.TrimSpace(mapping.Directory) == "" {
				return workspace.Directory{}, errors.New("source requires a module and directory")
			}
			mappings[i].Directory = environment.path(mapping.Directory)
		}
		deps, err := workspace.IndexSources(environment.context(), mappings[0].Directory, mappings[0].Module, mappings[1:], workspace.IndexOptions{Target: buildTarget})
		if err != nil {
			return workspace.Directory{}, err
		}
		project.Locations = deps.Locations
		project.Sources, err = workspace.MergeSourceSets(files, deps.Sources)
		if err != nil {
			return workspace.Directory{}, err
		}
	}
	if err := project.Locations.Add(root, files); err != nil {
		return workspace.Directory{}, err
	}
	return project, nil
}
