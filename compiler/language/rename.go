package language

import (
	"errors"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/scanner"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func (e *Engine) renameTarget(uri DocumentURI, position Position) (indexedOccurrence, []Location, error) {
	occ, ok := e.occurrence(uri, position)
	def, found := e.snapshot.definition(occ.Key)
	if !ok || !found || !e.snapshot.IsEditable(uri) || !e.snapshot.IsEditable(def.URI) || occ.Name.Text == "_" {
		return indexedOccurrence{}, nil, errors.New("symbol has no editable declaration")
	}
	decl, ok := e.occurrence(def.URI, def.Range.Start)
	if !ok || decl.Role == ast.NameImport || e.snapshot.packages[decl.ModulePath].Checked.Info.Objects[decl.Object].Kind == check.ObjectImport {
		return indexedOccurrence{}, nil, errors.New("symbol cannot be renamed")
	}
	refs := e.snapshot.references(occ.Key)
	for _, ref := range refs {
		if !e.snapshot.IsEditable(ref.URI) {
			return indexedOccurrence{}, nil, errors.New("rename would edit a read-only dependency")
		}
	}
	return decl, refs, nil
}

func (e *Engine) PrepareRename(uri DocumentURI, position Position) (*Range, error) {
	_, refs, err := e.renameTarget(uri, position)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if ref.URI == uri && !positionLess(position, ref.Range.Start) && positionLess(position, ref.Range.End) {
			return &ref.Range, nil
		}
	}
	return nil, errors.New("no symbol at position")
}

func (e *Engine) Rename(uri DocumentURI, position Position, newName string) (WorkspaceEdit, error) {
	scanned := scanner.Scan("rename.mgo", newName)
	if newName == "_" || len(scanned.Diagnostics) != 0 || len(scanned.Tokens) < 2 ||
		scanned.Tokens[0].Kind != token.Ident || scanned.Tokens[0].Lexeme != newName || scanned.Tokens[1].Kind != token.Semicolon {
		return WorkspaceEdit{}, errors.New("invalid identifier")
	}
	decl, refs, err := e.renameTarget(uri, position)
	if err != nil {
		return WorkspaceEdit{}, err
	}
	def, _ := e.snapshot.definition(decl.Key)
	owner := e.snapshot.symbolModule(decl.ModulePath)
	pkg := e.snapshot.packages[decl.ModulePath]
	info := pkg.Checked.Info
	obj := info.Objects[decl.Object]
	if obj.Kind == check.ObjectInstruction {
		if _, _, ok := bytecode.SplitInstructionKey(owner + "#" + newName + "@1"); !ok {
			return WorkspaceEdit{}, errors.New("invalid instruction name")
		}
	}
	conflict := errors.New("rename conflicts with an existing declaration")
	member := strings.HasPrefix(decl.Key, "field|") || strings.HasPrefix(decl.Key, "method|") || strings.HasPrefix(decl.Key, "label|")
	if member {
		_, suffix, _ := strings.Cut(decl.Key, "|")
		key := strings.TrimSuffix(suffix, decl.Name.Text) + newName
		for _, kind := range []string{"field|", "method|", "label|"} {
			if _, exists := e.snapshot.definition(kind + key); exists && newName != decl.Name.Text {
				return WorkspaceEdit{}, conflict
			}
		}
	} else if scope := info.Scopes[obj.Scope]; scope != nil {
		if id := scope.Objects[newName]; id != "" && id != obj.ID {
			return WorkspaceEdit{}, conflict
		}
	}
	// A new local name can also capture an existing use of an outer name.
	if !member && obj.Scope != 0 && obj.Name != newName {
		for uri, items := range e.snapshot.indexes[decl.ModulePath].files {
			for _, use := range items {
				if use.Name.Text != newName || use.Role == ast.NameDefinition || use.Role == ast.NameSelector || use.Object == "" {
					continue
				}
				offset := use.Name.Span.Start.Offset
				if obj.Scope != info.PackageScope && (uri != def.URI || offset < decl.Name.Span.End.Offset) {
					continue
				}
				for scope := scopeAt(pkg, use.Name.Span.Start.File, offset); scope != nil; scope = info.Scopes[scope.Parent] {
					if scope.ID == obj.Scope {
						return WorkspaceEdit{}, conflict
					}
					if scope.ID == info.Objects[use.Object].Scope {
						break
					}
				}
			}
		}
	}
	for _, ref := range refs {
		doc := e.snapshot.documents[ref.URI]
		if obj.Kind != check.ObjectInstruction && e.snapshot.symbolModule(e.snapshot.analysisModule(doc)) != owner && !token.IsExportedName(newName) {
			return WorkspaceEdit{}, errors.New("symbol is referenced by another package")
		}
		if member || e.snapshot.analysisModule(doc) != decl.ModulePath {
			continue
		}
		offset, _ := doc.Index.Offset(ref.Range.Start)
		for scope := scopeAt(pkg, doc.Identity.Path, offset); scope != nil && scope.ID != obj.Scope; scope = info.Scopes[scope.Parent] {
			if id := scope.Objects[newName]; id != "" && id != obj.ID && (scope.Kind <= check.ScopeFile || info.Objects[id].Definition.Span.Start.Offset <= offset) {
				return WorkspaceEdit{}, conflict
			}
		}
	}
	// References are grouped by URI so each document carries its own version.
	var changes []TextDocumentEdit
	for _, ref := range refs {
		if len(changes) == 0 || changes[len(changes)-1].TextDocument.URI != ref.URI {
			changes = append(changes, TextDocumentEdit{TextDocument: VersionedTextDocumentIdentifier{
				URI: ref.URI, Version: e.snapshot.documents[ref.URI].Version,
			}})
		}
		change := &changes[len(changes)-1]
		change.Edits = append(change.Edits, TextEdit{Range: ref.Range, NewText: newName})
	}
	return WorkspaceEdit{DocumentChanges: changes}, nil
}
