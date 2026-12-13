package types

import (
	"crypto/sha256"
	"encoding/binary"
)

// IdentityDigest indexes structural comparisons. Named types contribute
// declaration identities and aliases contribute the identity of their target.
func (r Relations) IdentityDigest(ref TypeRef) [sha256.Size]byte {
	memo := make(map[TypeRef][sha256.Size]byte)
	active := make(map[TypeRef]bool)
	var digest func(TypeRef) [sha256.Size]byte
	digest = func(current TypeRef) [sha256.Size]byte {
		current = r.aliasTarget(current)
		if result, found := memo[current]; found {
			return result
		}
		if active[current] {
			return [sha256.Size]byte{}
		}
		active[current] = true
		defer delete(active, current)
		data := []byte{byte(current.Kind), byte(current.Primitive)}
		addText := func(text string) {
			data = binary.AppendUvarint(data, uint64(len(text)))
			data = append(data, text...)
		}
		addType := func(child TypeRef) {
			result := digest(child)
			data = append(data, result[:]...)
		}
		addSignature := func(signature *FunctionSignature) {
			if signature == nil {
				data = append(data, 0)
				return
			}
			data = append(data, 1)
			if signature.Variadic {
				data = append(data, 1)
			} else {
				data = append(data, 0)
			}
			data = binary.AppendUvarint(data, uint64(len(signature.Params)))
			for _, param := range signature.Params {
				addType(param.Type)
			}
			data = binary.AppendUvarint(data, uint64(len(signature.Results)))
			for _, result := range signature.Results {
				addType(result)
			}
		}
		switch current.Kind {
		case Named:
			key := r.typeKey(current)
			addText(key.ModulePath)
			addText(string(key.DeclID))
		case TypeParameter:
			addText(string(current.Node))
		default:
			if node, found := r.nodeForRef(current); found {
				switch node.Kind {
				case Slice, Pointer:
					addType(node.Elem)
				case Array:
					data = binary.AppendVarint(data, node.Length)
					addType(node.Elem)
				case Map:
					addType(node.Key)
					addType(node.Elem)
				case Waitable:
					data = append(data, byte(node.Direction))
					addType(node.Elem)
				case Function:
					addSignature(node.Signature)
				case Struct:
					for _, field := range node.Fields {
						addText(field.Name)
						addText(field.PackagePath)
						if !r.ignoreTags {
							addText(string(field.Tag))
						}
						if field.Embedded {
							data = append(data, 1)
						} else {
							data = append(data, 0)
						}
						addType(field.Type)
					}
				case Interface:
					for _, method := range node.Methods {
						addText(methodKey(method))
						addSignature(&method.Signature)
					}
					if node.TypeSet {
						for _, term := range node.Terms {
							var flags byte
							if term.Approx {
								flags |= 1
							}
							if term.Union {
								flags |= 2
							}
							data = append(data, flags)
							addType(term.Type)
						}
					}
				case Tuple, Instance:
					if node.Kind == Instance {
						addType(node.Base)
					}
					for _, child := range node.Tuple {
						addType(child)
					}
					for _, child := range node.TypeArgs {
						addType(child)
					}
				}
			}
		}
		result := sha256.Sum256(data)
		memo[current] = result
		return result
	}
	return digest(ref)
}
