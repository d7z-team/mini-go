// Package optimize simplifies typed HIR without changing source evaluation order.
package optimize

import (
	"errors"
	"fmt"
	"slices"

	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/types"
)

// Level selects the optional HIR pipeline, including call-site inlining at O2.
type Level uint8

const (
	LevelNone Level = iota
	LevelDefault
	LevelFull
)

// Apply optimizes a program using its local function definitions.
func Apply(program hir.Program, level Level) (hir.Program, error) {
	return ApplyWithImports(program, level, nil, nil)
}

func ApplyWithImports(program hir.Program, level Level, imports map[string]InlineModule, report func(InlineDecision)) (hir.Program, error) {
	return ApplyWithProfile(program, level, imports, report, nil)
}

func ApplyWithProfile(program hir.Program, level Level, imports map[string]InlineModule, report func(InlineDecision), profile *Profile) (hir.Program, error) {
	if profile != nil && profile.hotSites == nil {
		var err error
		profile, _, err = profile.Normalize()
		if err != nil {
			return hir.Program{}, err
		}
	}
	if level > LevelFull {
		return hir.Program{}, fmt.Errorf("unsupported HIR optimization level %d", level)
	}
	if level == LevelNone {
		return program, nil
	}
	out := program
	out.Functions = slices.Clone(program.Functions)
	results := make(map[string][]types.TypeRef, len(program.Functions))
	for i := range program.Functions {
		fn := &program.Functions[i]
		results[fn.ID] = fn.Signature.Results
	}
	constants := make(map[string]*constant.Value, len(program.Constants))
	for _, constant := range program.Constants {
		constants[constant.ID] = constant.Value
	}
	var analyses []functionFacts
	if level == LevelFull {
		analyses = make([]functionFacts, len(out.Functions))
	}
	for i := range out.Functions {
		fn := &out.Functions[i]
		fn.Body = cloneStatements(fn.Body)
		facts := functionFacts{function: fn}
		if err := facts.simplifyControlFlow(constants); err != nil {
			return hir.Program{}, fmt.Errorf("function %s: %w", fn.ID, err)
		}
		if level == LevelDefault {
			markDirectTailCall(fn, results)
			continue
		}
		foldBooleanBranches(fn.Body)
		if facts.propagateLocalValues(&out.TypeTable) {
			if err := facts.simplifyControlFlow(constants); err != nil {
				return hir.Program{}, fmt.Errorf("function %s: %w", fn.ID, err)
			}
		}
		facts.eliminateDeadLocalStores()
		analyses[i] = facts
	}
	if level == LevelDefault {
		return out, nil
	}

	leaves := inlineSmallPureCalls(&out)
	inlined := inlineSourceCalls(&out, imports, report, profile)
	for i := range analyses {
		facts := &analyses[i]
		fn := facts.function
		if inlined[fn.ID] || leaves[fn.ID] {
			facts.invalidate()
			if err := facts.simplifyControlFlow(constants); err != nil {
				return hir.Program{}, fmt.Errorf("function %s after inline: %w", fn.ID, err)
			}
		}
		facts.scalarizePrivateRecords(&out.TypeTable)
		facts.devirtualizeKnownInterfaces(&out)
		facts.reuseFunctionValues(&out.TypeTable)
		if foldIntegerComparisons(fn, &out.TypeTable) {
			facts.invalidate()
		}
		facts.propagateLocalValues(&out.TypeTable)
		if err := facts.simplifyControlFlow(constants); err != nil {
			return hir.Program{}, fmt.Errorf("function %s after value flow: %w", fn.ID, err)
		}
		facts.eliminateDeadLocalStores()
		markDirectTailCall(fn, results)
		if facts.scheduleScalarStores(&out.TypeTable) {
			facts.propagateLocalValues(&out.TypeTable)
			facts.eliminateDeadLocalStores()
		}
	}
	return out, nil
}

func markDirectTailCall(function *hir.Function, results map[string][]types.TypeRef) {
	if len(function.ResultLocals) != 0 || len(function.Body) == 0 {
		return
	}
	last := &function.Body[len(function.Body)-1]
	if last.Kind != hir.StmtReturn || len(last.Results) != 1 {
		return
	}
	call := last.Results[0]
	if call.Kind != hir.ExprCallDirect || call.ModulePath != "" || call.ResultCount != len(function.Signature.Results) {
		return
	}
	target, exists := results[call.Function]
	if !exists || !slices.Equal(target, function.Signature.Results) {
		return
	}
	last.Kind = hir.StmtTailCallDirect
	last.Expr = call
	last.Results = nil
}

