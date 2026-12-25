package parser

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/token"
)

func (p *parser) parseBlock() ast.BlockStmt {
	start := p.expect(token.Lbrace, "parser.block", "expected {")
	statements := p.parseStatements(false)
	end := p.expect(token.Rbrace, "parser.block", "expected }")
	return ast.BlockStmt{Span: join(start, end), Stmts: statements}
}

func (p *parser) parseStatement() ast.Statement {
	switch p.current().Kind {
	case token.Const, token.Var, token.Type:
		decls := p.parseDecl(false)
		if len(decls) == 0 {
			return ast.Statement{Kind: ast.StmtEmpty, Span: p.current().Span}
		}
		span := decls[0].Span
		if len(decls) > 1 {
			span = spanJoin(decls[0].Span, decls[len(decls)-1].Span)
		}
		return ast.Statement{Kind: ast.StmtDecl, Span: span, Decls: decls}
	case token.Return:
		return p.parseReturnStmt()
	case token.If:
		return p.parseIfStmt()
	case token.For:
		return p.parseForStmt()
	case token.Switch:
		return p.parseSwitchStmt()
	case token.Select:
		return p.parseSelectStmt()
	case token.Defer:
		return p.parseUnaryCallStmt(ast.StmtDefer, "parser.defer", "expected deferred call")
	case token.Go:
		return p.parseUnaryCallStmt(ast.StmtGo, "parser.go", "expected go call")
	case token.Break, token.Continue, token.Goto, token.Fallthrough:
		return p.parseBranchStmt()
	case token.Lbrace:
		block := p.parseBlock()
		return ast.Statement{Kind: ast.StmtBlock, Span: block.Span, Body: block}
	case token.Ident:
		if p.peek(1).Kind == token.Colon {
			label := p.advance()
			p.advance()
			stmt := ast.Statement{Kind: ast.StmtLabel, Span: spanJoin(startSpan(label), p.previous().Span), Label: label.Lexeme, LabelID: identifier(label)}
			if !p.at(token.Rbrace) && !p.at(token.EOF) {
				nested := p.parseStatement()
				stmt.Body = ast.BlockStmt{Stmts: []ast.Statement{nested}}
				stmt.Span = spanJoin(startSpan(label), nested.Span)
			}
			return stmt
		}
	}
	return p.parseSimpleStmt(false, token.Semicolon, token.Rbrace, token.EOF)
}

func (p *parser) parseReturnStmt() ast.Statement {
	start := p.expect(token.Return, "parser.return", "expected return")
	results := p.parseExpressionListUntil(token.Semicolon, token.Rbrace, token.EOF)
	out := ast.Statement{Kind: ast.StmtReturn, Span: startSpan(start), Results: results}
	if len(results) != 0 {
		out.Span = exprSpan(start, results[len(results)-1])
	}
	return out
}

func (p *parser) parseUnaryCallStmt(kind ast.StmtKind, code, message string) ast.Statement {
	start := p.advance()
	parenthesizedWholeCall := p.startsParenthesizedWholeExpression()
	parenthesizedSpan := p.current().Span
	expr := p.parseExpression(1)
	if parenthesizedWholeCall && expr.Kind == ast.ExprCall {
		p.add(code+".parenthesized", message+" cannot be parenthesized", parenthesizedSpan)
	}
	if expr.Kind != ast.ExprCall {
		p.add(code, message, expr.Span)
	}
	return ast.Statement{Kind: kind, Span: exprSpan(start, expr), Expr: &expr}
}

func (p *parser) startsParenthesizedWholeExpression() bool {
	if !p.at(token.Lparen) {
		return false
	}
	depth := 0
	for index := p.pos; index < p.lexical.TokenCount(); index++ {
		switch p.lexical.TokenKind(index) {
		case token.Lparen:
			depth++
		case token.Rparen:
			depth--
			if depth == 0 {
				switch p.peek(index - p.pos + 1).Kind {
				case token.Semicolon, token.Rbrace, token.EOF:
					return true
				default:
					return false
				}
			}
		case token.EOF:
			return false
		}
	}
	return false
}

func (p *parser) parseBranchStmt() ast.Statement {
	start := p.advance()
	label := ""
	var labelID ast.Identifier
	if start.Kind != token.Fallthrough && p.at(token.Ident) {
		labelToken := p.advance()
		label = labelToken.Lexeme
		labelID = identifier(labelToken)
	}
	return ast.Statement{Kind: ast.StmtBranch, Span: spanJoin(startSpan(start), p.previous().Span), Op: strings.ToLower(string(start.Kind)), Label: label, LabelID: labelID}
}

