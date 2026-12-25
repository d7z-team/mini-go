package semantic

import (
	"reflect"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
)

// CheckMaterialized checks the changed declarations produced by specialization
// and their dependents. It retains source identities and facts for the rest
// of the package, including facts shared with a published analysis snapshot.
func CheckMaterialized(original CheckedProgram, program ast.Program, options AnalyzeOptions) CheckedProgram {
	previous := original.Info
	decls := make(map[ast.NodeID]ast.Decl)
	files := make(map[ast.NodeID]bool)
	// Source IDs were assigned in preorder. File roots delimit declaration
	// intervals, including files with no declarations.
	var boundaries []ast.NodeID
	for _, file := range original.Program.Files {
		files[file.NodeID] = true
		boundaries = append(boundaries, file.NodeID)
		for _, decl := range file.Decls {
			decls[decl.NodeID] = decl
			boundaries = append(boundaries, decl.NodeID)
		}
	}
	owner := func(node ast.NodeID) ast.NodeID {
		i := sort.Search(len(boundaries), func(i int) bool { return boundaries[i] > node })
		if i == 0 || files[boundaries[i-1]] {
			return 0
		}
		return boundaries[i-1]
	}
	retained := make(map[ast.NodeID]bool)
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			// Import names are rebound for materialization. Bind them against
			// the artifact dependencies even when the alias stayed unchanged.
			if decl.NodeID != 0 && decl.Kind != ast.DeclImport && reflect.DeepEqual(decls[decl.NodeID], decl) {
				retained[decl.NodeID] = true
			}
		}
	}
	dependents := make(map[ast.NodeID][]ast.NodeID)
	for node, id := range previous.Uses {
		from, to := owner(previous.Objects[id].Node), owner(node)
		if from != 0 && to != 0 && from != to && retained[to] {
			dependents[from] = append(dependents[from], to)
		}
	}
	for _, decl := range decls {
		if decl.Func == nil || decl.Func.Receiver == nil {
			continue
		}
		// A changed method signature affects the receiver's method set,
		// including selectors and interface assignments through embeddings.
		ref := previous.Relations.ResolveAlias(previous.Types[decl.Func.Receiver.Type.NodeID].Type)
		if ref.Kind == types.Pointer {
			ref, _ = previous.Relations.View(ref).Elem()
		}
		if node, ok := previous.TypeTable.Node(ref); ok && node.Kind == types.Instance {
			ref = node.Base
		}
		ref = previous.Relations.ResolveAlias(ref)
		if declaration, ok := previous.Lookup(previous.PackageScope, string(ref.Named.DeclID)); ok && declaration.Type.Named == ref.Named {
			dependents[decl.NodeID] = append(dependents[decl.NodeID], declaration.Node)
			dependents[declaration.Node] = append(dependents[declaration.Node], decl.NodeID)
		}
	}
	dirty := make([]ast.NodeID, 0, len(decls)-len(retained))
	for node := range decls {
		if !retained[node] {
			dirty = append(dirty, node)
		}
	}
	for i := 0; i < len(dirty); i++ {
		for _, node := range dependents[dirty[i]] {
			if retained[node] {
				delete(retained, node)
				dirty = append(dirty, node)
			}
		}
	}
	keepsNode := func(node ast.NodeID) bool { return retained[owner(node)] }

	// Use a view of the same finalized declarations for the checking passes.
	pending := program
	pending.Files = make([]ast.File, len(program.Files))
	diagnostics := ast.FinalizeMaterializedStructure(&program, options.Limits, retained)
	if source.HasErrors(diagnostics) {
		return CheckedProgram{Program: program, Info: &ProgramInfo{Diagnostics: diagnostics}}
	}
	if len(retained) == 0 {
		info := analyzeWithOptions(program, options)
		info.Diagnostics = append(info.Diagnostics, ast.ValidateProgramContentsWithLimits(program, options.Limits)...)
		return CheckedProgram{Program: program, Info: info}
	}
	for i, file := range program.Files {
		pending.Files[i] = file
		pending.Files[i].Decls = nil
		for _, decl := range file.Decls {
			if !retained[decl.NodeID] {
				pending.Files[i].Decls = append(pending.Files[i].Decls, decl)
			}
		}
	}

	// A source named type owns its shape and method set. Recreate changed
	// names from their declarations so early signatures do not see old shapes.
	discardTypes := make(map[types.TypeID]bool)
	for _, object := range previous.Objects {
		if object.Kind == ObjectType && object.Node != 0 && !keepsNode(object.Node) {
			discardTypes[object.Type.Node] = true
		}
	}
	nodes := make([]types.TypeNode, 0, len(previous.TypeTable.Nodes))
	for _, node := range previous.TypeTable.Nodes {
		if !discardTypes[node.ID] && !strings.HasPrefix(string(node.ID), "dependency.") {
			nodes = append(nodes, node)
		}
	}
	a := newAnalyzer(program, types.NewTable(nodes...))
	info := a.info
	info.Universe, info.PackageScope = previous.Universe, previous.PackageScope
	// Source object serials are allocated once and never removed during checking.
	a.nextObj = uint64(len(previous.Objects))
	for id, scope := range previous.Scopes {
		a.nextScope = max(a.nextScope, id)
		if id != info.Universe && id != info.PackageScope && !files[scope.Node] && !keepsNode(scope.Node) {
			continue
		}
		copyScope := *scope
		copyScope.Objects = make(map[string]ObjectID, len(scope.Objects))
		for name, object := range scope.Objects {
			value := previous.Objects[object]
			if id == info.Universe || keepsNode(value.Node) {
				copyScope.Objects[name] = object
			}
		}
		info.Scopes[id] = &copyScope
	}
	for id, object := range previous.Objects {
		if object.Scope == info.Universe || keepsNode(object.Node) {
			info.Objects[id] = object
			if value, ok := previous.ConstObjects[id]; ok {
				info.ConstObjects[id] = value
			}
		}
	}
	copyNodeFacts(info.NodeScopes, previous.NodeScopes, keepsNode)
	info.NodeScopes[program.NodeID] = info.PackageScope
	for id, scope := range info.Scopes {
		if scope.Kind == ScopeFile {
			info.NodeScopes[scope.Node] = id
		}
	}
	copyNodeFacts(info.Constants, previous.Constants, keepsNode)
	copyNodeFacts(info.ArrayLengths, previous.ArrayLengths, keepsNode)
	copyNodeFacts(info.Defs, previous.Defs, keepsNode)
	copyNodeFacts(info.Uses, previous.Uses, keepsNode)
	copyNodeFacts(info.Exprs, previous.Exprs, keepsNode)
	copyNodeFacts(info.Types, previous.Types, keepsNode)
	copyNodeFacts(info.Calls, previous.Calls, keepsNode)
	copyNodeFacts(info.Instances, previous.Instances, keepsNode)
	copyNodeFacts(info.Selections, previous.Selections, keepsNode)
	copyNodeFacts(info.Operators, previous.Operators, keepsNode)
	copyNodeFacts(info.Composites, previous.Composites, keepsNode)
	copyNodeFacts(info.Embeds, previous.Embeds, keepsNode)
	copyNodeFacts(info.Switches, previous.Switches, keepsNode)
	copyNodeFacts(info.IntrinsicCalls, previous.IntrinsicCalls, keepsNode)
	copyNodeFacts(info.OpSets, previous.OpSets, keepsNode)
	copyNodeFacts(info.InstructionUses, previous.InstructionUses, keepsNode)
	for k, c := range previous.Instructions {
		if id := info.Scopes[info.PackageScope].Objects[strings.TrimPrefix(k, info.ModulePath+"#")]; id != "" && info.Objects[id].Kind == ObjectInstruction {
			info.Instructions[k] = c
		}
	}
	copyNodeFacts(info.Functions, previous.Functions, keepsNode)
	a.loadDependencies(options.Dependencies)
	a.checkDeclarations(program, pending)
	info.Diagnostics = append(info.Diagnostics, ast.ValidateProgramContentsWithLimits(program, options.Limits)...)
	return CheckedProgram{Program: program, Info: info}
}

func copyNodeFacts[V any](dst, src map[ast.NodeID]V, keep func(ast.NodeID) bool) {
	for id, value := range src {
		if keep(id) {
			dst[id] = value
		}
	}
}
