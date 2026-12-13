package parser

import (
	"strconv"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/types"
)

// In a type declaration [N*M] and [f(N)] are array lengths unless
// a comma or an unambiguous type term makes them type parameter lists.
func (p *parser) startsTypeParameters() bool {
	if !p.at(token.Lbrack) || p.peek(1).Kind != token.Ident {
		return false
	}
	switch p.peek(2).Kind {
	case token.Mul, token.Lparen:
		probe := *p
		probe.pos += 2
		probe.diagnostics = nil
		terms := probe.parseInterfaceTerms()
		if len(probe.diagnostics) != 0 {
			return false
		}
		if probe.at(token.Comma) {
			return true
		}
		if probe.at(token.Rbrack) {
			for _, term := range terms {
				typ := term.Type
				for typ.Kind == ast.TypePointer && typ.Elem != nil {
					typ = *typ.Elem
				}
				if term.Approx || typ.Kind != ast.TypeName && typ.Kind != ast.TypeInstance {
					return true
				}
			}
		}
		return false
	case token.Comma, token.Tilde:
		return true
	default:
		return startsType(p.peek(2).Kind)
	}
}

func (p *parser) parseTypeParams() []ast.TypeParam {
	if !p.at(token.Lbrack) {
		return nil
	}
	p.advance()
	var params []ast.TypeParam
	seen := map[string]struct{}{}
	for !p.at(token.Rbrack) && !p.at(token.EOF) {
		start := p.current()
		names := []scanner.Token{p.expect(token.Ident, "parser.type_param.name", "expected type parameter name")}
		for p.at(token.Comma) && p.peek(1).Kind == token.Ident && p.peek(2).Kind != token.Rbrack {
			p.advance()
			names = append(names, p.advance())
		}
		constraint := p.parseTypeConstraint()
		for _, name := range names {
			if name.Lexeme == "_" {
				// Blank type parameters occupy a position but introduce no binding.
			} else if _, exists := seen[name.Lexeme]; exists {
				p.add("parser.type_param.duplicate", "duplicate type parameter name", name.Span)
			} else {
				seen[name.Lexeme] = struct{}{}
			}
			params = append(params, ast.TypeParam{
				Name:       name.Lexeme,
				NameID:     identifier(name),
				Constraint: constraint,
				Span:       spanJoin(start.Span, constraint.Span),
			})
		}
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.Rbrack, "parser.type_param.close", "expected ] after type parameters")
	return params
}

func (p *parser) parseTypeConstraint() ast.TypeExpr {
	terms := p.parseInterfaceTerms()
	if len(terms) == 1 && !terms[0].Approx {
		return terms[0].Type
	}
	return ast.TypeExpr{Kind: ast.TypeInterface, Terms: terms, Span: spanJoin(terms[0].Span, terms[len(terms)-1].Span)}
}

func (p *parser) parseSignature() ([]ast.Field, []ast.Field) {
	params := p.parseParameterList()
	var results []ast.Field
	if p.at(token.Lparen) {
		results = p.parseParameterList()
	} else if p.canStartType() {
		results = []ast.Field{{Type: p.parseType()}}
	}
	return params, results
}

func (p *parser) parseParameterList() []ast.Field {
	p.expect(token.Lparen, "parser.params", "expected (")
	fields := p.parseFieldGroup(token.Rparen, true)
	p.expect(token.Rparen, "parser.params", "expected )")
	return fields
}

