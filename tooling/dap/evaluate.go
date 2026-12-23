package dap

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"strconv"
	"strings"

	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

// Watch expressions only inspect a paused frame. No guest code runs.
func (s *Session) evaluate(frame int, expr string) (minigoruntime.DebugVariable, error) {
	var zero minigoruntime.DebugVariable
	if err := s.requirePaused(); err != nil {
		return zero, err
	}
	if frame == 0 {
		snap, err := s.execution.DebugSnapshot()
		if err != nil || len(snap.Frames) == 0 {
			return zero, errors.New("no paused frame")
		}
		frame = snap.Frames[0].ID
	}
	node, err := parser.ParseExpr(expr)
	if err != nil {
		return zero, err
	}
	scopes, err := s.execution.DebugScopes(frame)
	if err != nil {
		return zero, err
	}
	lookup := func(ref int, name string) (minigoruntime.DebugVariable, bool) {
		if ref == 0 {
			return zero, false
		}
		vars, err := s.execution.DebugVariables(ref, 0, 0)
		if err != nil {
			return zero, false
		}
		for _, v := range vars {
			if v.Name == name {
				return v, true
			}
		}
		return zero, false
	}
	var eval func(ast.Expr) (minigoruntime.DebugVariable, error)
	eval = func(node ast.Expr) (minigoruntime.DebugVariable, error) {
		switch n := node.(type) {
		case *ast.ParenExpr:
			return eval(n.X)
		case *ast.BasicLit:
			c := constant.MakeFromLiteral(n.Value, n.Kind, 0)
			if c.Kind() == constant.Unknown {
				return zero, errors.New("invalid literal")
			}
			text := c.ExactString()
			if c.Kind() == constant.Float {
				text = n.Value
			}
			return minigoruntime.DebugVariable{Value: text, Type: c.Kind().String()}, nil
		case *ast.Ident:
			switch n.Name {
			case "true", "false":
				return minigoruntime.DebugVariable{Value: n.Name, Type: "Bool"}, nil
			case "nil":
				return minigoruntime.DebugVariable{Value: "nil"}, nil
			}
			for _, scope := range scopes {
				if v, ok := lookup(scope.VariablesReference, n.Name); ok {
					return v, nil
				}
			}
			return zero, fmt.Errorf("unknown variable %s", n.Name)
		case *ast.SelectorExpr:
			v, err := eval(n.X)
			if err != nil {
				return zero, err
			}
			if field, ok := lookup(v.VariablesReference, n.Sel.Name); ok {
				return field, nil
			}
			return zero, fmt.Errorf("unknown field %s", n.Sel.Name)
		case *ast.IndexExpr:
			v, err := eval(n.X)
			if err != nil {
				return zero, err
			}
			idx, err := eval(n.Index)
			if err != nil {
				return zero, err
			}
			if v.IndexedVariables > 0 {
				i, err := strconv.Atoi(idx.Value)
				if err == nil && i >= 0 && i < v.IndexedVariables {
					items, err := s.execution.DebugVariables(v.VariablesReference, i, 1)
					if err == nil && len(items) == 1 {
						return items[0], nil
					}
				}
			} else if item, ok := lookup(v.VariablesReference, "["+idx.Value+"]"); ok {
				return item, nil
			}
			return zero, errors.New("invalid index or missing key")
		case *ast.UnaryExpr:
			v, err := eval(n.X)
			if err != nil {
				return zero, err
			}
			if n.Op == token.NOT && (v.Value == "true" || v.Value == "false") {
				v.Value = strconv.FormatBool(v.Value == "false")
				return v, nil
			}
			if n.Op == token.SUB {
				if _, err := strconv.ParseFloat(v.Value, 64); err == nil {
					if strings.HasPrefix(v.Value, "-") {
						v.Value = strings.TrimPrefix(v.Value, "-")
					} else {
						v.Value = "-" + v.Value
					}
					return v, nil
				}
			}
		case *ast.BinaryExpr:
			a, err := eval(n.X)
			if err != nil {
				return zero, err
			}
			if n.Op == token.LAND && a.Value == "false" || n.Op == token.LOR && a.Value == "true" {
				return a, nil
			}
			b, err := eval(n.Y)
			if err != nil {
				return zero, err
			}
			result, err := compareValues(a.Value, n.Op, b.Value)
			return minigoruntime.DebugVariable{Value: strconv.FormatBool(result), Type: "Bool"}, err
		}
		return zero, errors.New("unsupported watch expression")
	}
	return eval(node)
}

func compareValues(a string, op token.Token, b string) (bool, error) {
	eq := op == token.EQL || op == token.NEQ
	if eq && (a == "nil" || b == "nil") {
		return (a == b) == (op == token.EQL), nil
	}
	scalar := func(s string) constant.Value {
		if s == "true" || s == "false" {
			return constant.MakeBool(s == "true")
		}
		if strings.HasPrefix(s, "\"") {
			return constant.MakeFromLiteral(s, token.STRING, 0)
		}
		negative := strings.HasPrefix(s, "-")
		s = strings.TrimPrefix(s, "-")
		v := constant.MakeFromLiteral(s, token.INT, 0)
		if v.Kind() == constant.Unknown {
			v = constant.MakeFromLiteral(s, token.FLOAT, 0)
		}
		if negative && v.Kind() != constant.Unknown {
			v = constant.UnaryOp(token.SUB, v, 0)
		}
		return v
	}
	x, y := scalar(a), scalar(b)
	if x.Kind() == constant.Bool && y.Kind() == constant.Bool {
		if op == token.LAND || op == token.LOR {
			return constant.BoolVal(constant.BinaryOp(x, op, y)), nil
		}
		if eq {
			return constant.Compare(x, op, y), nil
		}
	}
	number := func(c constant.Value) bool { return c.Kind() == constant.Int || c.Kind() == constant.Float }
	if (eq || op == token.LSS || op == token.LEQ || op == token.GTR || op == token.GEQ) && (number(x) && number(y) || x.Kind() == constant.String && y.Kind() == constant.String) {
		return constant.Compare(x, op, y), nil
	}
	return false, errors.New("invalid comparison or unsupported operator")
}
