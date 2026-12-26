// Package analysis projects checked source facts for developer tools.
package analysis

import (
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
)

type SymbolKey struct {
	ModulePath string
	Kind       check.ObjectKind
	Name       string
	Receiver   string
}

func (k SymbolKey) Valid() bool { return k.ModulePath != "" && k.Name != "" }

type Occurrence struct {
	Name     ast.Identifier
	Node     ast.NodeID
	Role     ast.NameRole
	Object   check.ObjectID
	Symbol   SymbolKey
	Type     types.TypeRef
	TypeText string
}

type Package struct {
	Checked     check.CheckedProgram
	Documents   []parser.Document
	Occurrences []Occurrence
	Diagnostics []source.Diagnostic
}

type PublicAPI struct {
	ModulePath   string              `json:"module_path"`
	Package      string              `json:"package"`
	Declarations []PublicDeclaration `json:"declarations"`
}

type PublicDeclaration struct {
	Kind       string        `json:"kind"`
	Name       string        `json:"name"`
	Type       string        `json:"type"`
	Alias      bool          `json:"alias,omitempty"`
	Untyped    bool          `json:"untyped,omitempty"`
	Exact      string        `json:"exact,omitempty"`
	Fields     []PublicField `json:"fields,omitempty"`
	Methods    []PublicField `json:"methods,omitempty"`
	TypeParams []PublicField `json:"type_params,omitempty"`
}

type PublicField struct {
	Name       string           `json:"name,omitempty"`
	Type       string           `json:"type"`
	Tag        types.ByteString `json:"tag,omitempty"`
	Embedded   bool             `json:"embedded,omitempty"`
	Variadic   bool             `json:"variadic,omitempty"`
	TypeParams []PublicField    `json:"type_params,omitempty"`
}

// ProjectPublicAPI returns the deterministic exported declaration surface of
// one semantically checked package.
func ProjectPublicAPI(source Package) PublicAPI {
	info := source.Checked.Info
	out := PublicAPI{ModulePath: info.ModulePath, Package: info.Package}
	scope := info.Scopes[info.PackageScope]
	if scope == nil {
		return out
	}
	for _, objectID := range scope.Objects {
		object := info.Objects[objectID]
		if !object.Exported || !token.IsExportedName(object.Name) {
			continue
		}
		decl := PublicDeclaration{Name: object.Name, Type: types.FormatWithTable(info.TypeTable, object.Type), Alias: object.Alias, Untyped: object.Untyped}
		switch object.Kind {
		case check.ObjectConst:
			decl.Kind = "const"
			if value, ok := info.ConstObjects[object.ID]; ok {
				decl.Exact = value.ExactText()
			}
		case check.ObjectVar:
			decl.Kind = "var"
		case check.ObjectFunc:
			decl.Kind = "func"
		case check.ObjectType:
			decl.Kind = "type"
			_, ok := info.TypeTable.Node(object.Type)
			if !ok {
				_, ok = info.TypeTable.Named(object.Type.Named)
			}
			if ok {
				shape := info.TypeTable.Underlying(object.Type)
				if underlying, found := info.TypeTable.Node(shape); found {
					for _, field := range underlying.Fields {
						if token.IsExportedName(field.Name) {
							decl.Fields = append(decl.Fields, PublicField{Name: field.Name, Type: types.FormatWithTable(info.TypeTable, field.Type), Tag: field.Tag, Embedded: field.Embedded})
						}
					}
				}
				for _, method := range info.Relations.APIMethodSet(object.Type) {
					if token.IsExportedName(method.Name) {
						decl.Methods = append(decl.Methods, PublicField{Name: method.Name, Type: types.FormatSignature(info.TypeTable, method.Signature), Variadic: method.Signature.Variadic})
					}
				}
				for _, generic := range info.GenericMethods {
					receiver := generic.Method.Receiver
					if receiver.Kind == types.Pointer {
						receiver, _ = info.Relations.View(receiver).Elem()
					}
					if instance, found := info.TypeTable.Node(receiver); found && instance.Kind == types.Instance {
						receiver = instance.Base
					}
					if !token.IsExportedName(generic.Method.Name) || !info.Relations.Identical(receiver, object.Type).OK {
						continue
					}
					method := PublicField{Name: generic.Method.Name, Type: types.FormatSignature(info.TypeTable, generic.Method.Signature), Variadic: generic.Method.Signature.Variadic}
					for _, id := range info.GenericDecls[generic.Object] {
						param := info.Objects[id]
						constraint, _ := info.Relations.View(param.Type).Constraint()
						method.TypeParams = append(method.TypeParams, PublicField{Name: param.Name, Type: types.FormatWithTable(info.TypeTable, constraint)})
					}
					decl.Methods = append(decl.Methods, method)
				}
			}
		default:
			continue
		}
		for _, paramID := range info.GenericDecls[object.ID] {
			param, ok := info.Objects[paramID]
			if !ok {
				continue
			}
			constraint := types.AnyType()
			if node, found := info.TypeTable.Node(param.Type); found && node.Constraint.Valid() {
				constraint = node.Constraint
			}
			decl.TypeParams = append(decl.TypeParams, PublicField{Name: param.Name, Type: types.FormatWithTable(info.TypeTable, constraint)})
		}
		sort.Slice(decl.Methods, func(i, j int) bool { return decl.Methods[i].Name < decl.Methods[j].Name })
		out.Declarations = append(out.Declarations, decl)
	}
	sort.Slice(out.Declarations, func(i, j int) bool {
		if out.Declarations[i].Name != out.Declarations[j].Name {
			return out.Declarations[i].Name < out.Declarations[j].Name
		}
		return out.Declarations[i].Kind < out.Declarations[j].Kind
	})
	return out
}

