package language

import (
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/scanner"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/token"
)

var (
	SemanticTokenTypes     = []string{"namespace", "type", "typeParameter", "parameter", "variable", "property", "function", "method", "keyword", "comment", "string", "number", "operator"}
	SemanticTokenModifiers = []string{"declaration", "readonly"}
)

func (e *Engine) SemanticTokens(uri DocumentURI, selected *Range) SemanticTokens {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return SemanticTokens{Data: []uint32{}}
	}
	pkg := e.snapshot.packages[e.snapshot.analysisModule(document)]
	info := pkg.Checked.Info
	parameters := map[check.ObjectID]bool{}
	for _, file := range pkg.Checked.Program.Files {
		if file.Path != document.Identity.Path {
			continue
		}
		for _, decl := range file.Decls {
			if fn := decl.Func; fn != nil {
				for _, param := range fn.Params {
					parameters[info.NameDefs[param.NameID.ID]] = true
				}
				if fn.Receiver != nil {
					parameters[info.NameDefs[fn.Receiver.NameID.ID]] = true
				}
			}
		}
	}

	// Both lexer elements and semantic occurrences are in source order.
	// Resolve identifiers as we encode, without sorting overlapping token lists.
	scanned := scanner.Scan(document.Identity.Path, document.Text)
	occurrences := e.snapshot.occurrences[uri]
	data := make([]uint32, 0, len(scanned.Tokens)*5)
	var previous Position
	for _, element := range scanned.Elements {
		kind, modifiers := -1, 0
		switch element.Kind {
		case scanner.ElementLineComment, scanner.ElementBlockComment:
			kind = 9
		case scanner.ElementToken:
			switch element.Token {
			case token.Ident:
				kind = 4
				for len(occurrences) > 0 && occurrences[0].Name.Span.Start.Offset <= element.Span.Start.Offset {
					occ := occurrences[0]
					occurrences = occurrences[1:]
					if occ.Name.Span.Start.Offset == element.Span.Start.Offset {
						kind, modifiers = e.identifierToken(occ, info, parameters)
					}
				}
			case token.String, token.Char:
				kind = 10
			case token.Int, token.Float, token.Imag:
				kind = 11
			case token.Add, token.Sub, token.Mul, token.Quo, token.Rem, token.And, token.Or, token.Xor,
				token.Shl, token.Shr, token.AndNot, token.Assign, token.Define, token.Eq, token.Ne,
				token.Lt, token.Le, token.Gt, token.Ge, token.Land, token.Lor, token.Not, token.Arrow,
				token.Inc, token.Dec, token.Tilde, token.AddAssign, token.SubAssign, token.MulAssign,
				token.QuoAssign, token.RemAssign, token.AndAssign, token.OrAssign, token.XorAssign,
				token.ShlAssign, token.ShrAssign, token.AndNotAssign:
				kind = 12
			default:
				if token.IsKeyword(element.Token) {
					kind = 8
				}
			}
		}
		if kind < 0 || !element.Span.Valid() {
			continue
		}
		span, err := document.Index.Range(element.Span.Start.Offset, element.Span.End.Offset)
		if err != nil || span.Start.Line != span.End.Line || span.Start == span.End || selected != nil && !RangesOverlap(span, *selected) {
			continue
		}
		line, col := span.Start.Line-previous.Line, span.Start.Character
		if line == 0 {
			col -= previous.Character
		}
		data = append(data, uint32(line), uint32(col), uint32(span.End.Character-span.Start.Character), uint32(kind), uint32(modifiers))
		previous = span.Start
	}
	return SemanticTokens{ResultID: e.snapshot.resultIDs[uri], Data: data}
}

