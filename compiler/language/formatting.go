package language

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler/format"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
)

func (e *Engine) Format(uri DocumentURI) ([]TextEdit, error) {
	document, ok := e.snapshot.documents[uri]
	if !ok || !e.snapshot.IsEditable(uri) {
		return nil, ErrDocumentNotFound
	}
	result := e.formatSource(document.Identity.ModulePath, document.Identity.Path, document.Text)
	if source.HasErrors(result.Diagnostics) || result.Text == document.Text {
		return nil, nil
	}
	selected, _ := document.Index.Range(0, len(document.Text))
	return []TextEdit{{Range: selected, NewText: result.Text}}, nil
}

func (e *Engine) FormatRange(uri DocumentURI, selected Range) ([]TextEdit, error) {
	document, ok := e.snapshot.documents[uri]
	if !ok || !e.snapshot.IsEditable(uri) {
		return nil, ErrDocumentNotFound
	}
	start, err := document.Index.Offset(selected.Start)
	if err != nil {
		return nil, err
	}
	end, err := document.Index.Offset(selected.End)
	if err != nil {
		return nil, err
	}
	sourceSpan, _ := source.NewFile("lsp", document.Identity.Path, document.Text).Span(start, end)
	edits, _ := format.Range(parser.ParseDocument(document.Identity.ModulePath, document.Identity.Path, document.Text), sourceSpan)
	return document.formatEdits(edits), nil
}

func (e *Engine) OnTypeFormat(uri DocumentURI, position Position, character string) ([]TextEdit, error) {
	document, ok := e.snapshot.documents[uri]
	if !ok || !e.snapshot.IsEditable(uri) {
		return nil, ErrDocumentNotFound
	}
	offset, err := document.Index.Offset(position)
	if err != nil {
		return nil, err
	}
	typed, _ := utf8.DecodeRuneInString(character)
	edits, diagnostics := format.OnType(parser.ParseDocument(document.Identity.ModulePath, document.Identity.Path, document.Text), offset, typed)
	if source.HasErrors(diagnostics) {
		return nil, nil
	}
	return document.formatEdits(edits), nil
}

func (d Document) formatEdits(edits []format.TextEdit) []TextEdit {
	out := make([]TextEdit, 0, len(edits))
	for _, edit := range edits {
		selected, rangeErr := d.Index.Range(edit.Span.Start.Offset, edit.Span.End.Offset)
		if rangeErr == nil {
			out = append(out, TextEdit{Range: selected, NewText: edit.NewText})
		}
	}
	return out
}

func (d Document) workspaceEdit(edits []TextEdit) *WorkspaceEdit {
	return &WorkspaceEdit{DocumentChanges: []TextDocumentEdit{{
		TextDocument: VersionedTextDocumentIdentifier{URI: d.Identity.URI, Version: d.Version},
		Edits:        edits,
	}}}
}

func (e *Engine) CodeActions(uri DocumentURI, diagnostics []Diagnostic) []CodeAction {
	document, exists := e.snapshot.documents[uri]
	if !exists || !e.snapshot.IsEditable(uri) {
		return nil
	}
	var actions []CodeAction
	for _, diagnostic := range diagnostics {
		matched := false
		for _, current := range e.snapshot.diagnostics[uri] {
			if current.Code == diagnostic.Code && current.Range == diagnostic.Range && len(current.RelatedInformation) == 0 {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		switch diagnostic.Code {
		case "semantic.identifier.unknown":
			start, _ := document.Index.Offset(diagnostic.Range.Start)
			end, _ := document.Index.Offset(diagnostic.Range.End)
			if start < end && strings.HasPrefix(document.Text[end:], ".") {
				for _, item := range e.importCandidates(document, document.Text[start:end], true) {
					actions = append(actions, CodeAction{Title: "Import " + item.Detail, Kind: "quickfix", Diagnostics: []Diagnostic{diagnostic}, Edit: document.workspaceEdit(item.AdditionalTextEdits)})
				}
			}
		case "semantic.import.unused":
			edits := []TextEdit{{Range: diagnostic.Range}}
			actions = append(actions, CodeAction{Title: "Remove unused import", Kind: "quickfix", Diagnostics: []Diagnostic{diagnostic}, Edit: document.workspaceEdit(edits)})
		}
	}
	if edits, err := e.Format(uri); err == nil && len(edits) != 0 {
		actions = append(actions, CodeAction{Title: "Format document", Kind: "source.format", Diagnostics: diagnostics, Edit: document.workspaceEdit(edits), Data: "format|" + string(uri)})
	}
	if edits, err := e.OrganizeImports(uri); err == nil && len(edits) != 0 {
		actions = append(actions, CodeAction{Title: "Organize imports", Kind: "source.organizeImports", Edit: document.workspaceEdit(edits), Data: "imports|" + string(uri)})
	}
	return actions
}

func (e *Engine) ResolveCodeAction(action CodeAction) CodeAction {
	if action.Edit != nil || action.Data == "" {
		return action
	}
	parts := strings.SplitN(action.Data, "|", 2)
	if len(parts) != 2 {
		return action
	}
	uri := DocumentURI(parts[1])
	var edits []TextEdit
	var err error
	if !e.snapshot.IsEditable(uri) {
		return action
	}
	switch parts[0] {
	case "imports":
		edits, err = e.OrganizeImports(uri)
	case "format":
		edits, err = e.Format(uri)
	default:
		return action
	}
	if err != nil || len(edits) == 0 {
		return action
	}
	action.Edit = e.snapshot.documents[uri].workspaceEdit(edits)
	return action
}

func (e *Engine) OrganizeImports(uri DocumentURI) ([]TextEdit, error) {
	document, ok := e.snapshot.documents[uri]
	if !ok || !e.snapshot.IsEditable(uri) {
		return nil, ErrDocumentNotFound
	}
	type byteRange struct{ start, end int }
	var removals []byteRange
	for _, diagnostic := range e.snapshot.diagnostics[uri] {
		if diagnostic.Code != "semantic.import.unused" || len(diagnostic.RelatedInformation) > 0 {
			continue
		}
		start, startErr := document.Index.Offset(diagnostic.Range.Start)
		end, endErr := document.Index.Offset(diagnostic.Range.End)
		if startErr == nil && endErr == nil && start < end {
			removals = append(removals, byteRange{start: start, end: end})
		}
	}
	if len(removals) == 0 {
		return nil, nil
	}
	sort.Slice(removals, func(i, j int) bool { return removals[i].start > removals[j].start })
	text := document.Text
	for _, removal := range removals {
		text = text[:removal.start] + text[removal.end:]
	}
	formatted := e.formatSource(document.Identity.ModulePath, document.Identity.Path, text)
	if source.HasErrors(formatted.Diagnostics) || formatted.Text == document.Text {
		return nil, nil
	}
	whole, _ := document.Index.Range(0, len(document.Text))
	return []TextEdit{{Range: whole, NewText: formatted.Text}}, nil
}
