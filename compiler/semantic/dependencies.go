package semantic

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

// DependencyExport is the compiler-only source semantics view of an imported
// package export. Canonical text is restricted to this artifact boundary.
type DependencyExport struct {
	Instruction *bytecode.InstructionContract `json:"instruction,omitempty"`
	// RequiredOps is nil for ordinary functions and non-nil for assembly functions, even when empty.
	RequiredOps    []string `json:"required_ops"`
	ModulePath     string
	Name           string
	ID             string
	Kind           ObjectKind
	Type           string
	Underlying     string
	InstanceModule string
	DisplayName    string
	Value          json.RawMessage
	Fields         []DependencyTypeField
	Methods        []DependencyTypeMethod
	Variadic       bool
	Untyped        bool
	TypeParams     []DependencyTypeParameter

	// Decoded facts belong to one analyzer's dependency snapshot.
	constantValue *constant.Value
}

type DependencyTypeField struct {
	Name        string
	Type        string
	Variadic    bool
	Tag         types.ByteString
	Embedded    bool
	PackagePath string
}

type DependencyTypeMethod struct {
	Name             string
	Receiver         string
	Signature        string
	Variadic         bool
	FunctionID       string
	ModulePath       string
	DefinitionModule string
	TypeParams       []DependencyTypeParameter
}

type DependencyTypeParameter struct {
	Name       string
	Binding    string
	Constraint string
}

// DependencyPackage describes a resolved package, including one with no exports.
// Members may include private type metadata needed to describe public APIs;
// source lookup independently enforces exported-name visibility.
type DependencyPackage struct {
	ModulePath string
	Package    string
	Members    []DependencyExport
}

type AnalyzeOptions struct {
	Limits       ast.Limits
	Dependencies []DependencyPackage
}

func (a *analyzer) importedMember(modulePath, qualifier, name string, span source.Span) (DependencyExport, bool) {
	if _, resolved := a.dependencies[modulePath]; !resolved {
		return DependencyExport{}, false // The import declaration owns this diagnostic.
	}
	code := "semantic.import.member.missing"
	if !isExported(name) && modulePath != a.definitionModule {
		code = "semantic.import.member.unexported"
	} else if member, ok := a.dependency(modulePath, name); ok {
		return member, true
	}
	a.addDiagnostic(code, fmt.Sprintf("%s.%s: package %q has no accessible member %q", qualifier, name, modulePath, name), span)
	return DependencyExport{}, false
}

