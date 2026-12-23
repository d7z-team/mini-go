package mrpc

import (
	"slices"
	"strings"
)

// Format preserves tokens and comments. Invalid input is returned unchanged.
func Format(file Source) (string, []Diagnostic) {
	_, diagnostics := Parse(file)
	if HasErrors(diagnostics) {
		return file.Text, diagnostics
	}
	tokens, _ := lex(file, lexWithComments)
	var out strings.Builder
	out.Grow(len(file.Text))
	indent := 0
	var previous token
	for i, item := range tokens[:len(tokens)-1] {
		if item.kind == tokenRBrace {
			indent--
		}
		if i > 0 {
			var breaks int
			switch {
			case previous.isComment() || item.isComment():
				// Line breaks determine which declaration owns a doc comment.
				breaks = min(2, strings.Count(file.Text[previous.end:item.start], "\n"))
			case previous.kind == tokenSemicolon, previous.kind == tokenLBrace, item.kind == tokenRBrace,
				previous.kind == tokenRBrace && item.kind != tokenSemicolon:
				breaks = 1
			}
			if breaks > 0 {
				out.WriteString(strings.Repeat("\n", breaks))
				out.WriteString(strings.Repeat("\t", indent))
			} else if spaceBetween(previous, item, tokens[i+1]) {
				out.WriteByte(' ')
			}
		}
		out.WriteString(item.text)
		if item.kind == tokenLBrace {
			indent++
		}
		previous = item
	}
	out.WriteByte('\n')
	formatted := Source{Path: file.Path, Text: out.String()}
	relexed, _ := lex(formatted, lexWithComments)
	if !slices.EqualFunc(tokens, relexed, func(a, b token) bool {
		return a.kind == b.kind && a.text == b.text
	}) {
		span, _ := file.Span(0, 0)
		return file.Text, []Diagnostic{{Code: "mrpc.format.tokens", Severity: SeverityError, Message: "formatter changed the logical token stream", Primary: span}}
	}
	if _, reparsed := Parse(formatted); HasErrors(reparsed) {
		span, _ := file.Span(0, 0)
		return file.Text, []Diagnostic{{Code: "mrpc.format.syntax", Severity: SeverityError, Message: "formatter produced invalid MRPC syntax", Primary: span}}
	}
	return formatted.Text, nil
}

func spaceBetween(previous, item, next token) bool {
	switch previous.kind {
	case tokenAssign, tokenComma, tokenBlockComment:
		return true
	}
	switch item.kind {
	case tokenLineComment, tokenBlockComment, tokenAssign, tokenLBrace:
		return true
	case tokenLParen:
		return previous.text == "returns"
	case tokenLBracket:
		// A slice starts a type after a field name. Nested brackets stay together.
		return previous.kind == tokenIdent && next.kind == tokenRBracket
	case tokenIdent, tokenNumber, tokenString:
		return previous.kind == tokenIdent || previous.kind == tokenRParen
	}
	return false
}