func (p *parser) parseFieldGroup(end token.Kind, parameters bool) []ast.Field {
	var fields []ast.Field
	for !p.at(end) && !p.at(token.EOF) {
		before := p.pos
		// In (a, b T) the first identifier is a name, but in (A, B[T])
		// it is a type. Delay that choice until the end of the group.
		var names []scanner.Token
		for p.at(token.Ident) && p.peek(1).Kind == token.Comma {
			names = append(names, p.advance())
			p.advance()
		}
		named := p.fieldStartsWithName()
		if named {
			names = append(names, p.advance())
		} else if len(names) != 0 {
			if !parameters {
				p.errorAtCurrent("parser.field.type", "expected type for named fields")
			}
			for _, name := range names {
				typ := ast.TypeExpr{Kind: ast.TypeName, Name: name.Lexeme, NameID: identifier(name), Span: name.Span}
				fields = append(fields, ast.Field{Type: typ, Span: typ.Span})
			}
			names = nil
			if p.at(end) {
				break
			}
		}

		start := p.current()
		if !parameters && !named && (p.at(token.Lparen) || p.at(token.Mul) && p.peek(1).Kind == token.Lparen) {
			p.errorAtCurrent("parser.field.embedded", "cannot parenthesize embedded type")
		}
		variadic := parameters && p.match(token.Ellipsis)
		typ := p.parseType()
		if variadic {
			elem := typ
			typ = ast.TypeExpr{Kind: ast.TypeSlice, Elem: &elem, Span: spanJoin(start.Span, elem.Span)}
		}
		field := ast.Field{Type: typ, Variadic: variadic, Span: typ.Span}
		if !parameters && p.at(token.String) {
			tag := p.advance()
			decoded, err := strconv.Unquote(tag.Lexeme)
			field.Tag = types.ByteString(decoded)
			if err != nil {
				p.add("parser.literal.string", "invalid field tag", tag.Span)
			}
		}
		if named {
			// A grouped declaration shares its documentation and type.
			// NameID retains the individual identifier's position.
			field.Span = spanJoin(names[0].Span, typ.Span)
			for _, name := range names {
				field.Name, field.NameID = name.Lexeme, identifier(name)
				fields = append(fields, field)
			}
		} else {
			fields = append(fields, field)
		}
		if parameters {
			if !p.match(token.Comma) {
				break
			}
		} else {
			p.expectSeparator(end)
		}
		p.ensureProgress(before, "parser.progress.field", exprEnd)
	}
	if parameters && len(fields) > 1 {
		named := fields[0].Name != ""
		for _, field := range fields[1:] {
			if (field.Name != "") != named {
				p.add("parser.params.mixed", "cannot mix named and unnamed parameters", field.Span)
				break
			}
		}
	}
	return fields
}

func (p *parser) fieldStartsWithName() bool {
	if !p.at(token.Ident) {
		return false
	}
	// A bracketed suffix is either type arguments or the beginning of
	// an array/slice type. Only the latter is followed by an element type.
	next := p.pos + 1
	if p.peek(1).Kind == token.Lbrack {
		depth := 0
		for next < p.lexical.TokenCount() {
			kind := p.lexical.TokenKind(next)
			next++
			if kind == token.Lbrack {
				depth++
			} else if kind == token.Rbrack {
				depth--
				if depth == 0 {
					break
				}
			}
		}
	}
	kind := p.peek(next - p.pos).Kind
	return kind == token.Ellipsis || startsType(kind)
}

func (p *parser) parseType() ast.TypeExpr {
	if !p.enterNest("parser.type.depth", "type nesting too deep") {
		return ast.TypeExpr{Kind: ast.TypeInvalid, Span: p.current().Span}
	}
	defer p.leaveNest()
	start := p.current()
	switch start.Kind {
	case token.Lparen:
		p.advance()
		typ := p.parseType()
		end := p.expect(token.Rparen, "parser.type.paren", "expected ) after type")
		typ.Span = spanJoin(startSpan(start), end.Span)
		return typ
	case token.Ident:
		p.advance()
		name := start.Lexeme
		nameID := identifier(start)
		qualifierID := ast.Identifier{}
		if p.match(token.Period) {
			part := p.expect(token.Ident, "parser.type.selector", "expected selector")
			name += "." + part.Lexeme
			qualifierID = nameID
			nameID = identifier(part)
		}
		base := ast.TypeExpr{Kind: ast.TypeName, Name: name, NameID: nameID, QualifierID: qualifierID, Span: spanJoin(start.Span, p.previous().Span)}
		if !p.match(token.Lbrack) {
			return base
		}
		var args []ast.TypeExpr
		if p.at(token.Rbrack) {
			p.errorAtCurrent("parser.type_args.empty", "expected type argument")
		}
		for !p.at(token.Rbrack) && !p.at(token.EOF) {
			args = append(args, p.parseType())
			if !p.match(token.Comma) {
				break
			}
		}
		end := p.expect(token.Rbrack, "parser.type_args.close", "expected ] after type arguments")
		return ast.TypeExpr{Kind: ast.TypeInstance, Base: &base, TypeArgs: args, Span: spanJoin(base.Span, end.Span)}
	case token.Mul:
		p.advance()
		elem := p.parseType()
		return ast.TypeExpr{Kind: ast.TypePointer, Elem: &elem, Span: spanJoin(startSpan(start), elem.Span)}
	case token.Lbrack:
		p.advance()
		if p.match(token.Rbrack) {
			elem := p.parseType()
			return ast.TypeExpr{Kind: ast.TypeSlice, Elem: &elem, Span: spanJoin(startSpan(start), elem.Span)}
		}
		if p.match(token.Ellipsis) {
			p.expect(token.Rbrack, "parser.type.array", "expected ] after array length")
			elem := p.parseType()
			return ast.TypeExpr{Kind: ast.TypeArray, LenInfer: true, Elem: &elem, Span: spanJoin(startSpan(start), elem.Span)}
		}
		length := p.parseExpression(1)
		p.expect(token.Rbrack, "parser.type.array", "expected ] after array length")
		elem := p.parseType()
		return ast.TypeExpr{Kind: ast.TypeArray, Len: &length, Elem: &elem, Span: spanJoin(startSpan(start), elem.Span)}
	case token.Map:
		p.advance()
		p.expect(token.Lbrack, "parser.type.map", "expected [ after map")
		key := p.parseType()
		p.expect(token.Rbrack, "parser.type.map", "expected ] after map key")
		elem := p.parseType()
		return ast.TypeExpr{Kind: ast.TypeMap, Key: &key, Elem: &elem, Span: spanJoin(startSpan(start), elem.Span)}
	case token.Chan:
		p.advance()
		direction := ""
		if p.match(token.Arrow) {
			direction = "send"
		}
		elem := p.parseType()
		return ast.TypeExpr{Kind: ast.TypeChan, Elem: &elem, Direction: direction, Span: spanJoin(startSpan(start), elem.Span)}
	case token.Arrow:
		p.advance()
		p.expect(token.Chan, "parser.type.chan", "expected chan after <-")
		elem := p.parseType()
		return ast.TypeExpr{Kind: ast.TypeChan, Elem: &elem, Direction: "recv", Span: spanJoin(startSpan(start), elem.Span)}
	case token.Func:
		p.advance()
		params, results := p.parseSignature()
		return ast.TypeExpr{Kind: ast.TypeFunc, Params: params, Results: results, Span: spanJoin(start.Span, p.previous().Span)}
	case token.Struct:
		return p.parseStructType()
	case token.Interface:
		return p.parseInterfaceType()
	}
	p.errorAtCurrent("parser.type", "expected type")
	if !p.at(token.EOF) {
		p.advance()
	}
	return ast.TypeExpr{Kind: ast.TypeInvalid, Span: startSpan(start)}
}