func (p *parser) parseIfStmt() ast.Statement {
	start := p.expect(token.If, "parser.if", "expected if")
	init, condition := p.parseControlHeader()
	if condition.Kind != ast.StmtExpr {
		p.add("parser.if.condition", "expected condition in if statement", condition.Span)
	}
	cond := condition.Expr
	body := p.parseBlock()
	var elseStmt *ast.Statement
	if p.match(token.Else) {
		if p.at(token.If) {
			next := p.parseIfStmt()
			elseStmt = &next
		} else {
			block := p.parseBlock()
			next := ast.Statement{Kind: ast.StmtBlock, Span: block.Span, Body: block}
			elseStmt = &next
		}
	}
	return ast.Statement{Kind: ast.StmtIf, Span: spanJoin(startSpan(start), body.Span), Init: init, Cond: cond, Body: body, Else: elseStmt}
}

func (p *parser) parseForStmt() ast.Statement {
	start := p.expect(token.For, "parser.for", "expected for")
	if p.at(token.Lbrace) {
		body := p.parseBlock()
		return ast.Statement{Kind: ast.StmtFor, Span: spanJoin(startSpan(start), body.Span), Body: body}
	}
	first := p.parseSimpleStmt(true, token.Semicolon, token.Lbrace)
	if first.Kind == ast.StmtRange {
		first.Body = p.parseBlock()
		first.Span = spanJoin(startSpan(start), first.Body.Span)
		return first
	}
	if p.match(token.Semicolon) {
		init := &first
		var cond *ast.Expression
		if !p.at(token.Semicolon) {
			expr := p.parseExpressionBeforeBlock()
			cond = &expr
		}
		p.expect(token.Semicolon, "parser.for", "expected ; in for clause")
		var post *ast.Statement
		if !p.at(token.Lbrace) {
			parsed := p.parseSimpleStmt(false, token.Lbrace)
			if parsed.Kind == ast.StmtAssign && parsed.Op == ":=" {
				p.add("parser.for.post.short_decl", "for post statement must not be a short variable declaration", parsed.Span)
			}
			post = &parsed
		}
		body := p.parseBlock()
		return ast.Statement{Kind: ast.StmtFor, Span: spanJoin(startSpan(start), body.Span), Init: init, Cond: cond, Post: post, Body: body}
	}
	if first.Kind != ast.StmtExpr {
		p.add("parser.for.condition", "expected condition in for statement", first.Span)
	}
	cond := first.Expr
	body := p.parseBlock()
	return ast.Statement{Kind: ast.StmtFor, Span: spanJoin(startSpan(start), body.Span), Cond: cond, Body: body}
}

func (p *parser) parseSwitchStmt() ast.Statement {
	start := p.expect(token.Switch, "parser.switch", "expected switch")
	init, guard := p.parseControlHeader()
	var expr *ast.Expression
	var typeSwitchName string
	var typeSwitchID ast.Identifier
	switch {
	case guard.Kind == ast.StmtExpr:
		expr = guard.Expr
	case guard.Kind == ast.StmtAssign && len(guard.Right) == 1 && guard.Right[0].TypeSwitch:
		expr = &guard.Right[0]
		if guard.Op != ":=" {
			p.add("parser.typeswitch.guard.assign", "type switch guard must use :=", guard.Span)
		} else if len(guard.Left) != 1 || guard.Left[0].Kind != ast.ExprIdent {
			p.add("parser.typeswitch.guard.binding", "type switch guard binding must be a single identifier", guard.Span)
		} else if guard.Left[0].Name == "_" {
			p.add("parser.typeswitch.guard.blank", "type switch guard binding cannot be _", guard.Left[0].Span)
		} else {
			typeSwitchName = guard.Left[0].Name
			typeSwitchID = guard.Left[0].NameID
		}
	case guard.Kind != ast.StmtEmpty:
		p.add("parser.switch.expression", "expected expression or type switch guard", guard.Span)
	}
	typeSwitch := expr != nil && expr.TypeSwitch
	if typeSwitch {
		expr = expr.Operand
	}
	p.expect(token.Lbrace, "parser.switch", "expected { after switch")
	var cases []ast.CaseClause
	for !p.at(token.Rbrace) && !p.at(token.EOF) {
		before := p.pos
		cases = append(cases, p.parseCaseClause(typeSwitch))
		p.ensureProgress(before, "parser.progress.switch", stmtStart)
	}
	end := p.expect(token.Rbrace, "parser.switch", "expected } after switch")
	return ast.Statement{Kind: ast.StmtSwitch, Span: join(start, end), Init: init, Expr: expr, Cases: cases, TypeSwitch: typeSwitch, TypeSwitchName: typeSwitchName, TypeSwitchID: typeSwitchID}
}

