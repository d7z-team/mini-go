package main

import (
	"context"
	"io"
	"os"

	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/tooling/lsp"
)

func runLSPContext(ctx context.Context, environment commandEnvironment, input io.Reader, output io.Writer) error {
	return lsp.ServeProtocol(ctx, input, output, func(requestContext context.Context, options lsp.WorkspaceOptions) (lsp.Workspace, error) {
		root := environment.path(options.Root)
		var module workspace.Directory
		if options.Standalone {
			// Only open buffers belong to the standalone root. In particular, do
			// not discover an entire home or temporary directory for a loose file.
			local := environment
			local.ctx, local.workingDir = requestContext, root
			sources := sourceOptions{mappings: options.Sources}
			deps, err := sources.load(local, true)
			if err != nil {
				return lsp.Workspace{}, err
			}
			empty, err := workspace.NewMemorySourceSet(nil)
			if err != nil {
				return lsp.Workspace{}, err
			}
			module = workspace.Directory{Root: root, ModulePath: workspace.CommandLinePackage, Sources: empty, Documents: empty, Locations: &workspace.SourceLocations{}}
			if deps.Sources != nil {
				module.Sources, module.Locations = deps.Sources, deps.Locations
			}
		} else {
			var err error
			module, err = workspace.LoadSources(requestContext, root, options.Module, options.Sources)
			if err != nil {
				return lsp.Workspace{}, err
			}
		}
		standard, err := workspace.StandardLibrary(stdlib.Open())
		if err != nil {
			return lsp.Workspace{}, err
		}
		sources, err := workspace.MergeSourceSets(module.Sources, standard)
		if err != nil {
			return lsp.Workspace{}, err
		}
		return lsp.Workspace{Files: os.DirFS(module.Root), RootPath: module.Root, ModulePath: module.ModulePath, Sources: sources, Documents: module.Documents, Locations: module.Locations}, nil
	})
}
