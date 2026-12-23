package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

type HeaderGraph struct {
	Root        string
	Roots       []string
	Target      target.Target
	Packages    map[string]PackageHeader
	Order       []string
	Hash        string
	Diagnostics []source.Diagnostic
}

// Copy creates editable graph metadata while the loader retains its snapshot.
func (graph HeaderGraph) Copy() HeaderGraph {
	out := graph
	out.Roots = slices.Clone(graph.Roots)
	out.Target.Tags = slices.Clone(graph.Target.Tags)
	out.Order = slices.Clone(graph.Order)
	out.Diagnostics = cloneDiagnostics(graph.Diagnostics)
	out.Packages = make(map[string]PackageHeader, len(graph.Packages))
	for path, header := range graph.Packages {
		header.Source = clonePackage(header.Source)
		header.Candidates = slices.Clone(header.Candidates)
		header.Imports = slices.Clone(header.Imports)
		header.importSpans = maps.Clone(header.importSpans)
		out.Packages[path] = header
	}
	return out
}

func LoadHeaders(root string, sources SourceSet, buildTarget target.Target) (HeaderGraph, error) {
	return LoadHeadersWithLimits(root, sources, buildTarget, Limits{})
}

func LoadHeadersWithLimits(root string, sources SourceSet, buildTarget target.Target, limits Limits) (HeaderGraph, error) {
	return LoadHeadersForRootsWithLimits([]string{root}, sources, buildTarget, limits)
}

// LoadHeadersForRoots builds one deterministic dependency graph for roots.
func LoadHeadersForRoots(roots []string, sources SourceSet, buildTarget target.Target) (HeaderGraph, error) {
	return LoadHeadersForRootsWithLimits(roots, sources, buildTarget, Limits{})
}

func LoadHeadersForRootsWithLimits(roots []string, sources SourceSet, buildTarget target.Target, limits Limits) (HeaderGraph, error) {
	loader, err := NewLoader(sources, buildTarget, limits)
	if err != nil {
		return HeaderGraph{}, err
	}
	return loader.LoadHeadersForRoots(roots)
}

