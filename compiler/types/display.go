package types

import (
	"strconv"
	"strings"
)

// DisplayType formats a type for diagnostics and editor queries.
func DisplayType(table *TypeTable, ref TypeRef) string {
	return DisplayTypeText(FormatWithTable(table, ref))
}

// DisplayTypeText replaces encoded struct tags in canonical type text with
// quoted Go literals. Only use the result for presentation, never as a key.
func DisplayTypeText(text string) string {
	if !strings.Contains(text, "`") {
		return text
	}
	var out strings.Builder
	rest := text
	for {
		prefix, suffix, found := strings.Cut(rest, "`")
		out.WriteString(prefix)
		if !found {
			return out.String()
		}
		encoded, after, closed := strings.Cut(suffix, "`")
		if !closed {
			return text
		}
		tag, err := decodeByteString(encoded)
		if err != nil {
			return text
		}
		out.WriteString(strconv.Quote(string(tag)))
		rest = after
	}
}

// GoTypeString renders the source-facing spelling of a type.
func GoTypeString(table *TypeTable, ref TypeRef, qualifier func(string) string, qualifyMembers bool) string {
	return goTypeString(table, ref, qualifier, qualifyMembers, make(map[TypeID]bool))
}

func goTypeString(table *TypeTable, ref TypeRef, qualifier func(string) string, qualifyMembers bool, seen map[TypeID]bool) string {
	ref = NewRelations(table).ResolveAlias(ref)
	switch ref.Kind {
	case Void:
		return ""
	case Any:
		return "interface {}"
	case Primitive:
		return primitiveGoName(ref.Primitive)
	case Named:
		name := string(ref.Named.DeclID)
		if table != nil {
			if node, ok := table.Named(ref.Named); ok && node.Name != "" {
				name = node.Name
			}
		}
		if prefix := qualifier(ref.Named.ModulePath); prefix != "" {
			return prefix + "." + name
		}
		return name
	}
	if table == nil || ref.Node == "" || seen[ref.Node] {
		return strings.ToLower(KindName(ref.Kind))
	}
	node, ok := table.Node(ref)
	if !ok {
		return strings.ToLower(KindName(ref.Kind))
	}
	seen[ref.Node] = true
	defer delete(seen, ref.Node)
	render := func(child TypeRef) string {
		return goTypeString(table, child, qualifier, qualifyMembers, seen)
	}
	switch node.Kind {
	case Slice:
		return "[]" + render(node.Elem)
	case Array:
		return "[" + strconv.FormatInt(node.Length, 10) + "]" + render(node.Elem)
	case Map:
		return "map[" + render(node.Key) + "]" + render(node.Elem)
	case Pointer:
		return "*" + render(node.Elem)
	case Waitable:
		prefix := "chan "
		switch node.Direction {
		case ChannelReceive:
			prefix = "<-chan "
		case ChannelSend:
			prefix = "chan<- "
		}
		element := render(node.Elem)
		if node.Direction == ChannelBoth && strings.HasPrefix(element, "<-chan ") {
			element = "(" + element + ")"
		}
		return prefix + element
	case Function:
		if node.Signature == nil {
			return "func()"
		}
		return goFunctionString(*node.Signature, render)
	case Struct:
		if len(node.Fields) == 0 {
			return "struct {}"
		}
		fields := make([]string, 0, len(node.Fields))
		for _, field := range node.Fields {
			fieldType := render(field.Type)
			text := fieldType
			if !field.Embedded {
				name := field.Name
				if qualifyMembers && field.PackagePath != "" {
					if owner := qualifier(field.PackagePath); owner != "" {
						name = owner + "." + name
					}
				}
				text = name + " " + fieldType
			}
			if field.Tag != "" {
				text += " " + strconv.Quote(string(field.Tag))
			}
			fields = append(fields, text)
		}
		return "struct { " + strings.Join(fields, "; ") + " }"
	case Interface:
		members := make([]string, 0, len(node.Terms)+len(node.Methods))
		if node.TypeSet {
			for _, term := range node.Terms {
				text := render(term.Type)
				if term.Approx {
					text = "~" + text
				}
				members = append(members, text)
			}
		}
		for _, method := range node.Methods {
			signature := goFunctionString(method.Signature, render)
			name := method.Name
			if qualifyMembers {
				if owner := qualifier(method.ModulePath); owner != "" {
					name = owner + "." + name
				}
			}
			members = append(members, name+strings.TrimPrefix(signature, "func"))
		}
		if len(members) == 0 {
			return "interface {}"
		}
		return "interface { " + strings.Join(members, "; ") + " }"
	case Instance:
		arguments := make([]string, len(node.TypeArgs))
		for i, argument := range node.TypeArgs {
			arguments[i] = render(argument)
		}
		return render(node.Base) + "[" + strings.Join(arguments, ",") + "]"
	default:
		return strings.ToLower(KindName(node.Kind))
	}
}

func goFunctionString(signature FunctionSignature, render func(TypeRef) string) string {
	params := make([]string, len(signature.Params))
	for i, param := range signature.Params {
		params[i] = render(param.Type)
		if signature.Variadic && i == len(params)-1 {
			params[i] = "..." + strings.TrimPrefix(params[i], "[]")
		}
	}
	results := make([]string, len(signature.Results))
	for i, result := range signature.Results {
		results[i] = render(result)
	}
	out := "func(" + strings.Join(params, ", ") + ")"
	if len(results) == 1 {
		return out + " " + results[0]
	}
	if len(results) > 1 {
		return out + " (" + strings.Join(results, ", ") + ")"
	}
	return out
}

func primitiveGoName(kind PrimitiveKind) string {
	name := PrimitiveName(kind)
	switch kind {
	case PrimitiveError:
		return "error"
	case PrimitiveFunction:
		return "func"
	default:
		return strings.ToLower(name)
	}
}
