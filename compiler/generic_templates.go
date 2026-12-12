package compiler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/cache"
	"github.com/d7z-team/mini-go/compiler/hir"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

func buildPackageData(program ast.Program, artifact ir.Artifact, artifactHash string, symbols ir.PackageSymbols, info *check.ProgramInfo, inlineExports []hir.Function, effects map[string]uint32) (cache.PackageData, error) {
	data := cache.PackageData{
		Format: cache.ExportFormat, Version: cache.ExportVersion,
		ModulePath: artifact.Module.Path, Package: artifact.Module.Package,
		ArtifactHash: artifactHash, TypeTable: artifact.TypeTable,
		Constants:    append([]ir.Constant(nil), artifact.Constants...),
		Exports:      append([]ir.Export(nil), artifact.Exports...),
		Requirements: append([]ir.Requirement(nil), artifact.Requirements...),
	}
	for id, summary := range effects {
		data.FunctionEffects = append(data.FunctionEffects, cache.FunctionEffect{Function: id, Effects: summary})
	}
	sort.Slice(data.FunctionEffects, func(i, j int) bool { return data.FunctionEffects[i].Function < data.FunctionEffects[j].Function })
	if err := data.SetInlineBodies(inlineExports); err != nil {
		return cache.PackageData{}, err
	}
	for _, e := range data.Exports {
		if e.Kind != "function" {
			continue
		}
		if obj, ok := info.Lookup(info.PackageScope, e.Name); ok {
			if ops, ok := info.AssemblyFunctions[obj.ID]; ok {
				data.AssemblyExports = append(data.AssemblyExports, cache.AssemblyExport{ID: e.ID, RequiredOps: ops})
			}
		}
	}
	data.SourceFiles = append([]ir.SourceFile(nil), symbols.Files...)
	genericTypes := make(map[string][]ast.TypeParam)
	for i := range program.Files {
		for j := range program.Files[i].Decls {
			decl := program.Files[i].Decls[j]
			switch {
			case decl.Kind == ast.DeclType && len(decl.Type.TypeParams) != 0:
				name := decl.Type.Name
				genericTypes[name] = decl.Type.TypeParams
				if isExported(name) {
					data.GenericTemplates = append(data.GenericTemplates, cache.GenericTemplate{DeclID: types.DeclID(name), Kind: "type", Name: name, Decl: decl})
				}
			case decl.Kind == ast.DeclFunc && decl.Func.Receiver == nil && len(decl.Func.TypeParams) != 0 && isExported(decl.Func.Name):
				data.GenericTemplates = append(data.GenericTemplates, cache.GenericTemplate{DeclID: types.DeclID(decl.Func.Name), Kind: "function", Name: decl.Func.Name, Decl: decl})
			}
		}
	}
	for i := range program.Files {
		for j := range program.Files[i].Decls {
			decl := program.Files[i].Decls[j]
			if decl.Kind != ast.DeclFunc || decl.Func.Receiver == nil {
				continue
			}
			methodName := decl.Func.Name
			receiverName := decl.Func.Receiver.Type.BaseName()
			if len(genericTypes[receiverName]) != 0 ||
				len(decl.Func.TypeParams) != 0 && isExported(receiverName) && isExported(methodName) {
				name := receiverName + "." + methodName
				data.GenericTemplates = append(data.GenericTemplates, cache.GenericTemplate{DeclID: types.DeclID(name), Kind: "method", Name: name, Decl: decl})
			}
		}
	}
	declarations := make(map[string]ast.Decl)
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclFunc && decl.Func.Receiver == nil && len(decl.Func.TypeParams) != 0 {
				declarations[decl.Func.Name] = decl
			}
			if decl.Kind == ast.DeclType && len(decl.Type.TypeParams) != 0 {
				declarations[decl.Type.Name] = decl
			}
		}
	}
	included := make(map[string]bool)
	for _, template := range data.GenericTemplates {
		included[template.Name] = true
	}
	localTypes := make(map[types.TypeKey]bool)
	for _, object := range info.Objects {
		if object.Kind == check.ObjectType && object.Scope != info.PackageScope && object.Type.Kind == types.Named &&
			object.Type.Named.ModulePath == info.ModulePath {
			localTypes[object.Type.Named] = true
		}
	}
	exportTypes := info.TypeTable
	if len(data.GenericTemplates) != 0 {
		exportTypes = genericExportTable(info)
	}
	for index := 0; index < len(data.GenericTemplates); index++ {
		template := &data.GenericTemplates[index]
		template.References = genericTemplateReferences(template.Decl, info)
		body := ast.Program{Files: []ast.File{{Decls: []ast.Decl{template.Decl}}}}
		bound := make(map[types.TypeRef]bool)
		bindings := make(map[ast.NodeID]types.TypeRef)
		scopeNode := template.Decl.NodeID
		if template.Decl.Func != nil {
			scopeNode = template.Decl.Func.NodeID
		}
		if scope := info.Scope(info.NodeScopes[scopeNode]); scope != nil {
			for _, id := range scope.Objects {
				if object := info.Objects[id]; object.Kind == check.ObjectTypeParam {
					bound[object.Type] = true
					bindings[object.Node] = object.Type
				}
			}
		}
		ast.WalkExpressions(&body, func(expr *ast.Expression) {
			fact := info.Exprs[expr.NodeID]
			if object := info.Objects[info.Uses[expr.NodeID]]; bound[object.Type] && object.Kind == check.ObjectTypeParam {
				bindings[expr.NodeID] = object.Type
			}
			if expr.Type == nil && fact.Type.Valid() && fact.Mode != check.ExprType && fact.Mode != check.ExprPackage && !fact.Untyped &&
				!info.TypeTable.ContainsReference(fact.Type, func(ref types.TypeRef) bool {
					return ref.Kind == types.TypeParameter && !bound[ref] || ref.Kind == types.Named && localTypes[ref.Named]
				}) {
				template.Expressions = append(template.Expressions, cache.GenericExpression{Node: expr.NodeID, Type: fact.Type})
			}
		})
		ast.WalkTypes(&body, func(typ *ast.TypeExpr) {
			if object := info.Objects[info.Uses[typ.NodeID]]; bound[object.Type] && object.Kind == check.ObjectTypeParam {
				bindings[typ.NodeID] = object.Type
			}
		})
		for node, ref := range bindings {
			template.Bindings = append(template.Bindings, cache.GenericExpression{Node: node, Type: ref})
		}
		sort.Slice(template.Bindings, func(i, j int) bool { return template.Bindings[i].Node < template.Bindings[j].Node })
		var parameters []check.DependencyTypeParameter
		for _, generic := range info.GenericMethods {
			if template.Decl.Func == nil || info.Objects[generic.Object].Node != template.Decl.Func.NodeID {
				continue
			}
			method := genericMethodDependency(info, exportTypes, generic)
			template.Type, template.Receiver = method.Signature, method.Receiver
			parameters = method.TypeParams
		}
		if object, ok := info.Lookup(info.PackageScope, template.Name); ok {
			template.Type = types.FormatWithTable(exportTypes, object.Type)
			template.RequiredOps = info.AssemblyFunctions[object.ID]
			parameters = genericExportParameters(info, exportTypes, object.ID)
			if template.Kind == "type" {
				if node, found := exportTypes.Node(object.Type); found {
					underlying := node.Underlying
					if node.Alias {
						underlying = node.AliasTarget
					}
					template.Underlying = types.FormatWithTable(exportTypes, underlying)
				}
			}
		}
		for _, param := range parameters {
			template.TypeParams = append(template.TypeParams, cache.GenericTypeParameter{Name: param.Name, Binding: param.Binding, Constraint: param.Constraint})
		}
		for _, reference := range template.References {
			if !reference.Generic || included[reference.Name] {
				continue
			}
			decl, found := declarations[reference.Name]
			if !found {
				continue
			}
			included[reference.Name] = true
			kind := "function"
			if decl.Kind == ast.DeclType {
				kind = "type"
			}
			data.GenericTemplates = append(data.GenericTemplates, cache.GenericTemplate{DeclID: types.DeclID(reference.Name), Kind: kind, Name: reference.Name, Decl: decl})
		}
	}
	if len(data.GenericTemplates) != 0 {
		referenced := make(map[string]struct{}, len(data.GenericTemplates))
		for _, template := range data.GenericTemplates {
			if path := strings.TrimSpace(template.Decl.Span.Start.File); path != "" {
				referenced[path] = struct{}{}
			}
		}
		files := data.SourceFiles[:0]
		for _, file := range data.SourceFiles {
			if _, ok := referenced[strings.TrimSpace(file.ID)]; !ok {
				if _, ok = referenced[strings.TrimSpace(file.Path)]; !ok {
					continue
				}
			}
			files = append(files, file)
		}
		data.SourceFiles = files
	} else {
		data.SourceFiles = nil
	}
	if len(data.GenericTemplates) != 0 {
		for _, node := range info.TypeTable.Nodes {
			if _, exists := data.TypeTable.Node(types.TypeRef{Kind: node.Kind, Node: node.ID}); exists {
				continue
			}
			if err := data.TypeTable.Add(node); err != nil {
				return cache.PackageData{}, fmt.Errorf("merge compiler type %q: %w", node.ID, err)
			}
		}
	}
	var err error
	data.ExportHash, err = data.Hash()
	if err != nil {
		return cache.PackageData{}, err
	}
	return data, nil
}