func (p *parser) parseCaseClause(typeSwitch bool) ast.CaseClause {
	start := p.current()
	if p.match(token.Default) {
		p.expect(token.Colon, "parser.case", "expected : after default")
		return ast.CaseClause{Span: startSpan(start), Default: true, Body: p.parseCaseBody()}
	}
	p.expect(token.Case, "parser.case", "expected case")
	clause := ast.CaseClause{Span: startSpan(start)}
	if typeSwitch {
		for {
			clause.Types = append(clause.Types, p.parseType())
			if !p.match(token.Comma) {
				break
			}
		}
	} else {
		clause.Values = p.parseExpressionListUntil(token.Colon)
		if len(clause.Values) == 0 {
			p.errorAtCurrent("parser.case", "expected expression after case")
		}
	}
	p.expect(token.Colon, "parser.case", "expected : after case")
	clause.Body = p.parseCaseBody()
	return clause
}

func (p *parser) parseCaseBody() ast.BlockStmt {
	return ast.BlockStmt{Stmts: p.parseStatements(true)}
}

func (p *parser) parseStatements(inCase bool) []ast.Statement {
	var statements []ast.Statement
	p.consumeSemicolons()
	for !p.at(token.Rbrace) && !p.at(token.EOF) {
		if inCase && (p.at(token.Case) || p.at(token.Default)) {
			break
		}
		before := p.pos
		statements = append(statements, p.parseStatement())
		p.expectSeparator(token.Rbrace)
		p.consumeSemicolons()
		p.ensureProgress(before, "parser.progress.block", stmtStart)
	}
	return statements
}

func (p *parser) parseSelectStmt() ast.Statement {
	start := p.expect(token.Select, "parser.select", "expected select")
	p.expect(token.Lbrace, "parser.select", "expected { after select")
	var cases []ast.CaseClause
	for !p.at(token.Rbrace) && !p.at(token.EOF) {
		before := p.pos
		caseStart := p.current()
		if p.match(token.Default) {
			p.expect(token.Colon, "parser.select", "expected : after default")
			cases = append(cases, ast.CaseClause{Span: startSpan(caseStart), Default: true, Body: p.parseCaseBody()})
			p.ensureProgress(before, "parser.progress.select", stmtStart)
			continue
		}
		p.expect(token.Case, "parser.select", "expected case")
		comm := p.parseSimpleStmt(false, token.Colon)
		receive := comm.Kind == ast.StmtExpr && comm.Expr != nil && comm.Expr.Kind == ast.ExprReceive
		if comm.Kind == ast.StmtAssign && (comm.Op == ":=" || comm.Op == "=") {
			receive = len(comm.Right) == 1 && comm.Right[0].Kind == ast.ExprReceive
			if receive && len(comm.Left) > 2 {
				p.add("parser.select.targets", "receive case requires at most two targets", comm.Span)
			}
		}
		if comm.Kind != ast.StmtSend && !receive {
			p.add("parser.select.comm", "select case must be a send or receive", comm.Span)
		}
		p.expect(token.Colon, "parser.select", "expected : after select case")
		cases = append(cases, ast.CaseClause{Span: startSpan(caseStart), Comm: &comm, Body: p.parseCaseBody()})
		p.ensureProgress(before, "parser.progress.select", stmtStart)
	}
	end := p.expect(token.Rbrace, "parser.select", "expected } after select")
	return ast.Statement{Kind: ast.StmtSelect, Span: join(start, end), Cases: cases}
}

func (p *parser) parseControlHeader() (*ast.Statement, ast.Statement) {
	first := p.parseSimpleStmt(false, token.Semicolon, token.Lbrace)
	if !p.match(token.Semicolon) {
		return nil, first
	}
	guard := p.parseSimpleStmt(false, token.Lbrace)
	if first.Kind == ast.StmtEmpty {
		return nil, guard
	}
	return &first, guard
}

func (p *parser) parseExpressionBeforeBlock() ast.Expression {
	p.noComposite++
	defer func() { p.noComposite-- }()
	return p.parseExpression(1)
}

func (p *parser) parseNestedExpression() ast.Expression {
	if p.noComposite == 0 {
		return p.parseExpression(1)
	}
	previous := p.noComposite
	p.noComposite = 0
	defer func() { p.noComposite = previous }()
	return p.parseExpression(1)
}

