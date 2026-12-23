package lsp

import (
	"context"
	"encoding/json"

	"github.com/d7z-team/mini-go/tooling/mrpc"

	"go.lsp.dev/jsonrpc2"
	protocol "go.lsp.dev/protocol"
)

func (s *ProtocolServer) Hover(_ context.Context, params *protocol.HoverParams) (*protocol.Hover, error) {
	if params == nil {
		return nil, missingParams("hover")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	value := engine.Hover(DocumentURI(params.TextDocument.URI), enginePosition(params.Position))
	if value == nil {
		return nil, nil
	}
	result := &protocol.Hover{Contents: &protocol.MarkupContent{Kind: protocol.MarkupKind(value.Contents.Kind), Value: value.Contents.Value}}
	if value.Range != nil {
		selected := wireRange(*value.Range)
		result.Range = &selected
	}
	return result, nil
}

func (s *ProtocolServer) Definition(_ context.Context, params *protocol.DefinitionParams) (protocol.DefinitionResult, error) {
	if params == nil {
		return nil, missingParams("definition")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	if d, ok := s.contracts.store.Document(DocumentURI(params.TextDocument.URI)); ok {
		locs, _ := s.contracts.lookup(d, enginePosition(params.Position), false)
		return protocol.LocationSlice(wireLocations(locs)), nil
	}
	return protocol.LocationSlice(wireLocations(engine.Definition(DocumentURI(params.TextDocument.URI), enginePosition(params.Position)))), nil
}

func (s *ProtocolServer) TypeDefinition(_ context.Context, params *protocol.TypeDefinitionParams) (protocol.DefinitionResult, error) {
	if params == nil {
		return nil, missingParams("typeDefinition")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	return protocol.LocationSlice(wireLocations(engine.TypeDefinition(DocumentURI(params.TextDocument.URI), enginePosition(params.Position)))), nil
}

func (s *ProtocolServer) Implementation(_ context.Context, params *protocol.ImplementationParams) (protocol.DefinitionResult, error) {
	if params == nil {
		return nil, missingParams("implementation")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	return protocol.LocationSlice(wireLocations(engine.Implementation(DocumentURI(params.TextDocument.URI), enginePosition(params.Position)))), nil
}

func (s *ProtocolServer) References(_ context.Context, params *protocol.ReferenceParams) ([]protocol.Location, error) {
	if params == nil {
		return nil, missingParams("references")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	return wireLocations(engine.References(DocumentURI(params.TextDocument.URI), enginePosition(params.Position), params.Context.IncludeDeclaration)), nil
}

func (s *ProtocolServer) DocumentHighlight(_ context.Context, params *protocol.DocumentHighlightParams) ([]protocol.DocumentHighlight, error) {
	if params == nil {
		return nil, missingParams("documentHighlight")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	values := engine.Highlights(DocumentURI(params.TextDocument.URI), enginePosition(params.Position))
	result := make([]protocol.DocumentHighlight, len(values))
	for index, value := range values {
		result[index] = protocol.DocumentHighlight{Range: wireRange(value.Range), Kind: protocol.DocumentHighlightKind(value.Kind)}
	}
	return result, nil
}

func (s *ProtocolServer) Completion(_ context.Context, params *protocol.CompletionParams) (protocol.CompletionResult, error) {
	if params == nil {
		return nil, missingParams("completion")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	if d, ok := s.contracts.store.Document(DocumentURI(params.TextDocument.URI)); ok {
		_, list := s.contracts.lookup(d, enginePosition(params.Position), true)
		return wireCompletionList(list), nil
	}
	return wireCompletionList(engine.Completion(DocumentURI(params.TextDocument.URI), enginePosition(params.Position))), nil
}

func (s *ProtocolServer) CompletionResolve(_ context.Context, item *protocol.CompletionItem) (*protocol.CompletionItem, error) {
	if item == nil {
		return nil, missingParams("completion resolve")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	candidate := CompletionItem{Label: item.Label}
	candidate.Detail, _ = item.Detail.Get()
	_ = json.Unmarshal(item.Data, &candidate.Data)
	result := *item
	setCompletionDetails(&result, engine.ResolveCompletion(candidate))
	return &result, nil
}

func (s *ProtocolServer) SignatureHelp(_ context.Context, params *protocol.SignatureHelpParams) (*protocol.SignatureHelp, error) {
	if params == nil {
		return nil, missingParams("signatureHelp")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	return wireSignatureHelp(engine.SignatureHelp(DocumentURI(params.TextDocument.URI), enginePosition(params.Position))), nil
}

func (s *ProtocolServer) DocumentSymbol(_ context.Context, params *protocol.DocumentSymbolParams) (protocol.DocumentSymbolResult, error) {
	if params == nil {
		return nil, missingParams("documentSymbol")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	uri := DocumentURI(params.TextDocument.URI)
	var values []DocumentSymbol
	if d, ok := s.contracts.store.Document(uri); ok {
		values = contractSymbols(s.contracts.reports[uri].files[d.Identity.Path])
	} else {
		values = engine.DocumentSymbols(uri)
	}
	result := make(protocol.DocumentSymbolSlice, len(values))
	for index, value := range values {
		result[index] = wireDocumentSymbol(value)
	}
	return result, nil
}

func (s *ProtocolServer) Symbols(_ context.Context, params *protocol.WorkspaceSymbolParams) (protocol.WorkspaceSymbolResult, error) {
	if params == nil {
		return nil, missingParams("workspaceSymbol")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	values := engine.WorkspaceSymbols(params.Query)
	result := make(protocol.SymbolInformationSlice, len(values))
	for index, value := range values {
		var container *string
		if value.ContainerName != "" {
			container = &value.ContainerName
		}
		result[index] = protocol.SymbolInformation{BaseSymbolInformation: protocol.BaseSymbolInformation{Name: value.Name, Kind: protocol.SymbolKind(value.Kind), ContainerName: container}, Location: wireLocation(value.Location)}
	}
	return result, nil
}

func (s *ProtocolServer) Formatting(_ context.Context, params *protocol.DocumentFormattingParams) ([]protocol.TextEdit, error) {
	if params == nil {
		return nil, missingParams("formatting")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	uri := DocumentURI(params.TextDocument.URI)
	if d, ok := s.contracts.store.Document(uri); ok {
		text, diags := mrpc.Format(mrpc.Source{Path: d.Identity.Path, Text: d.Text})
		if mrpc.HasErrors(diags) || text == d.Text {
			return []protocol.TextEdit{}, nil
		}
		r, _ := d.Index.Range(0, len(d.Text))
		return []protocol.TextEdit{{Range: wireRange(r), NewText: text}}, nil
	}
	values, err := engine.Format(uri)
	return wireTextEdits(values), err
}

func (s *ProtocolServer) RangeFormatting(_ context.Context, params *protocol.DocumentRangeFormattingParams) ([]protocol.TextEdit, error) {
	if params == nil {
		return nil, missingParams("rangeFormatting")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	uri := DocumentURI(params.TextDocument.URI)
	if _, ok := s.contracts.store.Document(uri); ok {
		return []protocol.TextEdit{}, nil
	}
	values, err := engine.FormatRange(uri, engineRange(params.Range))
	return wireTextEdits(values), err
}

func (s *ProtocolServer) OnTypeFormatting(_ context.Context, params *protocol.DocumentOnTypeFormattingParams) ([]protocol.TextEdit, error) {
	if params == nil {
		return nil, missingParams("onTypeFormatting")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	uri := DocumentURI(params.TextDocument.URI)
	if _, ok := s.contracts.store.Document(uri); ok {
		return []protocol.TextEdit{}, nil
	}
	values, err := engine.OnTypeFormat(uri, enginePosition(params.Position), params.Ch)
	return wireTextEdits(values), err
}

func (s *ProtocolServer) PrepareRename(_ context.Context, params *protocol.PrepareRenameParams) (protocol.PrepareRenameResult, error) {
	if params == nil {
		return nil, missingParams("prepareRename")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	value, err := engine.PrepareRename(DocumentURI(params.TextDocument.URI), enginePosition(params.Position))
	if value == nil || err != nil {
		return nil, nil
	}
	selected := wireRange(*value)
	return &selected, nil
}

func (s *ProtocolServer) Rename(_ context.Context, params *protocol.RenameParams) (*protocol.WorkspaceEdit, error) {
	if params == nil {
		return nil, missingParams("rename")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	value, err := engine.Rename(DocumentURI(params.TextDocument.URI), enginePosition(params.Position), params.NewName)
	if err != nil {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, err.Error())
	}
	return wireWorkspaceEdit(value, engine.Snapshot(), s.documentChanges), nil
}

func (s *ProtocolServer) Diagnostic(_ context.Context, params *protocol.DocumentDiagnosticParams) (protocol.DocumentDiagnosticReport, error) {
	if params == nil {
		return nil, missingParams("diagnostic")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	engine, err := s.engineLocked()
	if err != nil {
		return nil, err
	}
	previous := ""
	if params.PreviousResultID != nil {
		previous = *params.PreviousResultID
	}
	uri := DocumentURI(params.TextDocument.URI)
	if report, ok := s.contracts.reports[uri]; ok {
		return &protocol.RelatedFullDocumentDiagnosticReport{FullDocumentDiagnosticReport: protocol.FullDocumentDiagnosticReport{Kind: "full", Items: wireDiagnostics(report.items)}}, nil
	}
	report := engine.Diagnostics(uri, previous)
	if report.Kind == "unchanged" {
		return &protocol.RelatedUnchangedDocumentDiagnosticReport{UnchangedDocumentDiagnosticReport: protocol.UnchangedDocumentDiagnosticReport{Kind: "unchanged", ResultID: report.ResultID}}, nil
	}
	resultID := report.ResultID
	return &protocol.RelatedFullDocumentDiagnosticReport{FullDocumentDiagnosticReport: protocol.FullDocumentDiagnosticReport{Kind: "full", ResultID: &resultID, Items: wireDiagnostics(report.Items)}}, nil
}

func (s *ProtocolServer) SemanticTokensFull(_ context.Context, params *protocol.SemanticTokensParams) (*protocol.SemanticTokens, error) {
	if params == nil {
		return nil, missingParams("semanticTokens/full")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	value := engine.SemanticTokens(DocumentURI(params.TextDocument.URI), nil)
	resultID := value.ResultID
	return &protocol.SemanticTokens{ResultID: &resultID, Data: value.Data}, nil
}

func (s *ProtocolServer) SemanticTokensRange(_ context.Context, params *protocol.SemanticTokensRangeParams) (*protocol.SemanticTokens, error) {
	if params == nil {
		return nil, missingParams("semanticTokens/range")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	selected := engineRange(params.Range)
	value := engine.SemanticTokens(DocumentURI(params.TextDocument.URI), &selected)
	resultID := value.ResultID
	return &protocol.SemanticTokens{ResultID: &resultID, Data: value.Data}, nil
}

func (s *ProtocolServer) FoldingRanges(_ context.Context, params *protocol.FoldingRangeParams) ([]protocol.FoldingRange, error) {
	if params == nil {
		return nil, missingParams("foldingRange")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	values := engine.FoldingRanges(DocumentURI(params.TextDocument.URI))
	result := make([]protocol.FoldingRange, len(values))
	for index, value := range values {
		start, end := uint32(value.StartCharacter), uint32(value.EndCharacter)
		result[index] = protocol.FoldingRange{StartLine: uint32(value.StartLine), StartCharacter: &start, EndLine: uint32(value.EndLine), EndCharacter: &end, Kind: protocol.FoldingRangeKind(value.Kind)}
	}
	return result, nil
}

func (s *ProtocolServer) SelectionRange(_ context.Context, params *protocol.SelectionRangeParams) ([]protocol.SelectionRange, error) {
	if params == nil {
		return nil, missingParams("selectionRange")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	positions := make([]Position, len(params.Positions))
	for index, value := range params.Positions {
		positions[index] = enginePosition(value)
	}
	values := engine.SelectionRanges(DocumentURI(params.TextDocument.URI), positions)
	result := make([]protocol.SelectionRange, len(values))
	for index, value := range values {
		result[index] = wireSelectionRange(value)
	}
	return result, nil
}

func (s *ProtocolServer) CodeAction(_ context.Context, params *protocol.CodeActionParams) ([]protocol.CommandOrCodeAction, error) {
	if params == nil {
		return nil, missingParams("codeAction")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	diagnostics := engineDiagnostics(params.Context.Diagnostics)
	selected := engineRange(params.Range)
	filtered := diagnostics[:0]
	for _, diagnostic := range diagnostics {
		if RangesOverlap(diagnostic.Range, selected) {
			filtered = append(filtered, diagnostic)
		}
	}
	diagnostics = filtered
	values := engine.CodeActions(DocumentURI(params.TextDocument.URI), diagnostics)
	result := make([]protocol.CommandOrCodeAction, 0, len(values))
	for _, value := range values {
		if len(params.Context.Only) != 0 && !codeActionRequested(value.Kind, params.Context.Only) {
			continue
		}
		kind := protocol.CodeActionKind(value.Kind)
		action := &protocol.CodeAction{Title: value.Title, Kind: &kind, Diagnostics: wireDiagnostics(value.Diagnostics), Data: wireData(value.Data)}
		if value.Edit != nil {
			action.Edit = wireWorkspaceEdit(*value.Edit, engine.Snapshot(), s.documentChanges)
		}
		result = append(result, action)
	}
	return result, nil
}

func (s *ProtocolServer) CodeActionResolve(_ context.Context, action *protocol.CodeAction) (*protocol.CodeAction, error) {
	if action == nil {
		return nil, missingParams("codeAction resolve")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	if action.Edit != nil || len(action.Data) == 0 {
		return action, nil
	}
	var data string
	if err := json.Unmarshal(action.Data, &data); err != nil {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "invalid code action data")
	}
	result := *action
	if resolved := engine.ResolveCodeAction(CodeAction{Data: data}); resolved.Edit != nil {
		result.Edit = wireWorkspaceEdit(*resolved.Edit, engine.Snapshot(), s.documentChanges)
	}
	return &result, nil
}

func (s *ProtocolServer) Request(context.Context, string, any) (any, error) {
	return nil, jsonrpc2.ErrNotHandled
}

func missingParams(method string) error {
	return jsonrpc2.NewError(jsonrpc2.InvalidParams, "missing "+method+" params")
}

func (s *ProtocolServer) TextDocumentContent(_ context.Context, params *protocol.TextDocumentContentParams) (*protocol.TextDocumentContentResult, error) {
	if params == nil {
		return nil, missingParams("textDocumentContent")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	uri := DocumentURI(params.URI)
	d, ok := engine.Snapshot().LookupDocument(uri)
	if !ok || engine.Snapshot().IsEditable(uri) {
		return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "unknown dependency document")
	}
	return &protocol.TextDocumentContentResult{Text: d.Text}, nil
}

func (s *ProtocolServer) InlayHint(_ context.Context, params *protocol.InlayHintParams) ([]protocol.InlayHint, error) {
	if params == nil {
		return nil, missingParams("inlayHint")
	}
	engine, err := s.publishedEngine()
	if err != nil {
		return nil, err
	}
	hints := engine.InlayHints(DocumentURI(params.TextDocument.URI), engineRange(params.Range))
	result := make([]protocol.InlayHint, len(hints))
	for i, hint := range hints {
		kind := protocol.InlayHintKindType
		if hint.Parameter {
			kind = protocol.InlayHintKindParameter
		}
		result[i] = protocol.InlayHint{Position: wirePosition(hint.Position), Label: protocol.String(hint.Label), Kind: kind}
	}
	return result, nil
}

var _ protocol.Server = (*ProtocolServer)(nil)
