package specialize

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
)

func genericCalleeName(expr ast.Expression) string {
	if expr.Kind == ast.ExprIdent {
		return expr.Name
	}
	if expr.Kind == ast.ExprSelector && expr.Operand != nil && expr.Operand.Kind == ast.ExprIdent {
		return expr.Operand.Name + "." + expr.Field
	}
	return ""
}

// genericUseName resolves source names before template lookup. In imported
// bodies the checked package references have already been qualified.
func (s *genericSpecializer) genericUseName(expr ast.Expression) string {
	if (expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprIndexList) && expr.Operand != nil {
		expr = *expr.Operand
	}
	switch expr.Kind {
	case ast.ExprIdent:
		if s.activeAlias != "" {
			return ""
		}
		object := s.info.Objects[s.info.Uses[expr.NodeID]]
		if object.Scope != s.info.PackageScope || object.Kind != check.ObjectFunc && object.Kind != check.ObjectType {
			return ""
		}
	case ast.ExprSelector:
		if expr.Operand == nil || expr.Operand.Kind != ast.ExprIdent || s.importPaths[expr.Operand.Name] == "" {
			return ""
		}
	default:
		return ""
	}
	return genericCalleeName(expr)
}

func specializationName(name, key string) string {
	sum := sha256.Sum256([]byte(key))
	return "generic_" + sanitizeGenericName(name) + "_" + hex.EncodeToString(sum[:6])
}

func generatedImportName(path string) string {
	return specializationName(path, "import:"+path+"[]")
}

// Resolve once per argument. Constraint checks and reflection names must use
// exactly the type that contributed to the specialization key.
func (s *genericSpecializer) resolveTypeArguments(args []ast.TypeExpr) ([]types.TypeRef, []string) {
	refs := make([]types.TypeRef, len(args))
	relations := types.NewRelations(s.identityTypes)
	parts := make([]string, len(args))
	for i := range args {
		ref := s.specializationType(args[i])
		refs[i] = ref
		if ref.Valid() {
			key := relations.IdentityDigest(ref)
			parts[i] = hex.EncodeToString(key[:])
		} else {
			parts[i] = genericTypeText(args[i])
		}
	}
	return refs, parts
}

