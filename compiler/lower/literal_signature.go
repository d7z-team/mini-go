package lower

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
)

func literalValue(expr ast.Expression) (*constant.Value, string, bool) {
	typ := ""
	if expr.Type != nil {
		typ = typeString(*expr.Type)
	}
	if typ == "" {
		typ = "Any"
	}
	text := strings.TrimSpace(expr.Literal)
	if text == "nil" {
		return constant.Scalar("null"), typ, true
	}
	switch typ {
	case "String":
		if len(text) == 0 || text[0] != '"' {
			text = strconv.Quote(text)
		}
		value, err := strconv.Unquote(text)
		if err != nil {
			return nil, "", false
		}
		return stringConstant(value), typ, true
	case "Bool":
		if text != "true" && text != "false" {
			return nil, "", false
		}
	case "Int", "Int8", "Int16", "Int32", "Int64", "Uint", "Uint8", "Uint16", "Uint32", "Uint64", "Uintptr":
		value, ok := constant.ParseIntegerLiteral(text)
		if !ok {
			return nil, "", false
		}
		return value.Ref(), typ, true
	case "Float32", "Float64":
		value, ok := constant.Numeric(text, "Float64", true)
		if !ok {
			return nil, "", false
		}
		return value.Ref(), typ, true
	case "Complex64", "Complex128":
		var value constant.Value
		var ok bool
		if strings.HasPrefix(text, "{") {
			value, ok = constant.FromJSON([]byte(text), typ, true)
		} else {
			value, ok = constant.ParseImaginaryLiteral(text)
		}
		if !ok {
			return nil, "", false
		}
		return value.Ref(), typ, true
	default:
		if text == "" {
			return nil, "", false
		}
	}
	raw := constant.Scalar(text)
	if !json.Valid([]byte(text)) {
		return nil, "", false
	}
	return raw, typ, true
}

func isEqualityOperator(op string) bool {
	switch strings.TrimSpace(op) {
	case "==", "!=":
		return true
	default:
		return false
	}
}

func isLogicalOperator(op string) bool {
	switch strings.TrimSpace(op) {
	case "&&", "||":
		return true
	default:
		return false
	}
}

func isOrderedComparisonOperator(op string) bool {
	switch strings.TrimSpace(op) {
	case "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

func isShiftOperator(op string) bool {
	switch strings.TrimSpace(op) {
	case "<<", ">>":
		return true
	default:
		return false
	}
}

func (l *lowerer) signatureOf(fn ast.FuncDecl) string {
	params := make([]string, 0, len(fn.Params)+1)
	if fn.Receiver != nil {
		params = append(params, l.resolveSourceType(fn.Receiver.Type))
	}
	for _, param := range fn.Params {
		params = append(params, l.fieldTypeString(param))
	}
	results := l.resultTypes(fn.Results)
	resultText := "Void"
	if len(results) == 1 {
		resultText = results[0]
	} else if len(results) > 1 {
		resultText = "tuple(" + strings.Join(results, ", ") + ")"
	}
	return fmt.Sprintf("function(%s) %s", strings.Join(params, ", "), resultText)
}

func signatureFromTypes(params, results []string) string {
	return functionValueSignature(params, results, false)
}

func functionValueSignature(params, results []string, variadic bool) string {
	params = append([]string(nil), params...)
	if variadic && len(params) > 0 {
		params[len(params)-1] = canonicalVariadicFunctionParam + params[len(params)-1]
	}
	resultText := "Void"
	if len(results) == 1 {
		resultText = results[0]
	} else if len(results) > 1 {
		resultText = "tuple(" + strings.Join(results, ", ") + ")"
	}
	return fmt.Sprintf("function(%s) %s", strings.Join(params, ", "), resultText)
}

func fieldTypeString(field ast.Field) string {
	typ := typeString(field.Type)
	if !field.Variadic {
		return typ
	}
	if typ == "" {
		return "Slice<Any>"
	}
	if field.Type.Kind == ast.TypeSlice {
		return typ
	}
	return "Slice<" + typ + ">"
}

func (l *lowerer) fieldTypeString(field ast.Field) string {
	typ := l.resolveSourceType(field.Type)
	if !field.Variadic {
		return typ
	}
	if typ == "" {
		return "Slice<Any>"
	}
	if l.isSliceType(typ) {
		return typ
	}
	return "Slice<" + typ + ">"
}

func (l *lowerer) sourceFunctionTypeString(params, results []ast.Field) string {
	parts := make([]string, 0, len(params))
	for i, param := range params {
		typ := l.fieldTypeString(param)
		if i == len(params)-1 && param.Variadic {
			typ = canonicalVariadicFunctionParam + typ
		}
		parts = append(parts, typ)
	}
	resultTypes := l.resultTypes(results)
	resultText := "Void"
	if len(resultTypes) == 1 {
		resultText = resultTypes[0]
	} else if len(resultTypes) > 1 {
		resultText = "tuple(" + strings.Join(resultTypes, ", ") + ")"
	}
	return fmt.Sprintf("function(%s) %s", strings.Join(parts, ", "), resultText)
}
