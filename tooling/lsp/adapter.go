package lsp

import (
	"encoding/json"
	"strings"

	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func enginePosition(value protocol.Position) Position {
	return Position{Line: int(value.Line), Character: int(value.Character)}
}

func wirePosition(value Position) protocol.Position {
	return protocol.Position{Line: uint32(value.Line), Character: uint32(value.Character)}
}

func engineRange(value protocol.Range) Range {
	return Range{Start: enginePosition(value.Start), End: enginePosition(value.End)}
}

func wireRange(value Range) protocol.Range {
	return protocol.Range{Start: wirePosition(value.Start), End: wirePosition(value.End)}
}

func wireLocation(value Location) protocol.Location {
	return protocol.Location{URI: uri.URI(value.URI), Range: wireRange(value.Range)}
}

func wireLocations(values []Location) []protocol.Location {
	result := make([]protocol.Location, len(values))
	for index, value := range values {
		result[index] = wireLocation(value)
	}
	return result
}

func wireTextEdits(values []TextEdit) []protocol.TextEdit {
	result := make([]protocol.TextEdit, len(values))
	for index, value := range values {
		result[index] = protocol.TextEdit{Range: wireRange(value.Range), NewText: value.NewText}
	}
	return result
}

func wireDiagnostics(values []Diagnostic) []protocol.Diagnostic {
	result := make([]protocol.Diagnostic, len(values))
	for index, value := range values {
		result[index] = protocol.Diagnostic{Range: wireRange(value.Range), Severity: protocol.DiagnosticSeverity(value.Severity), Code: protocol.String(value.Code), Source: protocol.NewOptional(value.Source), Message: protocol.String(value.Message)}
		for _, related := range value.RelatedInformation {
			result[index].RelatedInformation = append(result[index].RelatedInformation, protocol.DiagnosticRelatedInformation{Location: protocol.Location{URI: uri.URI(related.Location.URI), Range: wireRange(related.Location.Range)}, Message: related.Message})
		}
	}
	return result
}

func engineDiagnostics(values []protocol.Diagnostic) []Diagnostic {
	result := make([]Diagnostic, len(values))
	for index, value := range values {
		sourceName, _ := value.Source.Get()
		message := ""
		switch content := value.Message.(type) {
		case protocol.String:
			message = string(content)
		case *protocol.MarkupContent:
			message = content.Value
		}
		code, _ := value.Code.(protocol.String)
		result[index] = Diagnostic{Range: engineRange(value.Range), Severity: int(value.Severity), Source: sourceName, Code: string(code), Message: message}
	}
	return result
}

func wireCompletionList(value CompletionList) *protocol.CompletionList {
	items := make([]protocol.CompletionItem, len(value.Items))
	for index, item := range value.Items {
		result := &items[index]
		result.Label, result.Kind = item.Label, protocol.CompletionItemKind(item.Kind)
		result.Data = wireData(item.Data)
		result.AdditionalTextEdits = wireTextEdits(item.AdditionalTextEdits)
		if item.InsertText != "" {
			result.InsertText = protocol.NewOptional(item.InsertText)
		}
		if item.SortText != "" {
			result.SortText = protocol.NewOptional(item.SortText)
		}
		setCompletionDetails(result, item)
	}
	return &protocol.CompletionList{IsIncomplete: value.IsIncomplete, Items: items}
}

func setCompletionDetails(result *protocol.CompletionItem, item CompletionItem) {
	if item.Detail != "" {
		result.Detail = protocol.NewOptional(item.Detail)
	}
	if item.Documentation.Value != "" && result.Documentation == nil {
		result.Documentation = &protocol.MarkupContent{Kind: protocol.MarkupKind(item.Documentation.Kind), Value: item.Documentation.Value}
	}
}

func wireSignatureHelp(value *SignatureHelp) *protocol.SignatureHelp {
	if value == nil {
		return nil
	}
	activeSignature := uint32(value.ActiveSignature)
	result := &protocol.SignatureHelp{ActiveSignature: &activeSignature, ActiveParameter: protocol.NewNullable(uint32(value.ActiveParameter)), Signatures: make([]protocol.SignatureInformation, len(value.Signatures))}
	for index, signature := range value.Signatures {
		parameters := make([]protocol.ParameterInformation, len(signature.Parameters))
		for i, parameter := range signature.Parameters {
			parameters[i] = protocol.ParameterInformation{Label: protocol.String(parameter.Label)}
		}
		result.Signatures[index] = protocol.SignatureInformation{Label: signature.Label, Parameters: parameters}
		if signature.Documentation.Value != "" {
			result.Signatures[index].Documentation = &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: signature.Documentation.Value}
		}
	}
	return result
}

func wireDocumentSymbol(value DocumentSymbol) protocol.DocumentSymbol {
	result := protocol.DocumentSymbol{Name: value.Name, Kind: protocol.SymbolKind(value.Kind), Range: wireRange(value.Range), SelectionRange: wireRange(value.SelectionRange), Children: make([]protocol.DocumentSymbol, len(value.Children))}
	if value.Detail != "" {
		result.Detail = &value.Detail
	}
	for index, child := range value.Children {
		result.Children[index] = wireDocumentSymbol(child)
	}
	return result
}

func wireSelectionRange(value SelectionRange) protocol.SelectionRange {
	result := protocol.SelectionRange{Range: wireRange(value.Range)}
	if value.Parent != nil {
		parent := wireSelectionRange(*value.Parent)
		result.Parent = &parent
	}
	return result
}

func wireWorkspaceEdit(value WorkspaceEdit, snapshot *Snapshot, documentChanges bool) *protocol.WorkspaceEdit {
	result := &protocol.WorkspaceEdit{}
	if !documentChanges {
		result.Changes = make(map[uri.URI][]protocol.TextEdit, len(value.DocumentChanges))
		for _, change := range value.DocumentChanges {
			result.Changes[uri.URI(change.TextDocument.URI)] = wireTextEdits(change.Edits)
		}
		return result
	}
	for _, change := range value.DocumentChanges {
		var version *int32
		if doc, ok := snapshot.LookupDocument(change.TextDocument.URI); ok && doc.Open {
			v := int32(change.TextDocument.Version)
			version = &v
		}
		edits := wireTextEdits(change.Edits)
		elements := make([]protocol.TextDocumentEditElement, len(edits))
		for index := range edits {
			elements[index] = &edits[index]
		}
		result.DocumentChanges = append(result.DocumentChanges, &protocol.TextDocumentEdit{TextDocument: protocol.OptionalVersionedTextDocumentIdentifier{TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: uri.URI(change.TextDocument.URI)}, Version: version}, Edits: elements})
	}
	return result
}

func wireData(value string) protocol.LSPAny {
	if value == "" {
		return nil
	}
	encoded, _ := json.Marshal(value)
	return protocol.LSPAny(encoded)
}

func codeActionRequested(kind string, requested []protocol.CodeActionKind) bool {
	for _, candidate := range requested {
		if kind == string(candidate) || strings.HasPrefix(kind, string(candidate)+".") {
			return true
		}
	}
	return false
}
