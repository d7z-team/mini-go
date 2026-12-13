package types

import (
	"strconv"
	"strings"
)

func KindName(kind Kind) string {
	switch kind {
	case Void:
		return "void"
	case Any:
		return "any"
	case Primitive:
		return "primitive"
	case Named:
		return "named"
	case Slice:
		return "slice"
	case Array:
		return "array"
	case Map:
		return "map"
	case Pointer:
		return "pointer"
	case Waitable:
		return "waitable"
	case Function:
		return "function"
	case Tuple:
		return "tuple"
	case Struct:
		return "struct"
	case Interface:
		return "interface"
	case TypeParameter:
		return "type_parameter"
	case Instance:
		return "instance"
	default:
		return "invalid"
	}
}

func PrimitiveName(kind PrimitiveKind) string {
	switch kind {
	case PrimitiveBool:
		return "Bool"
	case PrimitiveString:
		return "String"
	case PrimitiveInt:
		return "Int"
	case PrimitiveInt8:
		return "Int8"
	case PrimitiveInt16:
		return "Int16"
	case PrimitiveInt32:
		return "Int32"
	case PrimitiveInt64:
		return "Int64"
	case PrimitiveUint:
		return "Uint"
	case PrimitiveUint8:
		return "Uint8"
	case PrimitiveUint16:
		return "Uint16"
	case PrimitiveUint32:
		return "Uint32"
	case PrimitiveUint64:
		return "Uint64"
	case PrimitiveUintptr:
		return "Uintptr"
	case PrimitiveFloat32:
		return "Float32"
	case PrimitiveFloat64:
		return "Float64"
	case PrimitiveComplex64:
		return "Complex64"
	case PrimitiveComplex128:
		return "Complex128"
	case PrimitiveError:
		return "Error"
	case PrimitiveFunction:
		return "Function"
	default:
		return ""
	}
}

func Format(ref TypeRef) string {
	return CanonicalFormatter{}.Type(ref)
}

func FormatWithTable(table *TypeTable, ref TypeRef) string {
	if table == nil {
		return CanonicalFormatter{}.Type(ref)
	}
	if table.byID == nil {
		if err := table.rebuildIndexes(); err != nil {
			return CanonicalFormatter{Table: table}.Type(ref)
		}
	}
	table.cache.RLock()
	formatted, ok := table.cache.formatted[ref]
	table.cache.RUnlock()
	if ok {
		return formatted
	}
	formatted = CanonicalFormatter{Table: table}.Type(ref)
	table.cache.Lock()
	table.cache.formatted[ref] = formatted
	table.cache.Unlock()
	return formatted
}

func FormatSignature(table *TypeTable, signature FunctionSignature) string {
	return CanonicalFormatter{Table: table}.Signature(signature)
}

// CanonicalFormatter renders type graphs for compiler and runtime boundaries.
// MapName can qualify or localize names without modifying the shared table.
// ExplicitVoid emits the result marker required by runtime method dispatch.
type CanonicalFormatter struct {
	Table        *TypeTable
	MapName      func(TypeKey) TypeKey
	ExplicitVoid bool
}

func (f CanonicalFormatter) Type(ref TypeRef) string {
	return f.formatRef(ref, make(map[TypeID]bool))
}

func (f CanonicalFormatter) Signature(signature FunctionSignature) string {
	return f.formatSignature(signature, make(map[TypeID]bool))
}