func genericTemplateReferences(decl ast.Decl, info *check.ProgramInfo) []cache.GenericReference {
	if info == nil {
		return nil
	}
	program := ast.Program{Files: []ast.File{{Decls: []ast.Decl{decl}}}}
	var references []cache.GenericReference
	ast.WalkExpressions(&program, func(expr *ast.Expression) {
		if expr.Kind != ast.ExprIdent {
			return
		}
		object, ok := info.Object(info.Uses[expr.NodeID])
		if ok && object.Kind == check.ObjectImport {
			references = append(references, cache.GenericReference{Node: expr.NodeID, Name: object.Name, Span: expr.Span, Kind: uint8(object.Kind), ModulePath: object.ImportPath})
			return
		}
		if ok && object.ModulePath != "" && object.ExportName != "" {
			references = append(references, cache.GenericReference{Node: expr.NodeID, Name: object.ExportName, Span: expr.Span, Kind: uint8(object.Kind), ModulePath: object.ModulePath})
			return
		}
		if !ok || object.Scope != info.PackageScope {
			return
		}
		reference := cache.GenericReference{Node: expr.NodeID, Name: object.Name, Span: expr.Span, Kind: uint8(object.Kind), Type: types.FormatWithTable(info.TypeTable, object.Type), Untyped: object.Untyped, Generic: len(info.GenericDecls[object.ID]) != 0}
		if value, found := info.ConstObjects[object.ID]; found {
			reference.Value = value.ExactText()
			if value.Imag != "" {
				reference.Value, reference.Imaginary = value.Real, value.Imag
			}
		}
		references = append(references, reference)
	})
	ast.WalkTypes(&program, func(typ *ast.TypeExpr) {
		object, ok := info.Object(info.Uses[typ.NodeID])
		if ok && object.Kind == check.ObjectImport {
			references = append(references, cache.GenericReference{Node: typ.NodeID, Name: object.Name, Span: typ.Span, Kind: uint8(object.Kind), ModulePath: object.ImportPath})
			return
		}
		if !ok || object.Kind != check.ObjectType || object.Scope != info.PackageScope && object.ExportName == "" {
			return
		}
		references = append(references, cache.GenericReference{
			Node: typ.NodeID, Name: object.Name, Span: typ.Span,
			Kind: uint8(object.Kind), ModulePath: object.ModulePath, Generic: len(info.GenericDecls[object.ID]) != 0,
		})
	})
	return references
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func isExported(name string) bool {
	return token.IsExportedName(strings.TrimSpace(name))
}