func (l *Loader) loadHeadersForRoots(roots []string) (HeaderGraph, error) {
	limits := l.limits
	if len(roots) == 0 {
		return HeaderGraph{}, errors.New("workspace requires at least one root module")
	}
	graph := HeaderGraph{Roots: roots, Target: l.target, Packages: map[string]PackageHeader{}}
	collector := source.NewDiagnosticCollector(limits.MaxDiagnostics)
	if len(roots) == 1 {
		graph.Root = roots[0]
	}
	state := map[string]uint8{}
	discovered := 0
	fileCount, sourceBytes, resourceBytes := 0, 0, 0
	type resourceKey struct{ namespace, name, hash string }
	// Charge each physical input once. An embedded source may be visited
	// before its own package, so resolve resource ownership after traversal.
	resources := make(map[resourceKey]int)
	var stack []string
	var visit func(string, source.Span) bool
	visit = func(modulePath string, importedAt source.Span) bool {
		switch state[modulePath] {
		case 2:
			return true
		case 1:
			start := 0
			for i, item := range stack {
				if item == modulePath {
					start = i
					break
				}
			}
			cycle := append(append([]string(nil), stack[start:]...), modulePath)
			diagnostic := workspaceDiagnostic("compiler.workspace.module.cycle", "module dependency cycle: "+strings.Join(cycle, " -> "))
			diagnostic.Primary = importedAt
			if len(stack) != 0 {
				diagnostic.ModulePath = stack[len(stack)-1]
			}
			collector.Add(diagnostic)
			return false
		case 3:
			return false
		}
		if discovered == limits.MaxPackages {
			collector.Add(workspaceDiagnostic("compiler.limit.packages", "source graph exceeds package limit"))
			return false
		}
		discovered++
		state[modulePath] = 3
		snapshot, ok, loadErr := loadSourceSnapshot(l.sources, modulePath, false)
		if !ok && loadErr == nil && modulePath == "goimpl/runtime" {
			snapshot, loadErr = runtimeDeclarations()
			ok = snapshot.data != nil
		}
		if loadErr != nil {
			diagnostic := workspaceDiagnostic("compiler.workspace.source.read", fmt.Sprintf("read module %q: %v", modulePath, loadErr))
			diagnostic.Primary = importedAt
			if len(stack) != 0 {
				diagnostic.ModulePath = stack[len(stack)-1]
			}
			collector.Add(diagnostic)
			return false
		}
		if !ok {
			diagnostic := workspaceDiagnostic("compiler.workspace.module.missing", fmt.Sprintf("missing source module %q", modulePath))
			diagnostic.Primary = importedAt
			if len(stack) != 0 {
				diagnostic.ModulePath = stack[len(stack)-1]
			}
			collector.Add(diagnostic)
			return false
		}
		cached, err := loadSnapshotHeader(snapshot, l.target, limits)
		if err != nil {
			diagnostic := workspaceDiagnostic("compiler.workspace.source.read", fmt.Sprintf("read module %q: %v", modulePath, err))
			diagnostic.Primary = importedAt
			diagnostic.ModulePath = modulePath
			collector.Add(diagnostic)
			return false
		}
		header, diagnostics := cached.header, cloneDiagnostics(cached.diagnostics)
		pkg := header.Source
		for _, file := range pkg.Files {
			if fileCount >= limits.MaxFiles {
				collector.Add(workspaceDiagnostic("compiler.limit.files", "source graph exceeds file limit"))
				return false
			}
			fileCount++
			if len(file.Text) > limits.MaxSourceBytes {
				diagnostic := workspaceDiagnostic("scanner.source.limit", "source file exceeds scanner byte limit")
				diagnostic.Primary, _ = file.Span(0, len(file.Text))
				collector.Add(diagnostic)
				return false
			}
			if len(file.Text) > limits.MaxTotalSourceBytes-sourceBytes {
				collector.Add(workspaceDiagnostic("compiler.limit.source_bytes", "source graph exceeds total byte limit"))
				return false
			}
			sourceBytes += len(file.Text)
			resources[resourceKey{pkg.ID.Namespace, path.Join(pkg.ID.Path, path.Base(file.Path)), file.Hash}] = -1
		}
		for _, resource := range pkg.Resources {
			key := resourceKey{pkg.ID.Namespace, path.Join(pkg.ID.Path, resource.Path), resource.Hash}
			if _, seen := resources[key]; !seen {
				resources[key] = len(resource.Data)
			}
		}
		for i := range diagnostics {
			diagnostics[i].ModulePath = modulePath
		}
		collector.AddAll(diagnostics...)
		state[modulePath] = 1
		stack = append(stack, modulePath)
		valid := !source.HasErrors(diagnostics)
		for _, dependency := range header.Imports {
			if dependency == modulePath {
				collector.Add(workspaceDiagnostic("compiler.workspace.module.self_import", fmt.Sprintf("module %q imports itself", modulePath)))
				valid = false
				continue
			}
			if !visit(dependency, header.importSpans[dependency]) {
				valid = false
			}
		}
		stack = stack[:len(stack)-1]
		if !valid {
			state[modulePath] = 3
			return false
		}
		state[modulePath] = 2
		graph.Packages[modulePath] = header
		graph.Order = append(graph.Order, modulePath)
		return true
	}
	for _, root := range roots {
		visit(root, source.Span{})
	}
	resourceLimit := false
	for _, size := range resources {
		if size < 0 {
			continue
		}
		fileCount++
		if size > limits.MaxResourceBytes-resourceBytes {
			resourceLimit = true
		} else {
			resourceBytes += size
		}
	}
	if resourceLimit {
		collector.Add(workspaceDiagnostic("compiler.limit.resource_bytes", "source graph exceeds resource byte limit"))
	}
	if fileCount > limits.MaxFiles {
		collector.Add(workspaceDiagnostic("compiler.limit.files", "source graph exceeds file limit"))
	}
	graph.Hash = hashHeaderGraph(roots, l.target, graph.Packages, graph.Order)
	graph.Diagnostics = collector.Diagnostics()
	return graph, nil
}

func hashHeaderGraph(roots []string, buildTarget target.Target, packages map[string]PackageHeader, order []string) string {
	hasher := sha256.New()
	hasher.Write([]byte(GraphFormat))
	hasher.Write([]byte{0})
	hasher.Write([]byte(strconv.Itoa(GraphVersion)))
	hasher.Write([]byte{0})
	for _, root := range roots {
		hasher.Write([]byte(root))
		hasher.Write([]byte{0})
	}
	for _, tag := range buildTarget.Tags {
		hasher.Write([]byte(tag))
		hasher.Write([]byte{0})
	}
	for _, modulePath := range order {
		pkg := packages[modulePath]
		hasher.Write([]byte(modulePath))
		hasher.Write([]byte{0})
		hasher.Write([]byte(pkg.Source.ID.String()))
		hasher.Write([]byte{0})
		for _, candidate := range pkg.Candidates {
			hasher.Write([]byte(candidate.Path))
			hasher.Write([]byte{0})
			hasher.Write([]byte(candidate.Hash))
			hasher.Write([]byte{0})
			if candidate.Selected {
				hasher.Write([]byte{1})
			} else {
				hasher.Write([]byte{0})
			}
		}
		for _, resource := range pkg.Source.Resources {
			hasher.Write([]byte(resource.Path))
			hasher.Write([]byte{0})
			hasher.Write([]byte(resource.Hash))
			hasher.Write([]byte{0})
		}
		for _, dependency := range pkg.Imports {
			hasher.Write([]byte(dependency))
			hasher.Write([]byte{0})
		}
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// HashHeaderGraph returns the canonical identity of an already resolved source
// graph. Callers may use it after adding dependencies discovered during lowering.
func HashHeaderGraph(roots []string, buildTarget target.Target, packages map[string]PackageHeader, order []string) string {
	return hashHeaderGraph(roots, buildTarget, packages, order)
}
