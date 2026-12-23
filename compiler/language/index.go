package language

import (
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

type packageIndex struct {
	definitions map[string]Location
	references  map[string][]Location
	files       map[DocumentURI][]indexedOccurrence
}

func (e *Engine) index(snapshot *Snapshot) {
	for modulePath, pkg := range snapshot.packages {
		info := pkg.Checked.Info
		if info == nil {
			continue
		}
		var cached *packageIndex
		if prev := e.snapshot; prev != nil && prev.packages[modulePath].Checked.Info == info {
			cached = prev.indexes[modulePath]
			if cached != nil {
				for uri := range cached.files {
					if next, ok := snapshot.documents[uri]; !ok || prev.documents[uri].Identity != next.Identity || snapshot.analysisModule(next) != modulePath {
						cached = nil
						break
					}
				}
			}
		}
		if cached != nil {
			snapshot.indexes[modulePath] = cached
			maps.Copy(snapshot.occurrences, cached.files)
			continue
		}
		idx := &packageIndex{definitions: map[string]Location{}, references: map[string][]Location{}, files: map[DocumentURI][]indexedOccurrence{}}
		snapshot.indexes[modulePath] = idx
		for i := range pkg.Occurrences {
			occurrence := &pkg.Occurrences[i]
			uri, document, ok := snapshot.Document(modulePath, occurrence.Name.Span.Start.File)
			if !ok || snapshot.analysisModule(document) != modulePath {
				continue
			}
			key := snapshot.occurrenceKey(modulePath, pkg.Checked.Program, info, *occurrence)
			indexed := indexedOccurrence{Occurrence: occurrence, ModulePath: modulePath, Key: key}
			idx.files[uri] = append(idx.files[uri], indexed)
			if key == "" {
				continue
			}
			selected, err := document.Index.Range(occurrence.Name.Span.Start.Offset, occurrence.Name.Span.End.Offset)
			if err != nil {
				continue
			}
			location := Location{URI: uri, Range: selected}
			if occurrence.Role == ast.NameDefinition || occurrence.Role == ast.NameImport || occurrence.Role == ast.NameLabelDefinition {
				idx.definitions[key] = location
			}
			idx.references[key] = append(idx.references[key], location)
		}
		maps.Copy(snapshot.occurrences, idx.files)
	}
}

func (s *Snapshot) definition(key string) (Location, bool) {
	for _, idx := range s.indexes {
		if loc, ok := idx.definitions[key]; ok {
			return loc, true
		}
	}
	return Location{}, false
}

func (s *Snapshot) references(key string) []Location {
	var locs []Location
	for _, idx := range s.indexes {
		locs = append(locs, idx.references[key]...)
	}
	sort.SliceStable(locs, func(i, j int) bool { return locs[i].URI < locs[j].URI })
	return locs
}

func (s *Snapshot) occurrenceKey(modulePath string, program ast.Program, info *check.ProgramInfo, occurrence analysis.Occurrence) string {
	if occurrence.Role == ast.NameLabelDefinition || occurrence.Role == ast.NameLabelReference {
		return labelKey(modulePath, program, occurrence)
	}
	if selection, ok := info.Selections[occurrence.Node]; ok {
		if selection.Kind == check.SelectionMethod || selection.Kind == check.SelectionMethodExpression {
			return s.memberKey("method", selection.ModulePath, info, selection.DeclaringReceiver, selection.Name)
		}
		if selection.Kind == check.SelectionField {
			receiver := selection.Receiver
			if selection.DeclaringReceiver.Valid() {
				receiver = selection.DeclaringReceiver
			}
			return s.memberKey("field", modulePath, info, receiver, selection.Name)
		}
		if selection.ModulePath != "" {
			return "export|" + s.symbolModule(selection.ModulePath) + "|" + selection.Name
		}
	}
	if occurrence.Role == ast.NameSelector {
		if typeInfo, ok := info.Types[occurrence.Node]; ok {
			if node, exists := info.TypeTable.Node(typeInfo.Type); exists && node.Identity.ModulePath != "" {
				return "export|" + s.symbolModule(node.Identity.ModulePath) + "|" + string(node.Identity.DeclID)
			}
		}
	}
	object, ok := info.Objects[occurrence.Object]
	if !ok {
		return s.declarationKey(modulePath, program, info, occurrence)
	}
	for _, generic := range info.GenericMethods {
		if generic.Object == object.ID {
			return s.memberKey("method", generic.Method.ModulePath, info, generic.Method.Receiver, generic.Method.Name)
		}
	}
	if object.FunctionID != "" && object.Kind == check.ObjectFunc {
		return "function|" + s.symbolModule(modulePath) + "|" + object.FunctionID
	}
	if object.Scope == info.PackageScope {
		return "export|" + s.symbolModule(modulePath) + "|" + object.Name
	}
	return "object|" + modulePath + "|" + string(object.ID)
}

func (s *Snapshot) declarationKey(modulePath string, program ast.Program, info *check.ProgramInfo, occurrence analysis.Occurrence) string {
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclFunc && decl.NodeID == occurrence.Node && decl.Func.Receiver != nil {
				return s.memberKey("method", modulePath, info, info.Types[decl.Func.Receiver.Type.NodeID].Type, decl.Func.Name)
			}
			if decl.Kind != ast.DeclType {
				continue
			}
			owner := info.Types[decl.Type.Type.NodeID].Type
			if object, ok := info.Lookup(info.PackageScope, decl.Type.Name); ok {
				owner = object.Type
			}
			for _, field := range decl.Type.Type.Fields {
				if field.NodeID == occurrence.Node {
					return s.memberKey("field", modulePath, info, owner, field.Name)
				}
			}
			for _, method := range decl.Type.Type.Methods {
				if method.NodeID == occurrence.Node {
					return s.memberKey("method", modulePath, info, owner, method.Name)
				}
			}
		}
	}
	return ""
}