func (a *analyzer) loadDependencies(dependencies []DependencyPackage) {
	a.packageNames = make(map[string]string, len(dependencies))
	var instructions []DependencyExport
	for _, dependency := range dependencies {
		path := strings.TrimSpace(dependency.ModulePath)
		if path == "" {
			continue
		}
		a.packageNames[path] = dependency.Package
		members := a.dependencies[path]
		if members == nil {
			members = make(map[string]DependencyExport, len(dependency.Members))
			a.dependencies[path] = members
		}
		for _, export := range dependency.Members {
			export.ModulePath = path
			export.Name = strings.TrimSpace(export.Name)
			if export.Name == "" {
				continue
			}
			if export.Kind == ObjectInstruction {
				instructions = append(instructions, export)
				continue
			}
			if !export.Kind.dependencyKind() {
				a.addDiagnostic("semantic.dependency.kind", "dependency export has invalid kind", source.Span{})
				continue
			}
			export.constantValue = nil
			members[export.Name] = export
			if export.Kind != ObjectType {
				continue
			}
			key := types.TypeKey{ModulePath: export.ModulePath, DeclID: types.DeclID(export.Name)}
			if _, exists := a.info.TypeTable.Named(key); exists {
				continue
			}
			_ = a.info.TypeTable.Add(types.TypeNode{
				ID:   types.TypeID("dependency." + export.ModulePath + "." + export.Name),
				Kind: types.Named, Identity: key, InstanceModule: export.InstanceModule, Name: export.DisplayName,
			})
		}
	}
	var genericExports []DependencyExport
	for _, modulePath := range slices.Sorted(maps.Keys(a.dependencies)) {
		module := a.dependencies[modulePath]
		for _, name := range slices.Sorted(maps.Keys(module)) {
			export := module[name]
			if len(export.TypeParams) != 0 {
				genericExports = append(genericExports, export)
			}
			if export.Kind != ObjectType {
				continue
			}
			key := types.TypeKey{ModulePath: modulePath, DeclID: types.DeclID(export.Name)}
			node, ok := a.info.TypeTable.Named(key)
			if !ok {
				continue
			}
			parser := a.dependencyParser(export)
			self := modulePath + "." + export.Name
			if target := parseDependencyType(parser, export.Type); target.Valid() && strings.TrimSpace(export.Type) != self {
				node.Alias = true
				node.AliasTarget = target
			} else if underlying := parseDependencyType(parser, export.Underlying); underlying.Valid() {
				node.Underlying = underlying
			}
			for _, field := range export.Fields {
				fieldType := parseDependencyType(parser, field.Type)
				if fieldType.Valid() {
					node.Fields = append(node.Fields, types.Field{
						Name: strings.TrimSpace(field.Name), Type: fieldType, PackagePath: field.PackagePath,
						Tag: field.Tag, Embedded: field.Embedded,
					})
				}
			}
			for _, method := range export.Methods {
				methodParser := a.dependencyParser(export)
				objectID := ObjectID("dependency.method." + modulePath + "." + export.Name + "." + method.Name)
				if len(method.TypeParams) != 0 {
					if methodParser.Bindings == nil {
						methodParser.Bindings = make(map[string]types.TypeRef)
					}
					for _, param := range method.TypeParams {
						id := types.TypeID(string(objectID) + "." + param.Name)
						ref := types.TypeRef{Kind: types.TypeParameter, Node: id}
						_ = a.info.TypeTable.Add(types.TypeNode{ID: id, Kind: types.TypeParameter, Name: param.Name, Constraint: types.AnyType()})
						methodParser.Bindings[param.Binding] = ref
						paramID := ObjectID(id)
						a.info.Objects[paramID] = Object{ID: paramID, Kind: ObjectTypeParam, Name: param.Name, Type: ref}
						a.info.GenericDecls[objectID] = append(a.info.GenericDecls[objectID], paramID)
					}
					for _, param := range method.TypeParams {
						node, _ := a.info.TypeTable.Node(methodParser.Bindings[param.Binding])
						if constraint := parseDependencyType(methodParser, param.Constraint); constraint.Valid() {
							node.Constraint = constraint
							_ = a.info.TypeTable.Replace(node)
						}
					}
				}
				methodType := parseDependencyType(methodParser, method.Signature)
				signature, ok := a.info.TypeTable.IsFunction(methodType)
				if !ok {
					continue
				}
				signature.Variadic = signature.Variadic || method.Variadic
				resolved := types.Method{
					Name: strings.TrimSpace(method.Name), Receiver: parseDependencyType(methodParser, method.Receiver),
					Signature: signature, FunctionID: strings.TrimSpace(method.FunctionID),
					ModulePath: firstNonEmpty(method.ModulePath, modulePath), DefinitionModule: method.DefinitionModule,
				}
				if len(method.TypeParams) != 0 || len(export.TypeParams) != 0 {
					a.info.Objects[objectID] = Object{ID: objectID, Kind: ObjectFunc, Name: method.Name, Type: methodType, ModulePath: modulePath, Exported: isExported(method.Name)}
					a.info.GenericMethods = append(a.info.GenericMethods, GenericMethod{Method: resolved, Object: objectID})
				} else {
					node.Methods = append(node.Methods, resolved)
				}
			}
			_ = a.info.TypeTable.Replace(node)
		}
	}
	for _, export := range genericExports {
		parser := a.dependencyParser(export)
		for _, param := range export.TypeParams {
			node, _ := a.info.TypeTable.Node(parser.Bindings[param.Binding])
			if constraint := parseDependencyType(parser, param.Constraint); constraint.Valid() {
				node.Constraint = constraint
				_ = a.info.TypeTable.Replace(node)
			}
		}
	}
	// Resolve instruction signatures after all named types and constraints.
	for _, export := range instructions {
		if export.Instruction == nil {
			continue
		}
		sig, ok := a.info.TypeTable.IsFunction(a.dependencyType(export))
		if !ok || len(sig.Params) != len(export.Instruction.Inputs) {
			continue
		}
		c := export.Instruction.Clone()
		for i, param := range sig.Params {
			c.Inputs[i].Type = param.Type
		}
		c.Outputs = sig.Results
		a.info.Instructions[export.ModulePath+"#"+export.Name] = c
	}
}

func parseDependencyType(parser *types.Parser, text string) types.TypeRef {
	text = strings.TrimSpace(text)
	if text == "" {
		return types.TypeRef{}
	}
	ref, err := parser.Parse(text)
	if err != nil {
		return types.TypeRef{}
	}
	return ref
}

func (a *analyzer) dependency(modulePath, name string) (DependencyExport, bool) {
	module := a.dependencies[strings.TrimSpace(modulePath)]
	if len(module) == 0 {
		return DependencyExport{}, false
	}
	export, ok := module[strings.TrimSpace(name)]
	return export, ok
}

func (a *analyzer) dependencyParser(export DependencyExport) *types.Parser {
	parser := types.NewParser(export.ModulePath, a.info.TypeTable)
	if len(export.TypeParams) != 0 {
		parser.Bindings = make(map[string]types.TypeRef, len(export.TypeParams))
		for _, param := range export.TypeParams {
			id := types.TypeID("dependency.parameter." + export.ModulePath + "." + export.Name + "." + param.Name)
			ref := types.TypeRef{Kind: types.TypeParameter, Node: id}
			if _, exists := a.info.TypeTable.Node(ref); !exists {
				_ = a.info.TypeTable.Add(types.TypeNode{ID: id, Kind: types.TypeParameter, Name: param.Name, Constraint: types.AnyType()})
			}
			parser.Bindings[param.Binding] = ref
		}
	}
	return parser
}

func (a *analyzer) dependencyParameters(export DependencyExport) []types.TypeRef {
	if len(export.TypeParams) == 0 {
		return nil
	}
	parser := a.dependencyParser(export)
	params := make([]types.TypeRef, len(export.TypeParams))
	for i, param := range export.TypeParams {
		params[i] = parser.Bindings[param.Binding]
	}
	return params
}

func (a *analyzer) dependencyType(export DependencyExport) types.TypeRef {
	if export.Kind == ObjectType {
		if node, ok := a.info.TypeTable.Named(types.TypeKey{ModulePath: export.ModulePath, DeclID: types.DeclID(export.Name)}); ok {
			return types.TypeRef{Kind: types.Named, Node: node.ID, Named: node.Identity}
		}
	}
	return parseDependencyType(a.dependencyParser(export), export.Type)
}
