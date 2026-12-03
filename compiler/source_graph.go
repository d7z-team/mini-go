package compiler

import (
	"slices"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// resolvedSourceGraph owns the package headers used by one compile or Prepare
// attempt, including dependencies discovered after lowering.
type resolvedSourceGraph struct {
	target    target.Target
	packages  map[string]workspace.PackageHeader
	hashRoot  string
	hashOrder []string
	hashValue string
}

func newResolvedSourceGraph(graph workspace.HeaderGraph) *resolvedSourceGraph {
	return &resolvedSourceGraph{target: graph.Target, packages: graph.Packages, hashRoot: graph.Root, hashOrder: graph.Order, hashValue: graph.Hash}
}

func (g *resolvedSourceGraph) loadPackageClosure(request Request, modulePath string) (int, []source.Diagnostic, error) {
	if _, exists := g.packages[modulePath]; exists {
		return 0, nil, nil
	}
	dependencyGraph, err := loadHeaderGraph(request, []string{modulePath})
	if err != nil {
		return 0, nil, err
	}
	if len(dependencyGraph.Diagnostics) != 0 {
		return 0, dependencyGraph.Diagnostics, nil
	}
	added := 0
	for path, header := range dependencyGraph.Packages {
		if _, exists := g.packages[path]; exists {
			continue
		}
		g.packages[path] = header
		g.hashValue = ""
		added++
	}
	return added, nil, nil
}

func (g *resolvedSourceGraph) hash(root string, order []string) string {
	if g.hashValue != "" && g.hashRoot == root && slices.Equal(g.hashOrder, order) {
		return g.hashValue
	}
	g.hashRoot, g.hashOrder = root, slices.Clone(order)
	g.hashValue = workspace.HashHeaderGraph([]string{root}, g.target, g.packages, order)
	return g.hashValue
}
