package optimize

import (
	"fmt"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

func singleLocalStore(statement *hir.Statement) (string, *hir.Expression) {
	if statement.Kind == hir.StmtStoreLocal {
		return statement.Local, &statement.Expr
	}
	if statement.Kind == hir.StmtStoreResults && len(statement.Targets) == 1 && statement.Targets[0].Kind == "local" {
		return statement.Targets[0].Local, &statement.Expr
	}
	return "", nil
}

func visitValueExpression(expression *hir.Expression, visit func(*hir.Expression) bool) {
	if !visit(expression) {
		return
	}
	for child := range expressionChildren(expression) {
		visitValueExpression(child, visit)
	}
	for i := range expression.Statements {
		for child := range statementExpressions(&expression.Statements[i]) {
			visitValueExpression(child, visit)
		}
	}
}

// Scalar replacement applies only to private, single-definition records whose
// reads are field projections. Initializer expressions retain source order;
// address-taking, captures, whole-value copies and field mutation keep records.
func (facts *functionFacts) scalarizePrivateRecords(table *types.TypeTable) {
	function := facts.function
	if function.Assembly {
		return
	}
	candidate := false
	for i, local := range function.Locals {
		if i >= len(function.Signature.Params) && types.View(table, local.Type).Shape() == types.Struct {
			candidate = true
			break
		}
	}
	if !candidate {
		return
	}
	cfg := facts.controlFlow()
	type record struct {
		fields     []hir.Local
		byName     map[string]int
		definition int
	}
	records := make(map[string]*record)
	for i, local := range function.Locals {
		if i < len(function.Signature.Params) || len(cfg.definitions[local.ID]) != 1 {
			continue
		}
		if _, escaped := cfg.protected[local.ID]; escaped {
			continue
		}
		definition := cfg.definitions[local.ID][0]
		_, initializer := singleLocalStore(&function.Body[definition])
		if initializer == nil || initializer.Kind != hir.ExprStruct {
			continue
		}
		selfReference := false
		collectExpressionLocalReads(*initializer, func(name string) { selfReference = selfReference || name == local.ID })
		if selfReference {
			continue
		}
		fields, valid := types.View(table, local.Type).StructFields()
		if !valid || len(fields) == 0 || len(fields) > 16 {
			continue
		}
		prepared := &record{definition: definition, byName: make(map[string]int)}
		for _, field := range fields {
			primitive, scalar := types.View(table, field.Type).Primitive()
			shape := types.View(table, field.Type).Shape()
			descriptor := shape == types.Pointer || shape == types.Slice || shape == types.Map || shape == types.Waitable || shape == types.Function || shape == types.Interface
			if (!scalar || primitive > types.PrimitiveComplex128) && !descriptor || field.Name == "_" {
				valid = false
				break
			}
			prepared.byName[field.Name] = len(prepared.fields)
			prepared.fields = append(prepared.fields, hir.Local{
				ID:   fmt.Sprintf(".scalar.%s.%s", local.ID, field.Name),
				Type: field.Type, Scope: local.Scope, Generated: true, Declaration: local.Declaration,
			})
		}
		if valid {
			records[local.ID] = prepared
		}
	}
	for i := range function.Body {
		statement := &function.Body[i]
		for expression := range statementExpressions(statement) {
			visitValueExpression(expression, func(expression *hir.Expression) bool {
				if expression.Kind == hir.ExprLoadField && expression.Operand != nil && expression.Operand.Kind == hir.ExprLocal {
					if record := records[expression.Operand.Local]; record != nil {
						if _, valid := record.byName[expression.Field]; valid {
							return false
						}
					}
				}
				if expression.Kind == hir.ExprLocal {
					delete(records, expression.Local)
				}
				return true
			})
		}
	}
	if len(records) == 0 {
		return
	}
	function.Locals = append([]hir.Local(nil), function.Locals...)
	for i := 0; i < len(function.Locals); i++ {
		if record := records[function.Locals[i].ID]; record != nil {
			function.Locals[i].Optimized = true
			function.Locals = append(function.Locals, record.fields...)
		}
	}
	body := make([]hir.Statement, 0, len(function.Body))
	for i := range function.Body {
		statement := function.Body[i]
		for expression := range statementExpressions(&statement) {
			visitValueExpression(expression, func(expression *hir.Expression) bool {
				if expression.Kind == hir.ExprLoadField && expression.Operand != nil && expression.Operand.Kind == hir.ExprLocal {
					if record := records[expression.Operand.Local]; record != nil {
						field := record.fields[record.byName[expression.Field]]
						*expression = hir.Expression{Kind: hir.ExprLocal, Local: field.ID, Type: field.Type}
						return false
					}
				}
				return true
			})
		}
		local, initializer := singleLocalStore(&statement)
		if record := records[local]; record != nil && record.definition == i {
			initialized := make([]bool, len(record.fields))
			for _, value := range initializer.Fields {
				index := record.byName[value.Name]
				initialized[index] = true
				stored := statement
				stored.Kind, stored.Local, stored.Expr, stored.Targets = hir.StmtStoreLocal, record.fields[index].ID, value.Value, nil
				body = append(body, stored)
			}
			for index, field := range record.fields {
				if !initialized[index] {
					stored := statement
					stored.Kind, stored.Local, stored.Expr, stored.Targets = hir.StmtStoreLocal, field.ID, hir.Expression{Kind: hir.ExprZero, Type: field.Type}, nil
					body = append(body, stored)
				}
			}
		} else {
			body = append(body, statement)
		}
	}
	function.Body = body
	facts.invalidate()
}

func (facts *functionFacts) devirtualizeKnownInterfaces(program *hir.Program) {
	function := facts.function
	if function.Assembly {
		return
	}
	candidate := false
	for i, local := range function.Locals {
		if i >= len(function.Signature.Params) && types.View(&program.TypeTable, local.Type).Shape() == types.Interface {
			candidate = true
			break
		}
	}
	if !candidate {
		return
	}
	cfg := facts.controlFlow()
	known := make(map[string]types.TypeRef)
	for i, local := range function.Locals {
		if i < len(function.Signature.Params) || types.View(&program.TypeTable, local.Type).Shape() != types.Interface || len(cfg.definitions[local.ID]) != 1 {
			continue
		}
		if _, escaped := cfg.protected[local.ID]; escaped {
			continue
		}
		_, value := singleLocalStore(&function.Body[cfg.definitions[local.ID][0]])
		if value == nil {
			continue
		}
		concrete := value.Type
		if len(value.ResultTypes) == 1 {
			concrete = value.ResultTypes[0]
		}
		if value.Kind == hir.ExprConvert && value.Operand != nil && types.View(&program.TypeTable, concrete).Shape() == types.Interface {
			concrete = value.Operand.Type
			if len(value.Operand.ResultTypes) == 1 {
				concrete = value.Operand.ResultTypes[0]
			}
		}
		if concrete.Kind == types.Named && types.View(&program.TypeTable, concrete).Shape() != types.Interface {
			known[local.ID] = concrete
		}
	}
	if len(known) == 0 {
		return
	}
	for pc := range function.Body {
		for expression := range statementExpressions(&function.Body[pc]) {
			visitValueExpression(expression, func(call *hir.Expression) bool {
				if call.Kind != hir.ExprCallInterface || call.Operand == nil || call.Operand.Kind != hir.ExprLocal || len(call.ResultTypes) != 1 {
					return true
				}
				local := call.Operand.Local
				concrete, valid := known[local]
				if !valid || !cfg.dominates(cfg.definitions[local][0], pc) {
					return true
				}
				node, found := program.TypeTable.Named(concrete.Named)
				if !found {
					return true
				}
				for _, method := range node.Methods {
					if method.Name != call.Field || !types.NewRelations(&program.TypeTable).Identical(method.Receiver, concrete).OK || method.FunctionID == "" ||
						method.ModulePath != "" && method.ModulePath != program.ModulePath {
						continue
					}
					receiver := hir.Expression{Kind: hir.ExprTypeAssert, Type: concrete, Operand: call.Operand}
					call.Kind, call.Function, call.ModulePath, call.Type = hir.ExprCallDirect, method.FunctionID, "", call.ResultTypes[0]
					call.Args = append([]hir.Expression{receiver}, call.Args...)
					call.Operand, call.Field = nil, ""
					facts.invalidate()
					break
				}
				return true
			})
		}
	}
}
