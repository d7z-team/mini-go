package main

import (
	"fmt"
	"slices"

	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/source"
)

func buildMiniGoSnapshot() (snapshot, error) {
	sources, roots, err := referenceSources()
	if err != nil {
		return snapshot{}, err
	}
	result, err := analysis.CheckWorkspace(analysis.WorkspaceRequest{Roots: roots, Sources: sources})
	if err != nil {
		return snapshot{}, fmt.Errorf("compile Mini-Go API graph: %w", err)
	}
	if source.HasErrors(result.Diagnostics) {
		return snapshot{}, fmt.Errorf("compile Mini-Go API graph: %v", result.Diagnostics)
	}
	out := snapshot{Schema: schema, Version: version, GoVersion: goVersion}
	for _, path := range roots {
		checked, ok := result.Packages[path]
		if !ok {
			return snapshot{}, fmt.Errorf("Mini-Go package %s has no semantic analysis", path)
		}
		declarations := analysis.ProjectPublicAPI(checked).Declarations
		declarations = slices.DeleteFunc(declarations, func(d apiDeclaration) bool {
			return !trackedDeclaration(path, d.Kind, d.Name)
		})
		out.Packages = append(out.Packages, apiPackage{Path: path, Declarations: declarations})
	}
	return out, nil
}