func (s *genericSpecializer) specializationType(typ ast.TypeExpr) types.TypeRef {
	module := s.info.ModulePath
	if s.activeAlias != "" {
		module = s.importPaths[s.activeAlias]
	}
	if typ.Kind == ast.TypeName {
		if instance, ok := s.typeInstances[typ.Name]; ok && instance.ref.Valid() {
			return instance.ref
		}
		if s.activeAlias == "" {
			object := s.info.Objects[s.info.Uses[typ.NodeID]]
			if object.Kind == check.ObjectType && object.Name == typ.Name {
				return object.Type
			}
		}
		// Template-owned names have already been qualified by rewriteType.
		// Unqualified arguments still refer to the caller's package.
		if object, ok := s.info.Lookup(s.info.PackageScope, typ.Name); ok && object.Kind == check.ObjectType {
			return object.Type
		}
		name := canonicalGenericTypeName(typ.Name)
		if prefix, member, split := strings.Cut(name, "."); split && s.importPaths[prefix] != "" {
			name = s.importPaths[prefix] + "." + member
		}
		if name == "comparable" {
			name = "Comparable"
		}
		ref, _ := types.NewParser(s.info.ModulePath, s.identityTypes).Parse(name)
		if ref.Kind == types.Named {
			if node, found := s.identityTypes.Named(ref.Named); found {
				ref = types.Ref(node)
			}
		}
		return ref
	}
	child := func(expr *ast.TypeExpr) types.TypeRef {
		if expr == nil {
			return types.TypeRef{}
		}
		return s.specializationType(*expr)
	}
	signature := func(params, results []ast.Field) types.FunctionSignature {
		var result types.FunctionSignature
		for _, param := range params {
			result.Params = append(result.Params, types.TypeParam{Type: s.specializationType(param.Type)})
			result.Variadic = param.Variadic
		}
		for _, field := range results {
			result.Results = append(result.Results, s.specializationType(field.Type))
		}
		return result
	}
	var node types.TypeNode
	switch typ.Kind {
	case ast.TypePointer:
		node.Kind, node.Elem = types.Pointer, child(typ.Elem)
	case ast.TypeSlice:
		node.Kind, node.Elem = types.Slice, child(typ.Elem)
	case ast.TypeArray:
		if typ.Len == nil {
			return types.TypeRef{}
		}
		length, known := s.info.ArrayLengths[typ.Len.NodeID]
		if !known || s.activeAlias != "" {
			var err error
			length, err = strconv.ParseInt(typ.Len.Literal, 0, 64)
			if err != nil {
				return types.TypeRef{}
			}
		}
		node.Kind, node.Elem, node.Length = types.Array, child(typ.Elem), length
	case ast.TypeChan:
		node.Kind, node.Elem, node.Direction = types.Waitable, child(typ.Elem), types.ChannelBoth
		switch typ.Direction {
		case "recv":
			node.Direction = types.ChannelReceive
		case "send":
			node.Direction = types.ChannelSend
		}
	case ast.TypeMap:
		node.Kind, node.Key, node.Elem = types.Map, child(typ.Key), child(typ.Elem)
	case ast.TypeFunc:
		node.Kind = types.Function
		sig := signature(typ.Params, typ.Results)
		node.Signature = &sig
	case ast.TypeStruct:
		node.Kind = types.Struct
		for _, field := range typ.Fields {
			name := field.StructName()
			owner := field.PackagePath
			if owner == "" && !token.IsExportedName(name) {
				owner = module
			}
			node.Fields = append(node.Fields, types.Field{Name: name, Type: s.specializationType(field.Type), Tag: field.Tag, Embedded: field.Name == "", PackagePath: owner})
		}
	case ast.TypeInterface:
		node.Kind = types.Interface
		for _, method := range typ.Methods {
			entry := types.Method{Name: method.Name, Signature: signature(method.Params, method.Results)}
			if !token.IsExportedName(method.Name) {
				entry.ModulePath = module
				if method.DefinitionModule != "" {
					entry.ModulePath = method.DefinitionModule
				}
			}
			node.Methods = append(node.Methods, entry)
		}
		for _, embed := range typ.Embeds {
			ref := s.specializationType(embed)
			if !ref.Valid() {
				return types.TypeRef{}
			}
			if ref.Kind == types.Any {
				continue
			}
			node.Terms = append(node.Terms, types.TypeTerm{Type: ref})
			if embedded, ok := s.identityTypes.IsInterface(ref); ok {
				node.Methods = append(node.Methods, embedded.Methods...)
				node.TypeSet = node.TypeSet || embedded.TypeSet
			} else {
				node.TypeSet = true
			}
		}
		for _, term := range typ.Terms {
			ref := s.specializationType(term.Type)
			if !ref.Valid() {
				return types.TypeRef{}
			}
			node.Terms = append(node.Terms, types.TypeTerm{Type: ref, Approx: term.Approx, Union: len(typ.Terms) > 1})
			node.TypeSet = true
		}
		if len(node.Methods) == 0 && !node.TypeSet {
			return types.AnyType()
		}
		node.Methods, _ = s.identityTypes.NormalizeInterfaceMethods(node.Methods)
	default:
		return types.TypeRef{}
	}
	node.ID = types.TypeID("specialization.argument." + strconv.Itoa(len(s.identityTypes.Nodes)))
	if err := s.identityTypes.Add(node); err != nil {
		return types.TypeRef{}
	}
	return types.Ref(node)
}

