package language

import (
	"strconv"
	"strings"

	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func (e *Engine) Diagnostics(uri DocumentURI, previousResultID string) DiagnosticReport {
	resultID := e.snapshot.resultIDs[uri]
	if resultID != "" && resultID == previousResultID {
		return DiagnosticReport{Kind: "unchanged", ResultID: resultID}
	}
	items := e.snapshot.Diagnostics(uri)
	return DiagnosticReport{Kind: "full", ResultID: resultID, Items: items}
}

func (e *Engine) Definition(uri DocumentURI, position Position) []Location {
	doc, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	pkg := e.snapshot.packages[e.snapshot.analysisModule(doc)].Checked
	occurrence, found := e.occurrence(uri, position)
	module := ""
	if found {
		if location, ok := e.snapshot.definition(occurrence.Key); ok {
			return []Location{location}
		}
		if pkg.Info != nil {
			if obj := pkg.Info.Objects[occurrence.Object]; obj.Kind == check.ObjectImport {
				module = obj.ImportPath
			}
		}
	}
	if module == "" {
		offset, err := doc.Index.Offset(position)
		if err != nil {
			return nil
		}
		for _, file := range pkg.Program.Files {
			if file.Path != doc.Identity.Path {
				continue
			}
			for _, decl := range file.Decls {
				if imp := decl.Import; imp != nil && imp.PathSpan.ContainsOffset(offset) {
					module = imp.Path
					break
				}
			}
		}
	}
	if module == "" {
		return nil
	}
	for _, file := range e.snapshot.packages[module].Checked.Program.Files {
		target, d, ok := e.snapshot.Document(module, file.Path)
		if !ok {
			continue
		}
		span := file.PackageID.Span
		if r, err := d.Index.Range(span.Start.Offset, span.End.Offset); err == nil {
			return []Location{{URI: target, Range: r}}
		}
	}
	return nil
}

func (e *Engine) References(uri DocumentURI, position Position, includeDeclaration bool) []Location {
	occurrence, ok := e.occurrence(uri, position)
	if !ok {
		return nil
	}
	values := e.snapshot.references(occurrence.Key)
	if includeDeclaration {
		return values
	}
	definition, _ := e.snapshot.definition(occurrence.Key)
	out := values[:0]
	for _, location := range values {
		if location != definition {
			out = append(out, location)
		}
	}
	return out
}

func (e *Engine) Hover(uri DocumentURI, position Position) *Hover {
	if doc, ok := e.snapshot.documents[uri]; ok {
		if offset, err := doc.Index.Offset(position); err == nil {
			pkg := e.snapshot.packages[e.snapshot.analysisModule(doc)]
			if _, word := assemblyContext(pkg, doc.Identity.Path, offset); word != nil {
				code, _ := bytecode.ParseOpcode(word.Name)
				if op, ok := bytecode.OpcodeSpecFor(code); ok {
					item := instructionCompletion(op)
					selected, _ := doc.Index.Range(word.NameID.Span.Start.Offset, word.NameID.Span.End.Offset)
					signature := "```text\n" + item.Label + " " + item.Detail + "\n```"
					return &Hover{Contents: MarkupContent{Kind: "markdown", Value: signature + "\n\n" + item.Documentation.Value}, Range: &selected}
				}
			}
		}
	}
	occurrence, ok := e.occurrence(uri, position)
	if !ok {
		return nil
	}
	document := e.snapshot.documents[uri]
	selected, _ := document.Index.Range(occurrence.Name.Span.Start.Offset, occurrence.Name.Span.End.Offset)
	detail := occurrence.Name.Text
	info := e.snapshot.packages[occurrence.ModulePath].Checked.Info
	key, _, _ := strings.Cut(info.InstructionUses[occurrence.Node], "@")
	if info.Objects[occurrence.Object].Kind == check.ObjectInstruction {
		key = info.ModulePath + "#" + detail
	}
	if op, ok := info.Instructions[key]; ok {
		detail = "asm op " + op.Key + " " + types.FormatSignature(info.TypeTable, op.Signature()) + " cost " + strconv.Itoa(int(op.Cost))
	} else if _, sig := e.functionDecl(occurrence.Key); sig != "" {
		detail = "func " + sig
	} else if typ := typeLabel(info, occurrence.Type); typ != "" {
		detail += " " + typ
	} else if occurrence.TypeText != "" {
		detail += " " + occurrence.TypeText
	}
	markdown := "```go\n" + detail + "\n```"
	if ops := info.AssemblyFunctions[occurrence.Object]; len(ops) > 0 {
		markdown += "\n\nRequires: " + strings.Join(ops, ", ")
	}
	if documentation := e.documentation(occurrence); documentation != "" {
		markdown += "\n\n" + documentation
	}
	return &Hover{Contents: MarkupContent{Kind: "markdown", Value: markdown}, Range: &selected}
}

func (e *Engine) documentation(occurrence indexedOccurrence) string {
	if occurrence.Occurrence == nil {
		return ""
	}
	modulePath := occurrence.Symbol.ModulePath
	if modulePath == "" {
		modulePath = occurrence.ModulePath
	}
	receiver := ""
	parts := strings.Split(occurrence.Key, "|")
	if len(parts) >= 4 && (parts[0] == "method" || parts[0] == "field") {
		modulePath, receiver = parts[1], parts[2]
	}
	sourceDoc, ok := e.snapshot.documentation.LookupComment(modulePath, receiver, occurrence.Name.Text)
	if !ok {
		return ""
	}
	return e.snapshot.renderComment(modulePath, sourceDoc)
}
