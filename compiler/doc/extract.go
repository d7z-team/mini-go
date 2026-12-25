package doc

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/scanner"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	tokenpkg "github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

func Build(request BuildRequest) (Catalog, error) {
	selected := make(map[string]bool, len(request.Packages))
	for _, modulePath := range request.Packages {
		modulePath = strings.TrimSpace(modulePath)
		if modulePath == "" {
			return Catalog{}, errors.New("empty documentation package path")
		}
		if _, ok := request.Workspace.Packages[modulePath]; !ok {
			return Catalog{}, fmt.Errorf("documentation package %q was not checked", modulePath)
		}
		selected[modulePath] = true
	}
	catalog := Catalog{Target: request.Workspace.Target, Diagnostics: append([]source.Diagnostic(nil), request.Workspace.Diagnostics...)}
	paths := make([]string, 0, len(request.Workspace.Packages))
	for modulePath := range request.Workspace.Packages {
		if !workspace.IsPrivateStandardPath(modulePath) {
			paths = append(paths, modulePath)
		}
	}
	sort.Strings(paths)
	for _, modulePath := range paths {
		if pkg, ok := request.Reuse[modulePath]; ok {
			pkg.Generate = selected[modulePath]
			catalog.Packages = append(catalog.Packages, pkg)
			continue
		}
		pkg, err := extractPackage(modulePath, request.Workspace.Packages[modulePath], selected[modulePath])
		if err != nil {
			return Catalog{}, err
		}
		catalog.Packages = append(catalog.Packages, pkg)
	}
	return catalog, nil
}

func extractPackage(modulePath string, input analysis.Package, generate bool) (Package, error) {
	info := input.Checked.Info
	if info == nil {
		return Package{}, fmt.Errorf("package %q has no semantic information", modulePath)
	}
	pkg := Package{ModulePath: modulePath, Name: info.Package, Generate: generate, Imports: map[string]string{}}
	documents := make(map[string]parser.Syntax, len(input.Documents))
	comments := make(map[string]commentIndex, len(input.Documents))
	for _, inputDocument := range input.Documents {
		document := inputDocument.Syntax()
		documents[document.File.Path] = document
		comments[document.File.Path] = indexComments(document)
		packageOffset := document.Program.PackageID.Span.Start.Offset
		if len(document.Tokens) != 0 {
			packageOffset = document.Tokens[0].Span.Start.Offset
		}
		if packageDoc := comments[document.File.Path].leading(packageOffset); packageDoc.Text != "" {
			if pkg.Doc.Text != "" {
				pkg.Doc.Text += "\n\n"
			}
			if pkg.Doc.Key == "" {
				pkg.Doc = packageDoc
			} else {
				pkg.Doc.Text += packageDoc.Text
			}
		}
	}
	for _, file := range input.Checked.Program.Files {
		if strings.HasSuffix(file.Path, ".mrpc") {
			continue
		}
		document, ok := documents[file.Path]
		if !ok {
			return Package{}, fmt.Errorf("package %q is missing lossless document %q", modulePath, file.Path)
		}
		index := comments[file.Path]
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclImport {
				if binding, ok := info.ImportBinding(decl.NodeID); ok {
					pkg.Imports[binding.Name] = binding.ImportPath
				}
				continue
			}
			symbols := extractDeclaration(modulePath, decl, document, index, info)
			pkg.Symbols = append(pkg.Symbols, symbols...)
		}
	}
	attachMethods(&pkg)
	for _, document := range input.Documents {
		index := comments[document.File.Path]
		for _, group := range index.groups {
			pkg.Notes = append(pkg.Notes, extractNotes(group.comment)...)
		}
	}
	sort.SliceStable(pkg.Notes, func(i, j int) bool {
		left, right := pkg.Notes[i], pkg.Notes[j]
		if left.Span.Start.File != right.Span.Start.File {
			return left.Span.Start.File < right.Span.Start.File
		}
		if left.Span.Start.Offset != right.Span.Start.Offset {
			return left.Span.Start.Offset < right.Span.Start.Offset
		}
		if left.Marker != right.Marker {
			return left.Marker < right.Marker
		}
		return left.UID < right.UID
	})
	sort.SliceStable(pkg.Symbols, func(i, j int) bool {
		if pkg.Symbols[i].Name != pkg.Symbols[j].Name {
			return pkg.Symbols[i].Name < pkg.Symbols[j].Name
		}
		return pkg.Symbols[i].Kind < pkg.Symbols[j].Kind
	})
	return pkg, nil
}

