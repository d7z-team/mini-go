package main

import (
	"context"
	"io"
	"os"

	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
	"github.com/d7z-team/mini-go/tooling/lsp"
)

func runLSP(environment commandEnvironment, output io.Writer) error {
	// JSON-RPC waits for its reader to stop. A blocked read on inherited
	// stdin can outlive Close, so leave that read with the CLI process.
	input, writer := io.Pipe()
	go func() {
		_, err := io.Copy(writer, environment.stdin)
		_ = writer.CloseWithError(err)
	}()
	return lsp.ServeProtocol(environment.context(), input, output, func(requestContext context.Context, options lsp.WorkspaceOptions) (lsp.Workspace, error) {
		root := environment.path(options.Root)
		var project workspace.Directory
		var err error
		buildTarget := target.Target{Tags: options.Tags}
		if options.Standalone {
			local := environment
			local.ctx, local.workingDir = requestContext, root
			sources := sourceOptions{mappings: options.Sources}
			project, err = sources.fileProject(local, root, workspace.MemorySourceSet{}, buildTarget)
		} else {
			project, err = workspace.IndexSources(requestContext, root, options.Module, options.Sources, workspace.IndexOptions{
				Target: buildTarget, Exclude: options.ExcludeDirectories, ExcludeChildren: options.ProjectDirectories,
			})
		}
		if err != nil {
			return lsp.Workspace{}, err
		}
		standard, err := workspace.StandardLibrary(stdlib.Open())
		if err != nil {
			return lsp.Workspace{}, err
		}
		sources, err := workspace.MergeSourceSets(project.Sources, standard)
		if err != nil {
			return lsp.Workspace{}, err
		}
		return lsp.Workspace{
			Local: true, Files: os.DirFS(root), RootPath: root, ModulePath: project.ModulePath,
			Sources: sources, Documents: project.Documents, Locations: project.Locations,
		}, nil
	})
}
