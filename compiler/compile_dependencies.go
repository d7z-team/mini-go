package compiler

import (
	"maps"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/cache"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

// loadDependencyExports owns the dependency metadata for one compilation.
// Templates may refer to a value anywhere in their definition package's
// dependency closure. File imports still control source lookup.
func loadDependencyExports(imports []string, compiled map[string]cache.CompiledPackage) (map[string]cache.PackageData, []check.DependencyPackage) {
	if len(imports) == 0 {
		return nil, nil
	}
	packages := make(map[string]cache.PackageData, len(imports))
	artifacts := make(map[string]ir.Artifact, len(imports))
	pending := slices.Clone(imports)
	for next := 0; next < len(pending); next++ {
		path := pending[next]
		if _, seen := packages[path]; seen {
			continue
		}
		pkg, ok := compiled[path]
		if !ok {
			continue
		}
		data := pkg.CopyExports()
		packages[path] = data
		artifacts[path] = data.ArtifactView()
		for _, requirement := range data.Requirements {
			if requirement.Kind == ir.RequirementSource {
				pending = append(pending, requirement.ModulePath)
			}
		}
	}

	paths := slices.Sorted(maps.Keys(packages))
	dependencies := make([]check.DependencyPackage, len(paths))
	indexes := make(map[string]int, len(paths))
	for i, path := range paths {
		indexes[path] = i
		data, artifact := packages[path], artifacts[path]
		assemblyOps := make(map[string][]string, len(data.AssemblyExports))
		for _, entry := range data.AssemblyExports {
			assemblyOps[entry.ID] = entry.RequiredOps
		}
		members := make([]check.DependencyExport, 0, len(artifact.Exports)+len(data.GenericTemplates)+len(data.Instructions))
		for _, op := range data.Instructions {
			if strings.HasPrefix(op.Key, path+"#") {
				members = append(members, check.InstructionExport(&artifact.TypeTable, op))
			}
		}
		for _, export := range artifact.Exports {
			member := dependencyExportInfo(path, artifact, export, artifacts)
			if ops, ok := assemblyOps[member.ID]; ok {
				member.RequiredOps = append([]string{}, ops...)
			}
			members = append(members, member)
		}
		dependencies[i] = check.DependencyPackage{ModulePath: path, Package: data.Package, Members: appendPrivateDependencyTypes(members, artifact)}
	}

	// All copies of an instance use the declaration's identity. Prefer the
	// defining package's layout, then the first materializer in package order.
	instances := make(map[types.TypeKey]check.DependencyExport)
	for _, path := range paths {
		artifact := artifacts[path]
		for _, declaration := range artifact.TypeTable.MaterializedInstances(path) {
			key := declaration.Identity
			if _, found := instances[key]; found && path != key.ModulePath {
				continue
			}
			member := check.DependencyExport{
				ModulePath: key.ModulePath, Name: string(key.DeclID), Kind: check.ObjectType,
				Type:           types.FormatWithTable(&artifact.TypeTable, types.Ref(declaration)),
				Underlying:     types.FormatWithTable(&artifact.TypeTable, declaration.Underlying),
				Methods:        dependencyTypeMethods(path, declaration.Methods, &artifact.TypeTable),
				InstanceModule: path, DisplayName: declaration.Name,
			}
			instances[key] = member
		}
	}
	keys := slices.SortedFunc(maps.Keys(instances), func(a, b types.TypeKey) int {
		if a.ModulePath == b.ModulePath {
			return strings.Compare(string(a.DeclID), string(b.DeclID))
		}
		return strings.Compare(a.ModulePath, b.ModulePath)
	})
	for _, key := range keys {
		if i, ok := indexes[key.ModulePath]; ok {
			dependencies[i].Members = append(dependencies[i].Members, instances[key])
		}
	}

	for i, path := range paths {
		members := dependencies[i].Members
		for _, template := range packages[path].GenericTemplates {
			params := make([]check.DependencyTypeParameter, len(template.TypeParams))
			for j, param := range template.TypeParams {
				params[j] = check.DependencyTypeParameter(param)
			}
			switch template.Kind {
			case "function":
				var ops []string
				if template.Decl.Func.Assembly {
					ops = append([]string{}, template.RequiredOps...)
				}
				members = append(members, check.DependencyExport{
					RequiredOps: ops, ModulePath: path, Name: template.Name,
					Kind: check.ObjectFunc, Type: template.Type, TypeParams: params,
				})
			case "type":
				members = append(members, check.DependencyExport{
					ModulePath: path, Name: template.Name, Kind: check.ObjectType,
					Type: template.Type, Underlying: template.Underlying, TypeParams: params,
				})
			case "method":
				if template.Type == "" || template.Receiver == "" {
					continue
				}
				name := template.Decl.Func.Receiver.Type.BaseName()
				// The source template supersedes any private artifact shape of
				// the same name and carries the receiver's type parameters.
				for j := len(members) - 1; j >= 0; j-- {
					if members[j].Kind == check.ObjectType && members[j].Name == name {
						members[j].Methods = append(members[j].Methods, check.DependencyTypeMethod{
							Name: template.Decl.Func.Name, Receiver: template.Receiver,
							Signature: template.Type, ModulePath: path, TypeParams: params,
						})
						break
					}
				}
			}
		}
		dependencies[i].Members = members
	}
	return packages, dependencies
}

func dependencyExportInfo(modulePath string, artifact ir.Artifact, export ir.Export, artifacts map[string]ir.Artifact) check.DependencyExport {
	member := check.DependencyExport{
		ModulePath: modulePath,
		Name:       strings.TrimSpace(export.Name),
		ID:         strings.TrimSpace(export.ID),
		Kind:       dependencyExportKind(export.Kind),
		Type:       types.FormatWithTable(&artifact.TypeTable, export.Type),
		Untyped:    export.Untyped,
	}
	switch member.Kind {
	case check.ObjectFunc:
		if signature, ok := artifact.TypeTable.IsFunction(export.Type); ok {
			member.Variadic = signature.Variadic
		}
	case check.ObjectType:
		if decl, ok := artifactTypeDecl(artifact, export.ID); ok {
			describeDependencyType(&member, artifact, decl)
		} else if export.Type.Kind == types.Named {
			// A source alias can name a type from a different package.
			key := export.Type.Named
			if owner, ok := artifacts[key.ModulePath]; ok {
				if decl, ok := artifactTypeDecl(owner, "type."+string(key.DeclID)); ok {
					describeDependencyType(&member, owner, decl)
				}
			}
		}
	case check.ObjectConst:
		if constant, ok := artifactConstant(artifact, export.ID); ok {
			member.Value = append(member.Value, constant.Value...)
		}
	}
	return member
}

func dependencyExportKind(kind string) check.ObjectKind {
	switch strings.TrimSpace(kind) {
	case "const":
		return check.ObjectConst
	case "global":
		return check.ObjectVar
	case "type":
		return check.ObjectType
	case "function":
		return check.ObjectFunc
	default:
		return check.ObjectInvalid
	}
}

func artifactConstant(artifact ir.Artifact, id string) (ir.Constant, bool) {
	id = strings.TrimSpace(id)
	for _, constant := range artifact.Constants {
		if strings.TrimSpace(constant.ID) == id {
			return constant, true
		}
	}
	return ir.Constant{}, false
}

func appendPrivateDependencyTypes(members []check.DependencyExport, artifact ir.Artifact) []check.DependencyExport {
	modulePath := artifact.Module.Path
	exportedTypes := map[string]struct{}{}
	for _, export := range artifact.Exports {
		if export.Kind == "type" {
			exportedTypes[strings.TrimSpace(export.Name)] = struct{}{}
		}
	}
	for _, decl := range artifact.TypeTable.DefinedNamed(modulePath) {
		name := strings.TrimSpace(string(decl.Identity.DeclID))
		if name == "" {
			continue
		}
		if _, exported := exportedTypes[name]; exported {
			continue
		}
		member := check.DependencyExport{ModulePath: modulePath, Name: name, Kind: check.ObjectType, Type: modulePath + "." + name}
		describeDependencyType(&member, artifact, decl)
		members = append(members, member)
	}
	return members
}

func describeDependencyType(member *check.DependencyExport, artifact ir.Artifact, declaration types.TypeNode) {
	table := &artifact.TypeTable
	member.Underlying = types.FormatWithTable(table, declaration.Underlying)
	member.Methods = dependencyTypeMethods(artifact.Module.Path, declaration.Methods, table)
	signature, ok := table.IsFunction(types.Ref(declaration))
	member.Variadic = ok && signature.Variadic
	fields := artifactTypeFields(artifact, declaration)
	member.Fields = make([]check.DependencyTypeField, 0, len(fields))
	for _, field := range fields {
		signature, ok := table.IsFunction(field.Type)
		member.Fields = append(member.Fields, check.DependencyTypeField{
			Name:        strings.TrimSpace(field.Name),
			Type:        types.FormatWithTable(table, field.Type),
			Variadic:    ok && signature.Variadic,
			Tag:         field.Tag,
			Embedded:    field.Embedded,
			PackagePath: field.PackagePath,
		})
	}
}

func dependencyTypeMethods(modulePath string, methods []types.Method, table *types.TypeTable) []check.DependencyTypeMethod {
	out := make([]check.DependencyTypeMethod, 0, len(methods))
	for _, method := range methods {
		methodModulePath := strings.TrimSpace(method.ModulePath)
		if methodModulePath == "" {
			methodModulePath = modulePath
		}
		out = append(out, check.DependencyTypeMethod{
			Name:       strings.TrimSpace(method.Name),
			Receiver:   types.FormatWithTable(table, method.Receiver),
			Signature:  types.FormatSignature(table, method.Signature),
			Variadic:   method.Signature.Variadic,
			FunctionID: strings.TrimSpace(method.FunctionID),
			ModulePath: methodModulePath, DefinitionModule: method.DefinitionModule,
		})
	}
	return out
}

func artifactTypeDecl(artifact ir.Artifact, id string) (types.TypeNode, bool) {
	id = strings.TrimSpace(id)
	key := types.TypeKey{ModulePath: artifact.Module.Path, DeclID: types.DeclID(strings.TrimPrefix(id, "type."))}
	if decl, ok := artifact.TypeTable.Named(key); ok && !decl.Alias {
		return decl, true
	}
	decl, ok := artifact.TypeTable.Node(types.TypeRef{Kind: types.Named, Node: types.TypeID(id)})
	return decl, ok && decl.Kind == types.Named && !decl.Alias && decl.Identity.ModulePath == artifact.Module.Path
}

func artifactTypeFields(artifact ir.Artifact, decl types.TypeNode) []types.Field {
	shape, ok := artifact.TypeTable.Node(artifact.TypeTable.Underlying(types.Ref(decl)))
	if !ok || shape.Kind != types.Struct {
		return nil
	}
	return shape.Fields
}