func extractDeclaration(modulePath string, decl ast.Decl, document parser.Syntax, comments commentIndex, info *check.ProgramInfo) []Symbol {
	groupDoc := comments.leading(decl.Span.Start.Offset)
	switch decl.Kind {
	case ast.DeclConst, ast.DeclVar:
		value := decl.Var
		kind := "var"
		objectKind := check.ObjectVar
		if decl.Kind == ast.DeclConst {
			value, kind = decl.Const, "const"
			objectKind = check.ObjectConst
		}
		out := make([]Symbol, 0, len(value.Names))
		for i, name := range value.Names {
			identifier := value.NameIDs[i]
			doc := comments.leading(identifier.Span.Start.Offset)
			if doc.Text == "" {
				doc = comments.trailing(decl.Span)
			}
			if doc.Text == "" {
				doc = groupDoc
			}
			symbol := Symbol{Key: analysis.SymbolKey{ModulePath: modulePath, Kind: objectKind, Name: name}, Kind: kind, Name: name, Exported: exported(name), Doc: doc, Span: identifier.Span}
			if object, ok := info.Lookup(info.PackageScope, name); ok {
				symbol.CanonicalType = types.FormatWithTable(info.TypeTable, object.Type)
				if kind == "const" {
					if exact, found := info.ConstObjects[object.ID]; found {
						symbol.Exact = exact.ExactText()
					}
				}
			}
			if len(value.Names) == 1 && decl.Span.End.Offset > identifier.Span.End.Offset {
				symbol.DisplaySignature = kind + " " + sourceSlice(document, source.Span{Start: identifier.Span.Start, End: decl.Span.End})
			} else {
				symbol.DisplaySignature = kind + " " + name
				if value.Type.Kind != ast.TypeInvalid {
					symbol.DisplaySignature += " " + sourceSlice(document, value.Type.Span)
				}
				if symbol.Exact != "" {
					symbol.DisplaySignature += " = " + symbol.Exact
				} else if len(value.Values) == len(value.Names) {
					symbol.DisplaySignature += " = " + sourceSlice(document, value.Values[i].Span)
				}
			}
			symbol.Deprecated = deprecatedText(doc.Text)
			out = append(out, symbol)
		}
		return out
	case ast.DeclType:
		doc := comments.leading(decl.Type.NameID.Span.Start.Offset)
		if doc.Text == "" {
			doc = groupDoc
		}
		symbol := Symbol{Key: analysis.SymbolKey{ModulePath: modulePath, Kind: check.ObjectType, Name: decl.Type.Name}, Kind: "type", Name: decl.Type.Name, Exported: exported(decl.Type.Name), Doc: doc, Span: decl.Type.NameID.Span}
		if object, ok := info.Lookup(info.PackageScope, decl.Type.Name); ok {
			symbol.CanonicalType = types.FormatWithTable(info.TypeTable, object.Type)
		}
		symbol.DisplaySignature = typeSignature(decl.Type, document)
		symbol.Deprecated = deprecatedText(doc.Text)
		symbol.TypeParameters = extractTypeParameters(decl.Type.TypeParams, document)
		symbol.Members = extractMembers(decl.Type.Type, document, comments)
		return []Symbol{symbol}
	case ast.DeclInstruction:
		id := decl.Instruction.NameID
		return []Symbol{{
			Key:  analysis.SymbolKey{ModulePath: modulePath, Kind: check.ObjectInstruction, Name: id.Text},
			Kind: "asm op", Name: id.Text, Exported: true, Span: id.Span,
			DisplaySignature: sourceSlice(document, decl.Span), Doc: groupDoc, Deprecated: deprecatedText(groupDoc.Text),
		}}
	case ast.DeclFunc:
		doc := groupDoc
		kind, receiver := "func", ""
		if field := decl.Func.Receiver; field != nil {
			receiver = field.Type.BaseName()
			if field.Type.Kind == ast.TypePointer {
				receiver = "*" + receiver
			}
			kind = "method"
		}
		end := decl.Func.Body.Span.Start.Offset
		if end <= decl.Span.Start.Offset || end > len(document.File.Text) {
			end = decl.Span.End.Offset
		}
		signature := strings.TrimSpace(document.File.Text[decl.Span.Start.Offset:end])
		symbol := Symbol{Key: analysis.SymbolKey{ModulePath: modulePath, Kind: check.ObjectFunc, Name: decl.Func.Name, Receiver: receiver}, Kind: kind, Name: decl.Func.Name, Receiver: receiver, Exported: exported(decl.Func.Name), DisplaySignature: signature, Doc: doc, Deprecated: deprecatedText(doc.Text), Span: decl.Func.NameID.Span}
		symbol.TypeParameters = extractTypeParameters(decl.Func.TypeParams, document)
		if objectID, ok := info.Functions[decl.Func.NodeID]; ok {
			if object, found := info.Object(objectID); found {
				symbol.CanonicalType = types.FormatWithTable(info.TypeTable, object.Type)
			}
		} else if object, ok := info.Lookup(info.PackageScope, decl.Func.Name); ok {
			symbol.CanonicalType = types.FormatWithTable(info.TypeTable, object.Type)
		}
		return []Symbol{symbol}
	}
	return nil
}