// Fields and methods are declared on the named base type, independent of
// aliases, pointer indirection, and the use site's type arguments.
func (s *Snapshot) memberKey(kind, modulePath string, info *check.ProgramInfo, receiver types.TypeRef, name string) string {
	if modulePath == "" {
		modulePath = info.ModulePath
	}
	receiver = info.Relations.ResolveAlias(receiver)
	view := info.Relations.View(receiver)
	if view.Shape() == types.Pointer {
		if elem, ok := view.Elem(); ok {
			receiver = elem
		}
	}
	receiver = info.Relations.ResolveAlias(receiver)
	if node, ok := info.TypeTable.Node(receiver); ok && node.Kind == types.Instance {
		receiver = info.Relations.ResolveAlias(node.Base)
	}
	if receiver.Named.ModulePath != "" {
		modulePath = receiver.Named.ModulePath
	}
	owner := s.symbolModule(modulePath)
	receiverName := types.FormatWithTable(info.TypeTable, receiver)
	if owner != modulePath && strings.HasPrefix(receiverName, modulePath+".") {
		receiverName = owner + strings.TrimPrefix(receiverName, modulePath)
	}
	return kind + "|" + owner + "|" + receiverName + "|" + name
}

func labelKey(modulePath string, program ast.Program, occurrence analysis.Occurrence) string {
	owner := 0
	for _, file := range program.Files {
		if file.Path != occurrence.Name.Span.Start.File {
			continue
		}
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclFunc && decl.Func.Body.Span.ContainsOffset(occurrence.Name.Span.Start.Offset) {
				owner = decl.Func.Body.Span.Start.Offset
			}
		}
	}
	return fmt.Sprintf("label|%s|%s|%d|%s", modulePath, occurrence.Name.Span.Start.File, owner, occurrence.Name.Text)
}

func (s *Snapshot) Document(modulePath, path string) (DocumentURI, Document, bool) {
	uri, ok := s.byPath[workspace.SourceLocation{ModulePath: modulePath, Path: path}]
	return uri, s.documents[uri], ok
}

func (s *Snapshot) addDiagnostic(src source.Diagnostic) {
	uri, document, found := s.Document(src.ModulePath, src.Primary.Start.File)
	if !found {
		s.workspaceDiagnostics = source.NormalizeDiagnostics(append(s.workspaceDiagnostics, src))
		return
	}
	selected, err := document.Index.Range(src.Primary.Start.Offset, src.Primary.End.Offset)
	if err != nil {
		selected = Range{}
	}
	severity := 1
	switch src.Severity {
	case source.SeverityWarning:
		severity = 2
	case source.SeverityInformation:
		severity = 3
	case source.SeverityHint:
		severity = 4
	}
	diagnostic := Diagnostic{
		Range: selected, Severity: severity, Code: string(src.Code), Source: "mini-go", Message: src.Message,
	}
	for _, existing := range s.diagnostics[uri] {
		if existing.Code == diagnostic.Code && existing.Message == diagnostic.Message && existing.Range == diagnostic.Range {
			return
		}
	}
	s.diagnostics[uri] = append(s.diagnostics[uri], diagnostic)
	if s.IsEditable(uri) {
		return
	}
	// Project dependency failures to the editable import that reaches them.
	for modulePath, pkg := range s.packages {
		for _, file := range pkg.Checked.Program.Files {
			importURI, importing, ok := s.Document(modulePath, file.Path)
			if !ok || !s.IsEditable(importURI) || s.analysisModule(importing) != modulePath {
				continue
			}
			for _, decl := range file.Decls {
				if decl.Kind != ast.DeclImport {
					continue
				}
				pending := []string{decl.Import.Path}
				seen := map[string]bool{}
				reaches := false
				for len(pending) > 0 {
					path := pending[len(pending)-1]
					pending = pending[:len(pending)-1]
					if path == src.ModulePath {
						reaches = true
						break
					}
					if seen[path] {
						continue
					}
					seen[path] = true
					for _, dependencyFile := range s.packages[path].Checked.Program.Files {
						for _, dependency := range dependencyFile.Decls {
							if dependency.Kind == ast.DeclImport {
								pending = append(pending, dependency.Import.Path)
							}
						}
					}
				}
				if !reaches {
					continue
				}
				span := decl.Import.PathSpan
				rangeAtImport, err := importing.Index.Range(span.Start.Offset, span.End.Offset)
				if err != nil {
					continue
				}
				projected := diagnostic
				projected.Range = rangeAtImport
				projected.RelatedInformation = []DiagnosticRelatedInformation{{Location: Location{URI: uri, Range: diagnostic.Range}, Message: diagnostic.Message}}
				s.diagnostics[importURI] = append(s.diagnostics[importURI], projected)
			}
		}
	}
}

func (e *Engine) occurrence(uri DocumentURI, position Position) (indexedOccurrence, bool) {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return indexedOccurrence{}, false
	}
	offset, err := document.Index.Offset(position)
	if err != nil {
		return indexedOccurrence{}, false
	}
	var selected indexedOccurrence
	found := false
	for _, occurrence := range e.snapshot.occurrences[uri] {
		span := occurrence.Name.Span
		if offset >= span.Start.Offset && offset < span.End.Offset {
			if !found || span.End.Offset-span.Start.Offset < selected.Name.Span.End.Offset-selected.Name.Span.Start.Offset {
				selected, found = occurrence, true
			}
		}
	}
	return selected, found
}