func cloneStatements(statements []hir.Statement) []hir.Statement {
	out := slices.Clone(statements)
	for index := range out {
		out[index].Inline = slices.Clone(statements[index].Inline)
		out[index].SourcePoints = slices.Clone(statements[index].SourcePoints)
		out[index].TypeCases = slices.Clone(statements[index].TypeCases)
		out[index].ValueCases = slices.Clone(statements[index].ValueCases)
		for i := range out[index].ValueCases {
			out[index].ValueCases[i].Value = cloneExpression(out[index].ValueCases[i].Value)
		}
		out[index].SelectCases = slices.Clone(statements[index].SelectCases)
		out[index].Targets = slices.Clone(statements[index].Targets)
		out[index].Expr = cloneExpression(statements[index].Expr)
		out[index].Object = cloneExpression(statements[index].Object)
		out[index].Index = cloneExpression(statements[index].Index)
		out[index].Results = cloneExpressions(statements[index].Results)
		out[index].Values = cloneExpressions(statements[index].Values)
		out[index].Args = cloneExpressions(statements[index].Args)
	}
	return out
}

func cloneExpressions(expressions []hir.Expression) []hir.Expression {
	if expressions == nil {
		return nil
	}
	out := make([]hir.Expression, len(expressions))
	for index, expression := range expressions {
		out[index] = cloneExpression(expression)
	}
	return out
}

func cloneExpression(expression hir.Expression) hir.Expression {
	out := expression
	if expression.CallSite != nil {
		out.CallSite = new(*expression.CallSite)
	}
	out.OpSet = slices.Clone(expression.OpSet)
	out.Statements = cloneStatements(expression.Statements)
	for _, child := range [...]**hir.Expression{
		&out.Left, &out.Right, &out.Operand, &out.Bind, &out.Body,
		&out.Size, &out.Index, &out.Start, &out.End, &out.Max,
	} {
		if *child != nil {
			*child = new(cloneExpression(**child))
		}
	}
	out.Args = cloneExpressions(expression.Args)
	out.Elements = cloneExpressions(expression.Elements)
	if expression.Entries != nil {
		out.Entries = make([]hir.MapEntry, len(expression.Entries))
		for index, entry := range expression.Entries {
			out.Entries[index] = hir.MapEntry{Key: cloneExpression(entry.Key), Value: cloneExpression(entry.Value)}
		}
	}
	if expression.Fields != nil {
		out.Fields = make([]hir.FieldValue, len(expression.Fields))
		for index, field := range expression.Fields {
			out.Fields[index] = hir.FieldValue{Name: field.Name, Value: cloneExpression(field.Value)}
		}
	}
	out.Locals = slices.Clone(expression.Locals)
	out.Captures = slices.Clone(expression.Captures)
	out.Path = slices.Clone(expression.Path)
	out.ResultTypes = slices.Clone(expression.ResultTypes)
	return out
}

// Each pass compacts the function's private statement slice in place. A jump
// can also change the graph without changing the length of the body.
func (facts *functionFacts) simplifyControlFlow(constants map[string]*constant.Value) error {
	body := facts.function.Body
	if _, err := labelIndexes(body); err != nil {
		return err
	}
	limit := len(body)*2 + 8
	for range limit {
		var changed, passChanged bool
		body, changed = foldConstantBranches(body, constants)
		body, passChanged = coalesceLabels(body)
		changed = changed || passChanged
		body, passChanged = simplifyBranchFallthrough(body)
		changed = changed || passChanged
		labels, err := labelIndexes(body)
		if err != nil {
			return err
		}
		passChanged, err = threadJumps(body, labels)
		if err != nil {
			return err
		}
		changed = changed || passChanged
		body, passChanged, err = retainReachable(body, labels)
		if err != nil {
			return err
		}
		changed = changed || passChanged
		body, passChanged = removeRedundantJumps(body)
		changed = changed || passChanged
		body, passChanged = removeUnreferencedLabels(body)
		changed = changed || passChanged
		if !changed {
			clear(facts.function.Body[len(body):])
			facts.function.Body = body
			return nil
		}
		facts.invalidate()
	}
	return errors.New("control-flow optimization did not converge")
}

