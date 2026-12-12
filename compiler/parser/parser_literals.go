package parser

import (
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/token"
)

func (p *parser) literalExpression(scanned scanner.Token) ast.Expression {
	text := strings.ReplaceAll(scanned.Lexeme, "_", "")
	typ := literalType(scanned)
	switch scanned.Kind {
	case token.Int, token.Float, token.Imag:
		// Numeric source spelling remains exact until compiler constant evaluation.
		return ast.Expression{Kind: ast.ExprLiteral, Span: scanned.Span, Literal: text, Type: &typ}
	case token.String:
		value, err := strconv.Unquote(scanned.Lexeme)
		if err != nil {
			p.add("parser.literal.string", "invalid string literal", scanned.Span)
			return ast.Expression{Kind: ast.ExprInvalid, Span: scanned.Span}
		}
		return ast.Expression{Kind: ast.ExprLiteral, Span: scanned.Span, Literal: strconv.Quote(value), Type: &typ}
	case token.Char:
		literal := scanned.Lexeme
		if len(literal) < 2 {
			p.add("parser.literal.char", "invalid char literal", scanned.Span)
			return ast.Expression{Kind: ast.ExprInvalid, Span: scanned.Span}
		}
		value, _, tail, err := strconv.UnquoteChar(literal[1:len(literal)-1], '\'')
		if err != nil || tail != "" {
			p.add("parser.literal.char", "invalid char literal", scanned.Span)
			return ast.Expression{Kind: ast.ExprInvalid, Span: scanned.Span}
		}
		return ast.Expression{Kind: ast.ExprLiteral, Span: scanned.Span, Literal: strconv.FormatInt(int64(value), 10), Type: &typ}
	default:
		return ast.Expression{Kind: ast.ExprLiteral, Span: scanned.Span, Literal: scanned.Lexeme, Type: &typ}
	}
}

func literalType(scanned scanner.Token) ast.TypeExpr {
	switch scanned.Kind {
	case token.String:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "String", Span: scanned.Span}
	case token.Int:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "Int", Span: scanned.Span}
	case token.Float:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "Float64", Span: scanned.Span}
	case token.Imag:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "Complex128", Span: scanned.Span}
	case token.Char:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "Int32", Span: scanned.Span}
	default:
		return ast.TypeExpr{Kind: ast.TypeName, Name: "Any", Span: scanned.Span}
	}
}

func calleeType(callee ast.Expression) (ast.TypeExpr, bool) {
	if callee.Kind == ast.ExprIdent && callee.Name == "type" && callee.Type != nil && callee.Type.Kind != ast.TypeInvalid {
		return *callee.Type, true
	}
	return ast.TypeExpr{}, false
}

func exprAsType(expr ast.Expression) (ast.TypeExpr, bool) {
	switch expr.Kind {
	case ast.ExprIdent:
		if expr.Name == "type" && expr.Type != nil && expr.Type.Kind != ast.TypeInvalid {
			return *expr.Type, true
		}
		return ast.TypeExpr{Kind: ast.TypeName, Name: expr.Name, NameID: expr.NameID, Span: expr.Span}, true
	case ast.ExprDeref:
		if expr.Operand != nil {
			if elem, ok := exprAsType(*expr.Operand); ok {
				return ast.TypeExpr{Kind: ast.TypePointer, Elem: &elem, Span: expr.Span}, true
			}
		}
	case ast.ExprSelector:
		if expr.Operand != nil && expr.Operand.Kind == ast.ExprIdent {
			name := expr.Operand.Name + "." + expr.Field
			return ast.TypeExpr{Kind: ast.TypeName, Name: name, NameID: expr.NameID, QualifierID: expr.Operand.NameID, Span: expr.Span}, true
		}
	case ast.ExprIndex, ast.ExprIndexList:
		if expr.Operand == nil {
			return ast.TypeExpr{}, false
		}
		base, ok := exprAsType(*expr.Operand)
		if !ok {
			return ast.TypeExpr{}, false
		}
		var expressions []ast.Expression
		if expr.Kind == ast.ExprIndex && expr.Index != nil {
			expressions = []ast.Expression{*expr.Index}
		} else {
			expressions = expr.Args
		}
		args := make([]ast.TypeExpr, 0, len(expressions))
		for _, expression := range expressions {
			arg, ok := exprAsType(expression)
			if !ok {
				return ast.TypeExpr{}, false
			}
			args = append(args, arg)
		}
		if len(args) == 0 {
			return ast.TypeExpr{}, false
		}
		return ast.TypeExpr{Kind: ast.TypeInstance, Base: &base, TypeArgs: args, Span: expr.Span}, true
	}
	return ast.TypeExpr{}, false
}