func CheckProgram(program ast.Program, options check.AnalyzeOptions) Package {
	checked := check.WithOptions(program, options)
	return Package{Checked: checked, Diagnostics: append([]source.Diagnostic(nil), checked.Info.Diagnostics...)}
}

// Index projects tooling occurrences from an already checked package without
// repeating scanner, parser, or semantic analysis.
func Index(source Package) Package {
	source.Occurrences = nil
	checked := source.Checked
	check.BindSourceNames(checked.Program, checked.Info)
	for _, name := range ast.Names(checked.Program) {
		occurrence := Occurrence{Name: name.Name, Node: name.Node, Role: name.Role}
		if objectID := checked.Info.NameDefs[name.Name.ID]; objectID != "" {
			occurrence.Object = objectID
		} else if objectID := checked.Info.NameUses[name.Name.ID]; objectID != "" {
			occurrence.Object = objectID
		}
		if object, ok := checked.Info.Objects[occurrence.Object]; ok {
			occurrence.Type = object.Type
			occurrence.Symbol = objectSymbol(checked.Info.ModulePath, object)
		}
		if selection, ok := checked.Info.Selections[name.Node]; ok {
			occurrence.Type = selection.Type
			if selection.Object != "" {
				occurrence.Object = selection.Object
			}
			if selection.ModulePath != "" && selection.Name != "" {
				occurrence.Symbol = SymbolKey{ModulePath: selection.ModulePath, Name: selection.Name}
			}
		}
		if !occurrence.Type.Valid() {
			if expr, ok := checked.Info.Exprs[name.Node]; ok {
				occurrence.Type = expr.Type
			}
			if typ, ok := checked.Info.Types[name.Node]; ok && !occurrence.Type.Valid() {
				occurrence.Type = typ.Type
			}
		}
		if occurrence.Type.Valid() {
			occurrence.TypeText = types.DisplayType(checked.Info.TypeTable, occurrence.Type)
		}
		if parameters := checked.Info.GenericDecls[occurrence.Object]; len(parameters) != 0 {
			var params []string
			for _, id := range parameters {
				param := checked.Info.Objects[id]
				constraint, _ := checked.Info.Relations.View(param.Type).Constraint()
				params = append(params, param.Name+" "+types.DisplayType(checked.Info.TypeTable, constraint))
			}
			occurrence.TypeText = "[" + strings.Join(params, ", ") + "] " + occurrence.TypeText
		}
		source.Occurrences = append(source.Occurrences, occurrence)
	}
	sort.SliceStable(source.Occurrences, func(i, j int) bool {
		left, right := source.Occurrences[i].Name.Span, source.Occurrences[j].Name.Span
		if left.Start.File != right.Start.File {
			return left.Start.File < right.Start.File
		}
		if left.Start.Offset != right.Start.Offset {
			return left.Start.Offset < right.Start.Offset
		}
		return source.Occurrences[i].Name.ID < source.Occurrences[j].Name.ID
	})
	return source
}

func objectSymbol(modulePath string, object check.Object) SymbolKey {
	owner := strings.TrimSpace(object.ModulePath)
	if owner == "" {
		owner = modulePath
	}
	name := object.Name
	if object.ExportName != "" {
		name = object.ExportName
	}
	return SymbolKey{ModulePath: owner, Kind: object.Kind, Name: name}
}