func (e *Engine) identifierToken(occurrence indexedOccurrence, info *check.ProgramInfo, parameters map[check.ObjectID]bool) (kind, modifiers int) {
	kind = 4
	if occurrence.Role == ast.NameDefinition {
		modifiers |= 1
	}
	object, found := info.Objects[occurrence.Object]
	if occurrence.Role == ast.NameSelector && strings.HasPrefix(occurrence.Key, "export|") {
		if dep := e.snapshot.packages[occurrence.Symbol.ModulePath].Checked.Info; dep != nil {
			object, found = dep.Lookup(dep.PackageScope, occurrence.Name.Text)
		}
	}
	switch {
	case strings.HasPrefix(occurrence.Key, "field|"):
		kind = 5
	case strings.HasPrefix(occurrence.Key, "method|"):
		kind = 7
	case !found && occurrence.Role == ast.NameDefinition && occurrence.Name.Text == info.Package:
		kind = 0
	case found:
		switch object.Kind {
		case check.ObjectImport:
			kind = 0
		case check.ObjectVar:
			if parameters[object.ID] {
				kind = 3
			}
		case check.ObjectType:
			kind = 1
		case check.ObjectTypeParam:
			kind = 2
		case check.ObjectField:
			kind = 5
		case check.ObjectFunc:
			kind = 6
		case check.ObjectConst:
			modifiers |= 2
		}
	}
	return kind, modifiers
}

func RangesOverlap(left, right Range) bool {
	if right.Start == right.End {
		return !positionLess(right.Start, left.Start) && !positionLess(left.End, right.Start)
	}
	return positionLess(left.Start, right.End) && positionLess(right.Start, left.End)
}

func positionLess(left, right Position) bool {
	return left.Line < right.Line || left.Line == right.Line && left.Character < right.Character
}

func (e *Engine) FoldingRanges(uri DocumentURI) []FoldingRange {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	result := scanner.Scan(document.Identity.Path, document.Text)
	var stack []Position
	var out []FoldingRange
	for _, scanned := range result.Tokens {
		position, err := document.Index.Position(scanned.Span.Start.Offset)
		if err != nil {
			continue
		}
		switch scanned.Kind {
		case token.Lbrace, token.Lparen, token.Lbrack:
			stack = append(stack, position)
		case token.Rbrace, token.Rparen, token.Rbrack:
			if len(stack) == 0 {
				continue
			}
			start := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if position.Line > start.Line {
				out = append(out, FoldingRange{StartLine: start.Line, StartCharacter: start.Character, EndLine: position.Line, EndCharacter: position.Character})
			}
		}
	}
	return out
}

func (e *Engine) SelectionRanges(uri DocumentURI, positions []Position) []SelectionRange {
	document, ok := e.snapshot.documents[uri]
	if !ok {
		return nil
	}
	whole, _ := document.Index.Range(0, len(document.Text))
	parsed := parser.ParseDocument(document.Identity.ModulePath, document.Identity.Path, document.Text)
	out := make([]SelectionRange, 0, len(positions))
	for _, position := range positions {
		offset, err := document.Index.Offset(position)
		var spans []source.Span
		if err == nil {
			ast.WalkSpans(&parsed.Program, func(span source.Span) {
				if span.Valid() && span.Start.Offset <= offset && offset < span.End.Offset {
					spans = append(spans, span)
				}
			})
		}
		sort.SliceStable(spans, func(i, j int) bool {
			return spans[i].End.Offset-spans[i].Start.Offset > spans[j].End.Offset-spans[j].Start.Offset
		})
		parent := &SelectionRange{Range: whole}
		for _, span := range spans {
			selected, err := document.Index.Range(span.Start.Offset, span.End.Offset)
			if err == nil && selected != parent.Range && !positionLess(selected.Start, parent.Range.Start) && !positionLess(parent.Range.End, selected.End) {
				parent = &SelectionRange{Range: selected, Parent: parent}
			}
		}
		if occurrence, found := e.occurrence(uri, position); found {
			selected, _ := document.Index.Range(occurrence.Name.Span.Start.Offset, occurrence.Name.Span.End.Offset)
			if selected != parent.Range && !positionLess(selected.Start, parent.Range.Start) && !positionLess(parent.Range.End, selected.End) {
				parent = &SelectionRange{Range: selected, Parent: parent}
			}
		}
		out = append(out, *parent)
	}
	return out
}