// Keep type parameters, aliases and interface constraints in the signature.
// Fields and methods have their own entries below the type.
func typeSignature(decl *ast.TypeDecl, document parser.Syntax) string {
	typ := decl.Type
	span := source.Span{Start: decl.NameID.Span.Start, End: typ.Span.End}
	if len(typ.Fields) == 0 && len(typ.Methods) == 0 {
		return "type " + sourceSlice(document, span)
	}
	var parts []string
	for _, embed := range typ.Embeds {
		parts = append(parts, sourceSlice(document, embed.Span))
	}
	if terms := typ.Terms; len(terms) > 0 {
		parts = append(parts, sourceSlice(document, source.Span{Start: terms[0].Span.Start, End: terms[len(terms)-1].Span.End}))
	}
	parts = append(parts, "...")
	prefix := document.File.Text[span.Start.Offset:typ.Span.Start.Offset]
	return "type " + prefix + string(typ.Kind) + " { " + strings.Join(parts, "; ") + " }"
}

func extractMembers(typ ast.TypeExpr, document parser.Syntax, comments commentIndex) []Member {
	var out []Member
	for _, field := range typ.Fields {
		name := field.StructName()
		memberSpan := field.Span
		signature := sourceSlice(document, field.Type.Span)
		if field.Name != "" {
			signature = field.Name + " " + signature
		}
		var tag string
		if rest := tokensFrom(document, memberSpan.End.Offset); len(rest) > 0 && rest[0].Kind == tokenpkg.String {
			tag = rest[0].Lexeme
			memberSpan.End = rest[0].Span.End
			signature += " " + tag
		}
		doc := comments.leading(field.Span.Start.Offset)
		if trailing := comments.trailing(memberSpan); trailing.Text != "" {
			doc = trailing
		}
		out = append(out, Member{Kind: "field", Name: name, Signature: signature, Exported: exported(name), Embedded: field.Name == "", RawTag: tag, Tag: string(field.Tag), Doc: doc, Span: memberSpan})
	}
	for _, method := range typ.Methods {
		doc := comments.leading(method.NameID.Span.Start.Offset)
		out = append(out, Member{
			Kind:      "method",
			Name:      method.Name,
			Signature: methodSignature(document, method.NameID.Span),
			Exported:  exported(method.Name),
			Doc:       doc,
			Span:      method.NameID.Span,
		})
	}
	return out
}

func extractTypeParameters(parameters []ast.TypeParam, document parser.Syntax) []TypeParameter {
	out := make([]TypeParameter, 0, len(parameters))
	for _, parameter := range parameters {
		out = append(out, TypeParameter{Name: parameter.Name, Constraint: sourceSlice(document, parameter.Constraint.Span)})
	}
	return out
}

func attachMethods(pkg *Package) {
	methods := make(map[string][]Symbol)
	out := make([]Symbol, 0, len(pkg.Symbols))
	for _, symbol := range pkg.Symbols {
		if symbol.Kind == "method" {
			name := strings.TrimPrefix(symbol.Receiver, "*")
			methods[name] = append(methods[name], symbol)
			continue
		}
		out = append(out, symbol)
	}
	pkg.Symbols = out
	for i := range pkg.Symbols {
		pkg.Symbols[i].Methods = append(pkg.Symbols[i].Methods, methods[pkg.Symbols[i].Name]...)
		sort.Slice(pkg.Symbols[i].Methods, func(a, b int) bool { return pkg.Symbols[i].Methods[a].Name < pkg.Symbols[i].Methods[b].Name })
	}
}

func sourceSlice(document parser.Syntax, span source.Span) string {
	if !span.Valid() || span.Start.Offset < 0 || span.End.Offset > len(document.File.Text) {
		return ""
	}
	return strings.TrimSpace(document.File.Text[span.Start.Offset:span.End.Offset])
}

func tokensFrom(document parser.Syntax, start int) []scanner.Token {
	i := sort.Search(len(document.Tokens), func(i int) bool {
		return document.Tokens[i].Span.Start.Offset >= start
	})
	return document.Tokens[i:]
}

func methodSignature(document parser.Syntax, span source.Span) string {
	depth := 0
	for _, tok := range tokensFrom(document, span.End.Offset) {
		if depth == 0 && (tok.Kind == tokenpkg.Semicolon || tok.Kind == tokenpkg.Rbrace) {
			break
		}
		switch tok.Kind {
		case tokenpkg.Lparen, tokenpkg.Lbrack, tokenpkg.Lbrace:
			depth++
		case tokenpkg.Rparen, tokenpkg.Rbrack, tokenpkg.Rbrace:
			depth--
		}
		span.End = tok.Span.End
	}
	return sourceSlice(document, span)
}

func exported(name string) bool {
	return tokenpkg.IsExportedName(strings.TrimPrefix(name, "*"))
}
