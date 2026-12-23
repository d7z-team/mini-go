package language

import (
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
)

func (e *Engine) DocumentSymbols(uri DocumentURI) []DocumentSymbol {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	var out []DocumentSymbol
	var decls []ast.Decl
	var packageName ast.NameID
	for _, file := range e.snapshot.packages[e.snapshot.analysisModule(document)].Checked.Program.Files {
		if file.Path == document.Identity.Path {
			decls = file.Decls
			packageName = file.PackageID.ID
			break
		}
	}
	for _, occurrence := range e.snapshot.occurrences[uri] {
		if occurrence.Role != ast.NameDefinition || occurrence.Name.Text == "_" || occurrence.Name.ID == packageName {
			continue
		}
		selected, err := document.Index.Range(occurrence.Name.Span.Start.Offset, occurrence.Name.Span.End.Offset)
		if err != nil {
			continue
		}
		detail := typeLabel(e.snapshot.packages[occurrence.ModulePath].Checked.Info, occurrence.Type)
		sym := DocumentSymbol{Name: occurrence.Name.Text, Detail: detail, Kind: e.symbolKind(occurrence), Range: selected, SelectionRange: selected}
		if n := len(out); n > 0 && positionLess(out[n-1].Range.Start, selected.Start) && positionLess(selected.End, out[n-1].Range.End) {
			out[n-1].Children = append(out[n-1].Children, sym)
			continue
		}
		for _, decl := range decls {
			if (decl.Func != nil || decl.Type != nil) && decl.Span.Start.Offset <= occurrence.Name.Span.Start.Offset && occurrence.Name.Span.End.Offset <= decl.Span.End.Offset {
				if span, err := document.Index.Range(decl.Span.Start.Offset, decl.Span.End.Offset); err == nil {
					sym.Range = span
				}
				break
			}
		}
		out = append(out, sym)
	}
	return out
}

func (e *Engine) WorkspaceSymbols(query string) []SymbolInformation {
	query = strings.ToLower(strings.TrimSpace(query))
	var out []SymbolInformation
	for uri, occurrences := range e.snapshot.occurrences {
		if !e.snapshot.IsEditable(uri) {
			continue
		}
		for _, occ := range occurrences {
			if occ.Role != ast.NameDefinition || occ.Key == "" || strings.HasPrefix(occ.Key, "object|") || !strings.Contains(strings.ToLower(occ.Name.Text), query) {
				continue
			}
			if loc, ok := e.snapshot.indexes[occ.ModulePath].definitions[occ.Key]; ok {
				out = append(out, SymbolInformation{Name: occ.Name.Text, Kind: e.symbolKind(occ), Location: loc, ContainerName: e.snapshot.documents[uri].Identity.ModulePath})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (e *Engine) symbolKind(occurrence indexedOccurrence) int {
	if strings.HasPrefix(occurrence.Key, "method|") {
		return 6
	}
	if strings.HasPrefix(occurrence.Key, "field|") {
		return 8
	}
	pkg, ok := e.snapshot.packages[occurrence.ModulePath]
	if !ok {
		return 13
	}
	object, ok := pkg.Checked.Info.Objects[occurrence.Object]
	if !ok {
		return 13
	}
	switch object.Kind {
	case check.ObjectFunc:
		return 12
	case check.ObjectField:
		return 8
	case check.ObjectConst:
		return 14
	case check.ObjectTypeParam:
		return 26
	case check.ObjectType:
		view := pkg.Checked.Info.Relations.View(object.Type)
		if _, _, _, isInterface := view.Interface(); isInterface {
			return 11
		}
		if _, isStruct := view.StructFields(); isStruct {
			return 23
		}
		return 5
	default:
		return 13
	}
}