func genericTypeText(typ ast.TypeExpr) string {
	switch typ.Kind {
	case ast.TypeName:
		return canonicalGenericTypeName(typ.Name)
	case ast.TypePointer:
		if typ.Elem != nil {
			return "Ptr<" + genericTypeText(*typ.Elem) + ">"
		}
	case ast.TypeSlice:
		if typ.Elem != nil {
			return "Slice<" + genericTypeText(*typ.Elem) + ">"
		}
	case ast.TypeMap:
		if typ.Key != nil && typ.Elem != nil {
			return "Map<" + genericTypeText(*typ.Key) + ", " + genericTypeText(*typ.Elem) + ">"
		}
	case ast.TypeArray:
		if typ.Elem != nil {
			length := genericArrayLength(typ)
			if typ.LenInfer {
				length = "..."
			}
			return "Array<" + length + ", " + genericTypeText(*typ.Elem) + ">"
		}
	case ast.TypeChan:
		if typ.Elem != nil {
			prefix := "Waitable<"
			switch typ.Direction {
			case "recv":
				prefix = "ReceiveWaitable<"
			case "send":
				prefix = "SendWaitable<"
			}
			return prefix + genericTypeText(*typ.Elem) + ">"
		}
	case ast.TypeFunc:
		params := make([]string, len(typ.Params))
		for i := range typ.Params {
			params[i] = genericTypeText(typ.Params[i].Type)
			if typ.Params[i].Variadic {
				params[i] = "variadic " + params[i]
			}
		}
		results := make([]string, len(typ.Results))
		for i := range typ.Results {
			results[i] = genericTypeText(typ.Results[i].Type)
		}
		return "function(" + strings.Join(params, ", ") + ") (" + strings.Join(results, ", ") + ")"
	case ast.TypeStruct:
		fields := make([]string, len(typ.Fields))
		for i := range typ.Fields {
			field := typ.Fields[i]
			name := field.Name
			if name == "" {
				name = "embedded " + field.StructName()
			}
			fields[i] = name + ":" + genericTypeText(field.Type) + ":" + strconv.Quote(string(field.Tag))
		}
		return "struct{" + strings.Join(fields, ",") + "}"
	case ast.TypeInterface:
		members := make([]string, 0, len(typ.Embeds)+len(typ.Terms)+len(typ.Methods))
		for i := range typ.Embeds {
			members = append(members, genericTypeText(typ.Embeds[i]))
		}
		for i := range typ.Terms {
			term := genericTypeText(typ.Terms[i].Type)
			if typ.Terms[i].Approx {
				term = "~" + term
			}
			members = append(members, term)
		}
		for i := range typ.Methods {
			members = append(members, typ.Methods[i].Name+":"+genericTypeText(ast.TypeExpr{Kind: ast.TypeFunc, Params: typ.Methods[i].Params, Results: typ.Methods[i].Results}))
		}
		if len(members) == 0 {
			return "Any"
		}
		sort.Strings(members)
		return "interface{" + strings.Join(members, ",") + "}"
	case ast.TypeInstance:
		if typ.Base != nil {
			parts := make([]string, len(typ.TypeArgs))
			for i := range typ.TypeArgs {
				parts[i] = genericTypeText(typ.TypeArgs[i])
			}
			return genericTypeText(*typ.Base) + "[" + strings.Join(parts, ",") + "]"
		}
	}
	if typ.Name != "" {
		return typ.Name
	}
	return string(typ.Kind)
}

func sanitizeGenericName(name string) string {
	var builder strings.Builder
	for _, ch := range name {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' {
			builder.WriteRune(ch)
		} else {
			builder.WriteByte('_')
		}
	}
	return builder.String()
}

func canonicalGenericTypeName(name string) string {
	if canonical, ok := check.PredeclaredTypeName(name); ok {
		return canonical
	}
	return name
}

func (s *genericSpecializer) addDiagnostic(code, message string, span source.Span) {
	s.diagnostics.Add(source.Diagnostic{Code: source.DiagnosticCode(code), Severity: source.SeverityError, Message: message, Primary: span})
}
