package language

import (
	"sort"

	"github.com/d7z-team/mini-go/compiler"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
)

func declarationType(info *check.ProgramInfo, ref types.TypeRef) types.TypeRef {
	for depth := 0; depth <= len(info.TypeTable.Nodes); depth++ {
		ref = info.Relations.ResolveAlias(ref)
		switch ref.Kind {
		case types.Pointer:
			elem, ok := info.Relations.View(ref).Elem()
			if !ok {
				return types.TypeRef{}
			}
			ref = elem
		case types.Instance:
			node, ok := info.TypeTable.Node(ref)
			if !ok {
				return types.TypeRef{}
			}
			ref = node.Base
		default:
			return ref
		}
	}
	return types.TypeRef{}
}

func (e *Engine) TypeDefinition(uri DocumentURI, position Position) []Location {
	occ, ok := e.occurrence(uri, position)
	if !ok || !occ.Type.Valid() {
		return nil
	}
	info := e.snapshot.packages[occ.ModulePath].Checked.Info
	typ := declarationType(info, occ.Type)
	key := typ.Named
	if key.ModulePath == "" {
		node, _ := info.TypeTable.Node(typ)
		key = node.Identity
	}
	if key.ModulePath == "" {
		return nil
	}
	if loc, found := e.snapshot.definition("export|" + e.snapshot.symbolModule(key.ModulePath) + "|" + string(key.DeclID)); found {
		return []Location{loc}
	}
	return nil
}

func (e *Engine) Implementation(uri DocumentURI, position Position) []Location {
	occ, ok := e.occurrence(uri, position)
	if !ok {
		return nil
	}
	current := e.snapshot.packages[occ.ModulePath].Checked
	target := occ.Type
	method := ""
	if sel, ok := current.Info.Selections[occ.Node]; ok && sel.Interface {
		target, method = sel.DeclaringReceiver, sel.Name
	} else {
		for _, file := range current.Program.Files {
			if file.Path != occ.Name.Span.Start.File {
				continue
			}
			for _, decl := range file.Decls {
				if decl.Type == nil {
					continue
				}
				for _, m := range decl.Type.Type.Methods {
					if m.NodeID == occ.Node {
						obj, _ := current.Info.Lookup(current.Info.PackageScope, decl.Type.Name)
						target, method = obj.Type, m.Name
					}
				}
			}
		}
	}
	_, _, typeSet, isInterface := current.Info.Relations.View(target).Interface()
	if !isInterface || typeSet {
		return nil
	}
	var out []Location
	seen := map[Location]bool{}
	for module, pkg := range e.snapshot.packages {
		info := pkg.Checked.Info
		if info == nil || e.snapshot.symbolModule(module) != module {
			continue
		}
		table := types.NewTable(info.TypeTable.Nodes...)
		if table == nil {
			continue
		}
		iface := target
		if info != current.Info {
			iface = table.ImportInterface(current.Info.Relations, target)
		}
		if !iface.Valid() {
			continue
		}
		relations := types.NewRelations(table)
		for _, obj := range info.Objects {
			if obj.Kind != check.ObjectType || obj.Scope != info.PackageScope || obj.Alias || !obj.Type.Valid() {
				continue
			}
			if _, _, _, isInterface := info.Relations.View(obj.Type).Interface(); isInterface {
				continue
			}
			if !relations.Implements(obj.Type, iface).OK {
				ptr := types.TypeNode{ID: types.TypeID("query.pointer." + string(obj.ID)), Kind: types.Pointer, Elem: obj.Type}
				if table.Add(ptr) != nil || !relations.Implements(types.Ref(ptr), iface).OK {
					continue
				}
			}
			key := "export|" + module + "|" + obj.Name
			if method != "" {
				key = ""
				view, members := info.SelectorMembers(obj.Type, method, func(path string) []check.DependencyExport {
					dep := e.snapshot.packages[path].Checked.Info
					if dep == nil {
						return nil
					}
					return compiler.DependencyExports(dep)
				})
				for _, member := range members {
					if member.Name == method && member.Kind == check.SelectionMethod {
						key = e.snapshot.memberKey("method", member.ModulePath, view, member.DeclaringReceiver, method)
						break
					}
				}
			}
			if loc, ok := e.snapshot.definition(key); ok && !seen[loc] {
				seen[loc] = true
				out = append(out, loc)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].URI != out[j].URI {
			return out[i].URI < out[j].URI
		}
		return positionLess(out[i].Range.Start, out[j].Range.Start)
	})
	return out
}

func (e *Engine) Highlights(uri DocumentURI, position Position) []DocumentHighlight {
	locations := e.References(uri, position, true)
	var out []DocumentHighlight
	for _, location := range locations {
		if location.URI == uri {
			out = append(out, DocumentHighlight{Range: location.Range, Kind: 1})
		}
	}
	return out
}
