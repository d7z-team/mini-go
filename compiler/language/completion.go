package language

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/ast"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/runtime/bytecode"
)

func (e *Engine) Completion(uri DocumentURI, position Position) CompletionList {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return CompletionList{}
	}
	module := e.snapshot.analysisModule(document)
	pkg, ok := e.snapshot.packages[module]
	if !ok {
		return CompletionList{}
	}
	offset, err := document.Index.Offset(position)
	if err != nil {
		return CompletionList{}
	}
	info := pkg.Checked.Info
	if info == nil {
		return CompletionList{}
	}
	start := identifierStart(document.Text, offset)
	prefix := document.Text[start:offset]
	scope := scopeAt(pkg, document.Identity.Path, offset)
	if items, ok := e.importPaths(document, offset); ok {
		return CompletionList{Items: items}
	}
	if start > 0 && document.Text[start-1] == '.' {
		items := e.selectorCompletion(document, pkg, scope, start-1, prefix)
		sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
		return CompletionList{Items: items}
	}
	seen := map[string]bool{}
	var items []CompletionItem
	in, word := assemblyContext(pkg, document.Identity.Path, offset)
	if in {
		for _, op := range bytecode.OpcodeSpecs() {
			if op.Extension == "" && op.Op != "has_ops" {
				continue
			}
			if !matchesAssemblyOperands(pkg, op, word) {
				continue
			}
			items = append(items, instructionCompletion(op))
		}
	}
	for ; scope != nil; scope = info.Scopes[scope.Parent] {
		for name, id := range scope.Objects {
			object := info.Objects[id]
			if object.Kind == check.ObjectInstruction && !in || name == "_" || seen[name] || scope.Kind > check.ScopeFile && object.Definition.Span.Start.Offset > offset {
				continue
			}
			seen[name] = true
			items = append(items, e.objectItem(module, object))
		}
	}
	if prefix != "" {
		for _, item := range e.importCandidates(document, prefix, false) {
			if !seen[item.Label] {
				items = append(items, item)
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return CompletionList{Items: items}
}

func (e *Engine) ResolveCompletion(item CompletionItem) CompletionItem {
	parts := strings.SplitN(item.Data, "|", 3)
	if len(parts) == 3 {
		generation, err := strconv.ParseUint(parts[0], 10, 64)
		pkg, exists := e.snapshot.packages[parts[1]]
		if err == nil && generation == e.snapshot.generation && exists && pkg.Checked.Info != nil {
			object, found := pkg.Checked.Info.Objects[check.ObjectID(parts[2])]
			if !found {
				return item
			}
			item.Detail = typeLabel(pkg.Checked.Info, object.Type)
			if sourceDoc, ok := e.snapshot.documentation.LookupComment(parts[1], "", object.Name); ok && object.Scope == pkg.Checked.Info.PackageScope {
				item.Documentation = MarkupContent{Kind: "markdown", Value: e.snapshot.renderComment(parts[1], sourceDoc)}
			}
		}
	}
	if item.Documentation.Value == "" && item.Detail != "" {
		item.Documentation = MarkupContent{Kind: "markdown", Value: "```go\n" + item.Label + " " + item.Detail + "\n```"}
	}
	return item
}

func scopeAt(pkg analysis.Package, file string, offset int) *check.Scope {
	info := pkg.Checked.Info
	scope := info.Scopes[info.PackageScope]
	for _, f := range pkg.Checked.Program.Files {
		if f.Path == file && info.NodeScopes[f.NodeID] != 0 {
			scope = info.Scopes[info.NodeScopes[f.NodeID]]
		}
	}
	width := int(^uint(0) >> 1)
	ast.WalkNodeSpans(&pkg.Checked.Program, func(id ast.NodeID, span source.Span) {
		if span.Start.File != file || offset < span.Start.Offset || offset > span.End.Offset || span.End.Offset-span.Start.Offset > width {
			return
		}
		if inner := info.Scopes[info.NodeScopes[id]]; inner != nil {
			scope, width = inner, span.End.Offset-span.Start.Offset
		}
	})
	return scope
}

func identifierStart(text string, offset int) int {
	for offset > 0 {
		r, n := utf8.DecodeLastRuneInString(text[:offset])
		if !token.IsIdentifierPart(r) {
			break
		}
		offset -= n
	}
	return offset
}

func typeLabel(info *check.ProgramInfo, ref types.TypeRef) string {
	if !ref.Valid() {
		return ""
	}
	return types.GoTypeString(info.TypeTable, ref, func(module string) string {
		if module == "" || module == info.ModulePath {
			return ""
		}
		return path.Base(module)
	}, false)
}

func (e *Engine) objectItem(module string, object check.Object) CompletionItem {
	return CompletionItem{Label: object.Name, Kind: completionKind(object.Kind), Detail: typeLabel(e.snapshot.packages[module].Checked.Info, object.Type), SortText: object.Name, Data: fmt.Sprintf("%d|%s|%s", e.snapshot.generation, module, object.ID)}
}

func (e *Engine) selectorCompletion(d Document, pkg analysis.Package, scope *check.Scope, dot int, prefix string) []CompletionItem {
	info := pkg.Checked.Info
	var items []CompletionItem
	end := len(strings.TrimRight(d.Text[:dot], " \t"))
	name := d.Text[identifierStart(d.Text, end):end]
	var ref types.TypeRef
	if scope != nil {
		obj, ok := info.Lookup(scope.ID, name)
		if ok && obj.Kind == check.ObjectImport {
			dep := e.snapshot.packages[obj.ImportPath].Checked.Info
			if dep != nil {
				in, _ := assemblyContext(pkg, d.Identity.Path, dot)
				for n, id := range dep.Scopes[dep.PackageScope].Objects {
					allowed := token.IsExportedName(n)
					if dep.Objects[id].Kind == check.ObjectInstruction {
						allowed = in
					}
					if allowed && strings.HasPrefix(n, prefix) {
						items = append(items, e.objectItem(obj.ImportPath, dep.Objects[id]))
					}
				}
			}
			return items
		}
		ref = obj.Type
	}
	start := end
	ast.WalkExpressions(&pkg.Checked.Program, func(expr *ast.Expression) {
		if expr.Span.Start.File == d.Identity.Path && expr.Span.End.Offset == end && expr.Span.Start.Offset <= start {
			if t := info.Exprs[expr.NodeID].Type; t.Valid() {
				ref, start = t, expr.Span.Start.Offset
			}
		}
	})
	if !ref.Valid() {
		return nil
	}
	view, members := info.SelectorMembers(ref, prefix, func(module string) []check.DependencyExport {
		if dep := e.snapshot.packages[module].Checked.Info; dep != nil {
			return compiler.DependencyExports(dep)
		}
		return nil
	})
	for _, member := range members {
		item := CompletionItem{Label: member.Name, SortText: member.Name, Kind: 5, Detail: typeLabel(view, member.Type)}
		if member.Kind == check.SelectionMethod {
			item.Kind = 2
			item.Detail = signatureLabel(view, member.Name, member.Signature, nil).Label
		}
		items = append(items, item)
	}
	return items
}

func completionKind(kind check.ObjectKind) int {
	switch kind {
	case check.ObjectImport:
		return 9
	case check.ObjectInstruction:
		return 12
	case check.ObjectFunc:
		return 3
	case check.ObjectVar:
		return 6
	case check.ObjectConst:
		return 14
	case check.ObjectType, check.ObjectTypeParam:
		return 7
	case check.ObjectField:
		return 5
	default:
		return 13
	}
}

func (e *Engine) SignatureHelp(uri DocumentURI, position Position) *SignatureHelp {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	offset, err := document.Index.Offset(position)
	if err != nil {
		return nil
	}
	pkg, ok := e.snapshot.packages[e.snapshot.analysisModule(document)]
	if !ok {
		return nil
	}
	var call *ast.Expression
	ast.WalkExpressions(&pkg.Checked.Program, func(expression *ast.Expression) {
		if expression.Kind != ast.ExprCall || expression.Callee == nil || expression.Span.Start.File != document.Identity.Path ||
			offset < expression.Callee.Span.End.Offset || offset > expression.Span.End.Offset {
			return
		}
		if call == nil || expression.Span.End.Offset-expression.Span.Start.Offset < call.Span.End.Offset-call.Span.Start.Offset {
			call = expression
		}
	})
	if call == nil {
		return nil
	}
	info := pkg.Checked.Info
	calleeInfo, ok := info.Exprs[call.Callee.NodeID]
	if !ok {
		return nil
	}
	signature, callable := info.Relations.View(calleeInfo.Type).Function()
	if !callable {
		return nil
	}
	active := 0
	for _, argument := range call.Args {
		if argument.Span.Start.Offset >= offset {
			break
		}
		active++
		if offset <= argument.Span.End.Offset {
			active--
			break
		}
	}
	if len(signature.Params) != 0 && active >= len(signature.Params) {
		active = len(signature.Params) - 1
	}
	label := strings.TrimSpace(document.Text[call.Callee.Span.Start.Offset:call.Callee.Span.End.Offset])
	candidate := e.snapshot.calleeOccurrence(uri, call.Callee)
	decl, _ := e.functionDecl(candidate.Key)
	signatureInfo := signatureLabel(info, label, signature, decl)
	if documentation := e.documentation(candidate); documentation != "" {
		signatureInfo.Documentation = MarkupContent{Kind: "markdown", Value: documentation}
	}
	return &SignatureHelp{Signatures: []SignatureInformation{signatureInfo}, ActiveParameter: active}
}

func (s *Snapshot) calleeOccurrence(uri DocumentURI, expr *ast.Expression) indexedOccurrence {
	for expr != nil && (expr.Kind == ast.ExprIndex || expr.Kind == ast.ExprIndexList) {
		expr = expr.Operand
	}
	if expr != nil && (expr.Kind == ast.ExprIdent || expr.Kind == ast.ExprSelector) {
		items := s.occurrences[uri]
		offset := expr.NameID.Span.Start.Offset
		i := sort.Search(len(items), func(i int) bool { return items[i].Name.Span.Start.Offset >= offset })
		for ; i < len(items) && items[i].Name.Span.Start.Offset == offset; i++ {
			if items[i].Name.ID == expr.NameID.ID {
				return items[i]
			}
		}
	}
	return indexedOccurrence{}
}

func (e *Engine) functionDecl(key string) (*ast.FuncDecl, string) {
	loc, ok := e.snapshot.definition(key)
	if !ok {
		return nil, ""
	}
	doc := e.snapshot.documents[loc.URI]
	off, _ := doc.Index.Offset(loc.Range.Start)
	for _, f := range e.snapshot.packages[e.snapshot.analysisModule(doc)].Checked.Program.Files {
		if f.Path != doc.Identity.Path {
			continue
		}
		for _, decl := range f.Decls {
			if fn := decl.Func; fn != nil && fn.NameID.Span.Start.Offset == off {
				end := fn.Body.Span.Start.Offset
				if end > off && end <= len(doc.Text) {
					return fn, strings.TrimSpace(doc.Text[off:end])
				}
				return fn, ""
			}
		}
	}
	return nil, ""
}

func signatureLabel(info *check.ProgramInfo, name string, sig types.FunctionSignature, decl *ast.FuncDecl) SignatureInformation {
	var out SignatureInformation
	var params, results []string
	for i, param := range sig.Params {
		label := typeLabel(info, param.Type)
		if sig.Variadic && i == len(sig.Params)-1 {
			label = "..." + strings.TrimPrefix(label, "[]")
		}
		if decl != nil && i < len(decl.Params) && decl.Params[i].Name != "" {
			label = decl.Params[i].Name + " " + label
		}
		params = append(params, label)
		out.Parameters = append(out.Parameters, ParameterInformation{Label: label})
	}
	out.Label = name + "(" + strings.Join(params, ", ") + ")"
	for _, t := range sig.Results {
		results = append(results, typeLabel(info, t))
	}
	switch len(results) {
	case 0:
	case 1:
		out.Label += " " + results[0]
	default:
		out.Label += " (" + strings.Join(results, ", ") + ")"
	}
	return out
}