func foldConstantBranches(body []hir.Statement, constants map[string]*constant.Value) ([]hir.Statement, bool) {
	out := body[:0]
	var pending []hir.Location
	changed := false
	for _, statement := range body {
		if statement.Kind == hir.StmtJumpIf {
			if value := booleanValue(&statement.Expr, constants); value != nil {
				changed = true
				if (value.Text == "true") != statement.BranchNegated {
					statement.Kind = hir.StmtJump
					statement.BranchNegated = false
					statement.Expr = hir.Expression{}
				} else {
					pending = appendUniqueLocations(pending, statement.SourcePoints)
					continue
				}
			}
		}
		if len(pending) != 0 {
			statement.SourcePoints = prependUniqueLocations(pending, statement.SourcePoints)
			pending = nil
		}
		out = append(out, statement)
	}
	if len(pending) != 0 && len(out) != 0 {
		out[len(out)-1].SourcePoints = appendUniqueLocations(out[len(out)-1].SourcePoints, pending)
	}
	return out, changed
}

// simplifyBranchFallthrough changes only the polarity of the conditional edge.
// Inverting a comparison operator would be incorrect for unordered floats.
func simplifyBranchFallthrough(body []hir.Statement) ([]hir.Statement, bool) {
	out := body[:0]
	changed := false
	for index := 0; index < len(body); index++ {
		statement := body[index]
		if statement.Kind == hir.StmtJumpIf && index+2 < len(body) && body[index+1].Kind == hir.StmtJump {
			for next := index + 2; next < len(body) && body[next].Kind == hir.StmtLabel; next++ {
				if body[next].Label == statement.Label {
					statement.Label = body[index+1].Label
					statement.BranchNegated = !statement.BranchNegated
					statement.SourcePoints = appendUniqueLocations(statement.SourcePoints, body[index+1].SourcePoints)
					index++
					changed = true
					break
				}
			}
		}
		out = append(out, statement)
	}
	return out, changed
}

func coalesceLabels(body []hir.Statement) ([]hir.Statement, bool) {
	aliases := make(map[string]string)
	out := body[:0]
	changed := false
	for _, statement := range body {
		if statement.Kind == hir.StmtLabel && len(out) != 0 && out[len(out)-1].Kind == hir.StmtLabel {
			canonical := out[len(out)-1].Label
			aliases[statement.Label] = canonical
			out[len(out)-1].SourcePoints = appendUniqueLocations(out[len(out)-1].SourcePoints, statement.SourcePoints)
			changed = true
			continue
		}
		out = append(out, statement)
	}
	if len(aliases) == 0 {
		return out, changed
	}
	for index := range out {
		if out[index].Kind != hir.StmtJump && out[index].Kind != hir.StmtJumpIf && out[index].Kind != hir.StmtTypeDispatch && out[index].Kind != hir.StmtSwitchValue {
			continue
		}
		if target, ok := aliases[out[index].Label]; ok {
			out[index].Label = target
		}
		for i := range out[index].TypeCases {
			c := &out[index].TypeCases[i]
			if target, ok := aliases[c.Label]; ok {
				c.Label = target
			}
		}
		for i := range out[index].ValueCases {
			c := &out[index].ValueCases[i]
			if target, ok := aliases[c.Label]; ok {
				c.Label = target
			}
		}
	}
	return out, true
}

func threadJumps(body []hir.Statement, labels map[string]int) (bool, error) {
	changed := false
	for index := range body {
		if body[index].Kind != hir.StmtJump && body[index].Kind != hir.StmtJumpIf {
			continue
		}
		target := body[index].Label
		seen := make(map[string]struct{})
		for {
			labelIndex, exists := labels[target]
			if !exists {
				return false, fmt.Errorf("jump references unknown label %q", target)
			}
			if _, cycle := seen[target]; cycle {
				break
			}
			seen[target] = struct{}{}
			next := labelIndex + 1
			for next < len(body) && body[next].Kind == hir.StmtLabel {
				next++
			}
			if next >= len(body) || body[next].Kind != hir.StmtJump || body[next].Label == target {
				break
			}
			target = body[next].Label
		}
		if target != body[index].Label {
			body[index].Label = target
			changed = true
		}
	}
	return changed, nil
}