func (p *parser) parseSimpleStmt(allowRange bool, stops ...token.Kind) ast.Statement {
	if p.stopAt(stops...) {
		return ast.Statement{Kind: ast.StmtEmpty, Span: p.current().Span}
	}
	if containsKind(stops, token.Lbrace) {
		p.noComposite++
		defer func() { p.noComposite-- }()
	}
	start := p.current()
	if allowRange && p.match(token.Range) {
		rangeExpr := p.parseExpression(1)
		return ast.Statement{Kind: ast.StmtRange, Span: exprSpan(start, rangeExpr), Range: &rangeExpr}
	}
	if p.at(token.Arrow) {
		expr := p.parseExpression(1)
		return ast.Statement{Kind: ast.StmtExpr, Span: expr.Span, Expr: &expr}
	}
	left := p.parseExpressionListUntil(append(stops, token.Assign, token.Define, token.AddAssign, token.SubAssign, token.MulAssign, token.QuoAssign, token.RemAssign, token.AndAssign, token.OrAssign, token.XorAssign, token.ShlAssign, token.ShrAssign, token.AndNotAssign, token.Arrow, token.Inc, token.Dec)...)
	if len(left) == 0 {
		return ast.Statement{Kind: ast.StmtEmpty, Span: startSpan(start)}
	}
	if p.match(token.Inc) || p.match(token.Dec) {
		op := p.previous().Lexeme
		return ast.Statement{Kind: ast.StmtAssign, Span: spanJoin(startSpan(start), p.previous().Span), Left: left, Op: op}
	}
	if p.match(token.Arrow) {
		value := p.parseExpression(1)
		return ast.Statement{Kind: ast.StmtSend, Span: exprSpan(start, value), Left: left, Right: []ast.Expression{value}}
	}
	if p.atAssignmentOp() {
		op := p.advance().Lexeme
		if op == ":=" {
			for _, target := range left {
				if target.Kind == ast.ExprIdent && target.Span != target.NameID.Span {
					p.add("parser.short.parenthesized", "short declaration requires unparenthesized names", target.Span)
				}
			}
		}
		if allowRange && (op == "=" || op == ":=") && p.match(token.Range) {
			if len(left) > 2 {
				p.add("parser.for.range.targets", "range clause allows at most two iteration variables", left[2].Span)
			}
			rangeExpr := p.parseExpression(1)
			stmt := ast.Statement{Kind: ast.StmtRange, Span: exprSpan(start, rangeExpr), Op: op, Range: &rangeExpr}
			if len(left) > 0 {
				stmt.Key = &left[0]
			}
			if len(left) > 1 {
				stmt.Value = &left[1]
			}
			return stmt
		}
		right := p.parseExpressionListUntil(stops...)
		return ast.Statement{Kind: ast.StmtAssign, Span: spanJoin(startSpan(start), lastExprSpan(right, left)), Left: left, Right: right, Op: op}
	}
	if len(left) == 1 {
		if left[0].Kind == ast.ExprInvalid {
			return ast.Statement{Kind: ast.StmtInvalid, Span: left[0].Span}
		}
		return ast.Statement{Kind: ast.StmtExpr, Span: left[0].Span, Expr: &left[0]}
	}
	p.add("parser.stmt.expr.multi", "expression statement must contain a single expression", spanJoin(left[0].Span, left[len(left)-1].Span))
	return ast.Statement{Kind: ast.StmtExpr, Span: spanJoin(left[0].Span, left[len(left)-1].Span), Expr: &left[0]}
}

func (p *parser) parseExpressionListUntil(stops ...token.Kind) []ast.Expression {
	if p.stopAt(stops...) {
		return nil
	}
	var instruction *ast.Expression
	if p.at(token.Ident) && p.current().Lexeme == "asm" && p.peek(1).Kind == token.Ident {
		start, name := p.advance(), p.advance()
		instruction = &ast.Expression{Kind: ast.ExprInstruction, Name: name.Lexeme, NameID: identifier(name)}
		if p.match(token.Period) {
			instruction.Operand = &ast.Expression{Kind: ast.ExprIdent, Span: name.Span, Name: name.Lexeme, NameID: identifier(name)}
			field := p.expectIdentToken("parser.asm.name", "expected instruction name")
			instruction.Name += "." + field.Lexeme
			instruction.NameID = identifier(field)
		}
		instruction.Span = spanJoin(start.Span, p.previous().Span)
		if p.stopAt(stops...) {
			return []ast.Expression{*instruction}
		}
	}
	var out []ast.Expression
	for {
		before := p.pos
		out = append(out, p.parseExpression(1))
		if !p.match(token.Comma) {
			break
		}
		if p.stopAt(stops...) {
			p.errorAtCurrent("parser.expr", "expected expression after comma")
			break
		}
		p.ensureProgress(before, "parser.progress.expr_list", exprEnd)
	}
	if instruction != nil {
		instruction.Args = out
		instruction.Span.End = p.previous().Span.End
		return []ast.Expression{*instruction}
	}
	return out
}