func (f CanonicalFormatter) formatRef(ref TypeRef, seen map[TypeID]bool) string {
	switch ref.Kind {
	case Void:
		return "Void"
	case Any:
		return "Any"
	case Primitive:
		return PrimitiveName(ref.Primitive)
	case Named:
		if f.MapName != nil {
			ref.Named = f.MapName(ref.Named)
		}
		if ref.Named.ModulePath == "" {
			return string(ref.Named.DeclID)
		}
		return ref.Named.ModulePath + "." + string(ref.Named.DeclID)
	}
	if f.Table == nil || ref.Node == "" || seen[ref.Node] {
		return KindName(ref.Kind)
	}
	node, ok := f.Table.Node(ref)
	if !ok {
		return KindName(ref.Kind)
	}
	seen[ref.Node] = true
	defer delete(seen, ref.Node)
	switch node.Kind {
	case Slice:
		return "Slice<" + f.formatRef(node.Elem, seen) + ">"
	case Array:
		if node.Length == UnknownArrayLength {
			return ""
		}
		return "Array<" + strconv.FormatInt(node.Length, 10) + ", " + f.formatRef(node.Elem, seen) + ">"
	case Map:
		return "Map<" + f.formatRef(node.Key, seen) + ", " + f.formatRef(node.Elem, seen) + ">"
	case Pointer:
		return "Ptr<" + f.formatRef(node.Elem, seen) + ">"
	case Waitable:
		prefix := "Waitable<"
		switch node.Direction {
		case ChannelReceive:
			prefix = "ReceiveWaitable<"
		case ChannelSend:
			prefix = "SendWaitable<"
		}
		return prefix + f.formatRef(node.Elem, seen) + ">"
	case Function:
		if node.Signature == nil {
			return "function() Void"
		}
		return f.formatSignature(*node.Signature, seen)
	case Tuple:
		items := make([]string, len(node.Tuple))
		for i, item := range node.Tuple {
			items[i] = f.formatRef(item, seen)
		}
		return "tuple(" + strings.Join(items, ", ") + ")"
	case Struct:
		fields := make([]string, len(node.Fields))
		for i, field := range node.Fields {
			fields[i] = FormatStructField(field, f.formatRef(field.Type, seen))
		}
		return "struct{" + strings.Join(fields, ",") + "}"
	case Interface:
		if node.Name == "comparable" && node.TypeSet && len(node.Terms) == 0 && len(node.Methods) == 0 {
			return "Comparable"
		}
		members := make([]string, 0, len(node.Terms)+len(node.Methods))
		union := make([]string, 0)
		for _, term := range node.Terms {
			member := f.formatRef(term.Type, seen)
			if term.Approx {
				member = "~" + member
			}
			if term.Union {
				union = append(union, member)
			} else {
				members = append(members, member)
			}
		}
		if len(union) != 0 {
			members = append([]string{strings.Join(union, "|")}, members...)
		}
		for _, method := range node.Methods {
			members = append(members, FormatMethodName(method)+":"+f.formatSignature(method.Signature, seen))
		}
		return "interface{" + strings.Join(members, ",") + "}"
	case TypeParameter:
		if node.Name != "" {
			return node.Name
		}
		return KindName(node.Kind)
	case Instance:
		parts := []string{f.formatRef(node.Base, seen)}
		for _, argument := range node.TypeArgs {
			parts = append(parts, f.formatRef(argument, seen))
		}
		return "Instance<" + strings.Join(parts, ", ") + ">"
	default:
		if !emptyTypeKey(node.Identity) {
			return f.formatRef(TypeRef{Kind: Named, Named: node.Identity}, seen)
		}
		return KindName(node.Kind)
	}
}

// FormatStructField encodes field identity at the canonical type text boundary.
func FormatStructField(field Field, typeText string) string {
	name := field.Name
	if field.PackagePath != "" {
		name = field.PackagePath + "." + name
	}
	if field.Embedded {
		name = "embedded " + name
	}
	if field.Tag != "" {
		typeText += " `" + field.Tag.Base64() + "`"
	}
	return name + ":" + typeText
}

// FormatMethodName preserves an unexported method's owner in canonical text.
func FormatMethodName(method Method) string {
	key := methodKey(method)
	if owner, name, qualified := strings.Cut(key, ":"); qualified {
		return owner + "." + name
	}
	return key
}

func (f CanonicalFormatter) formatSignature(signature FunctionSignature, seen map[TypeID]bool) string {
	params := make([]string, len(signature.Params))
	for i, param := range signature.Params {
		params[i] = f.formatRef(param.Type, seen)
		if signature.Variadic && i == len(params)-1 {
			params[i] = "variadic " + params[i]
		}
	}
	results := make([]string, len(signature.Results))
	for i, result := range signature.Results {
		results[i] = f.formatRef(result, seen)
	}
	result := ""
	if len(results) == 0 && f.ExplicitVoid {
		result = " Void"
	} else if len(results) == 1 {
		result = " " + results[0]
	} else if len(results) > 1 {
		result = " tuple(" + strings.Join(results, ", ") + ")"
	}
	return "function(" + strings.Join(params, ", ") + ")" + result
}