func retainReachable(body []hir.Statement, labels map[string]int) ([]hir.Statement, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	reachable := make([]bool, len(body))
	queue := []int{0}
	for len(queue) != 0 {
		index := queue[0]
		queue = queue[1:]
		if index < 0 || index >= len(body) || reachable[index] {
			continue
		}
		reachable[index] = true
		statement := body[index]
		switch statement.Kind {
		case hir.StmtSwitchValue, hir.StmtTypeDispatch:
			branches := []string{statement.Label}
			for _, c := range statement.TypeCases {
				branches = append(branches, c.Label)
			}
			for _, c := range statement.ValueCases {
				branches = append(branches, c.Label)
			}
			for _, label := range branches {
				target, exists := labels[label]
				if !exists {
					return nil, false, fmt.Errorf("dispatch references unknown label %q", label)
				}
				queue = append(queue, target)
			}
		case hir.StmtJump:
			target, exists := labels[statement.Label]
			if !exists {
				return nil, false, fmt.Errorf("jump references unknown label %q", statement.Label)
			}
			queue = append(queue, target)
		case hir.StmtJumpIf:
			target, exists := labels[statement.Label]
			if !exists {
				return nil, false, fmt.Errorf("jump references unknown label %q", statement.Label)
			}
			queue = append(queue, target, index+1)
		case hir.StmtReturn, hir.StmtTailCallDirect, hir.StmtPanic:
		default:
			queue = append(queue, index+1)
		}
	}
	out := body[:0]
	for index, statement := range body {
		if reachable[index] {
			out = append(out, statement)
		}
	}
	return out, len(out) != len(body), nil
}

func removeRedundantJumps(body []hir.Statement) ([]hir.Statement, bool) {
	remove := make([]bool, len(body))
	for index, statement := range body {
		if statement.Kind != hir.StmtJump {
			continue
		}
		for next := index + 1; next < len(body) && body[next].Kind == hir.StmtLabel; next++ {
			if body[next].Label == statement.Label {
				remove[index] = true
				break
			}
		}
	}
	return removeStatements(body, remove)
}

func removeUnreferencedLabels(body []hir.Statement) ([]hir.Statement, bool) {
	referenced := make(map[string]struct{})
	for _, statement := range body {
		if statement.Kind == hir.StmtJump || statement.Kind == hir.StmtJumpIf || statement.Kind == hir.StmtTypeDispatch || statement.Kind == hir.StmtSwitchValue {
			referenced[statement.Label] = struct{}{}
		}
		for _, match := range statement.TypeCases {
			referenced[match.Label] = struct{}{}
		}
		for _, match := range statement.ValueCases {
			referenced[match.Label] = struct{}{}
		}
	}
	remove := make([]bool, len(body))
	for index, statement := range body {
		if statement.Kind == hir.StmtLabel {
			_, keep := referenced[statement.Label]
			remove[index] = !keep
		}
	}
	return removeStatements(body, remove)
}

func removeStatements(body []hir.Statement, remove []bool) ([]hir.Statement, bool) {
	out := body[:0]
	var pending []hir.Location
	changed := false
	for index, statement := range body {
		if remove[index] {
			changed = true
			pending = appendUniqueLocations(pending, statement.SourcePoints)
			continue
		}
		if len(pending) != 0 {
			statement.SourcePoints = prependUniqueLocations(pending, statement.SourcePoints)
			pending = nil
		}
		out = append(out, statement)
	}
	if len(pending) != 0 && len(out) != 0 {
		out[len(out)-1].SourcePoints = appendUniqueLocations(out[len(out)-1].SourcePoints, pending)
	}
	return out, changed
}

func labelIndexes(body []hir.Statement) (map[string]int, error) {
	labels := make(map[string]int)
	for index, statement := range body {
		if statement.Kind != hir.StmtLabel {
			continue
		}
		if statement.Label == "" {
			return nil, fmt.Errorf("statement %d has an empty label", index)
		}
		if previous, exists := labels[statement.Label]; exists {
			return nil, fmt.Errorf("duplicate label %q at statements %d and %d", statement.Label, previous, index)
		}
		labels[statement.Label] = index
	}
	return labels, nil
}

func prependUniqueLocations(prefix, locations []hir.Location) []hir.Location {
	out := appendUniqueLocations(nil, prefix)
	return appendUniqueLocations(out, locations)
}

func appendUniqueLocations(locations, additions []hir.Location) []hir.Location {
	seen := make(map[hir.Location]struct{}, len(locations)+len(additions))
	out := append([]hir.Location(nil), locations...)
	for _, location := range out {
		seen[location] = struct{}{}
	}
	for _, location := range additions {
		if _, exists := seen[location]; exists {
			continue
		}
		out = append(out, location)
		seen[location] = struct{}{}
	}
	return out
}