func (p *parser) parseStructType() ast.TypeExpr {
	start := p.expect(token.Struct, "parser.type.struct", "expected struct")
	p.expect(token.Lbrace, "parser.type.struct", "expected { after struct")
	fields := p.parseFieldGroup(token.Rbrace, false)
	end := p.expect(token.Rbrace, "parser.type.struct", "expected } after struct fields")
	return ast.TypeExpr{Kind: ast.TypeStruct, Fields: fields, Span: join(start, end)}
}

func (p *parser) parseInterfaceType() ast.TypeExpr {
	start := p.expect(token.Interface, "parser.type.interface", "expected interface")
	p.expect(token.Lbrace, "parser.type.interface", "expected { after interface")
	var methods []ast.FuncDecl
	var embeds []ast.TypeExpr
	var terms []ast.TypeTerm
	for !p.at(token.Rbrace) && !p.at(token.EOF) {
		before := p.pos
		p.consumeSemicolons()
		if p.at(token.Rbrace) {
			break
		}
		if p.at(token.Ident) && p.peek(1).Kind == token.Lparen {
			name := p.advance()
			params, results := p.parseSignature()
			methods = append(methods, ast.FuncDecl{Name: name.Lexeme, NameID: identifier(name), Params: params, Results: results})
		} else {
			parsedTerms := p.parseInterfaceTerms()
			if len(parsedTerms) == 1 && !parsedTerms[0].Approx {
				embeds = append(embeds, parsedTerms[0].Type)
			} else if len(terms) != 0 {
				embeds = append(embeds, ast.TypeExpr{Kind: ast.TypeInterface, Terms: parsedTerms, Span: spanJoin(parsedTerms[0].Span, parsedTerms[len(parsedTerms)-1].Span)})
			} else {
				terms = append(terms, parsedTerms...)
			}
		}
		p.expectSeparator(token.Rbrace)
		p.ensureProgress(before, "parser.progress.interface", exprEnd)
	}
	end := p.expect(token.Rbrace, "parser.type.interface", "expected } after interface")
	return ast.TypeExpr{Kind: ast.TypeInterface, Methods: methods, Embeds: embeds, Terms: terms, Span: join(start, end)}
}

func (p *parser) parseInterfaceTerms() []ast.TypeTerm {
	var terms []ast.TypeTerm
	for {
		start := p.current().Span
		approx := p.match(token.Tilde)
		typ := p.parseType()
		terms = append(terms, ast.TypeTerm{Type: typ, Approx: approx, Span: spanJoin(start, typ.Span)})
		if !p.match(token.Or) {
			break
		}
	}
	return terms
}
