package semantic

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (a *analyzer) typeParameterIndexTypes(ref types.TypeRef) (types.TypeRef, types.TypeRef, bool) {
	terms, ok := a.typeParameterTerms(ref)
	if !ok {
		return types.TypeRef{}, types.TypeRef{}, false
	}
	var key, elem types.TypeRef
	var mapIndex bool
	for _, term := range terms {
		termKey, termElem, valid := a.indexTypes(term)
		termMap := a.info.Relations.View(term).Shape() == types.Map
		if !valid {
			return types.TypeRef{}, types.TypeRef{}, false
		}
		if !key.Valid() {
			key, elem = termKey, termElem
			mapIndex = termMap
			continue
		}
		if mapIndex != termMap || !a.info.Relations.Identical(key, termKey).OK || !a.info.Relations.Identical(elem, termElem).OK {
			return types.TypeRef{}, types.TypeRef{}, false
		}
	}
	return key, elem, key.Valid() && elem.Valid()
}

func (a *analyzer) indexTypes(ref types.TypeRef) (types.TypeRef, types.TypeRef, bool) {
	view := a.info.Relations.View(ref)
	if _, elem, ok := view.Array(); ok {
		return types.Builtin(types.PrimitiveInt), elem, true
	}
	if elem, ok := view.Elem(); ok && view.Shape() == types.Slice {
		return types.Builtin(types.PrimitiveInt), elem, true
	}
	if key, elem, ok := view.Map(); ok {
		return key, elem, true
	}
	if primitive, ok := view.Primitive(); ok && primitive == types.PrimitiveString {
		return types.Builtin(types.PrimitiveInt), types.Builtin(types.PrimitiveUint8), true
	}
	if elem, ok := view.Elem(); ok && view.Shape() == types.Pointer {
		if _, arrayElem, array := a.info.Relations.View(elem).Array(); array {
			return types.Builtin(types.PrimitiveInt), arrayElem, true
		}
	}
	return types.TypeRef{}, types.TypeRef{}, false
}

func (a *analyzer) typeParameterSliceable(ref types.TypeRef, full bool) bool {
	terms, ok := a.typeParameterTerms(ref)
	if !ok {
		return false
	}
	var common types.TypeRef
	hasString, byteSequence := false, true
	for _, term := range terms {
		_, current, valid := a.indexTypes(term)
		view := a.info.Relations.View(term)
		shape := view.Shape()
		if !valid || shape == types.Map {
			return false
		}
		if !common.Valid() {
			common = view.Underlying()
		}
		stringTerm := primitiveIs(view, types.PrimitiveString)
		hasString = hasString || stringTerm
		byteSequence = byteSequence && (stringTerm || shape == types.Slice && a.info.Relations.Identical(current, types.Builtin(types.PrimitiveUint8)).OK)
	}
	if hasString {
		return !full && byteSequence
	}
	for _, term := range terms {
		if !a.info.Relations.UnderlyingIdentical(common, term).OK {
			return false
		}
	}
	return common.Valid()
}

func (a *analyzer) typeParameterPointerElem(ref types.TypeRef) (types.TypeRef, bool) {
	terms, ok := a.typeParameterTerms(ref)
	if !ok {
		return types.TypeRef{}, false
	}
	var elem types.TypeRef
	for _, term := range terms {
		current, valid := a.info.Relations.View(term).Elem()
		if !valid || a.info.Relations.View(term).Shape() != types.Pointer ||
			elem.Valid() && !a.info.Relations.Identical(elem, current).OK {
			return types.TypeRef{}, false
		}
		elem = current
	}
	return elem, elem.Valid()
}

func (a *analyzer) typeParameterReceiveElem(ref types.TypeRef) (types.TypeRef, bool) {
	terms, ok := a.typeParameterTerms(ref)
	if !ok {
		return types.TypeRef{}, false
	}
	var elem types.TypeRef
	for _, term := range terms {
		direction, current, valid := a.info.Relations.View(term).Waitable()
		if !valid || direction == types.ChannelSend || elem.Valid() && !a.info.Relations.Identical(elem, current).OK {
			return types.TypeRef{}, false
		}
		elem = current
	}
	return elem, elem.Valid()
}

func (a *analyzer) validateSend(stmt *ast.Statement) {
	if len(stmt.Left) != 1 || len(stmt.Right) != 1 {
		return
	}
	channel := a.info.Exprs[stmt.Left[0].NodeID].Type
	if channel.Kind != types.TypeParameter {
		if direction, elem, ok := a.info.Relations.View(channel).Waitable(); ok && direction != types.ChannelReceive {
			a.validateAssignments(stmt.Right, []types.TypeRef{elem})
		} else if a.info.TypeExact(channel) {
			a.addDiagnostic("hirgen.send.direction", "send target must be a send-capable channel", stmt.Left[0].Span)
		}
		return
	}
	if !a.typeParameterInScope(channel, stmt.Left[0].NodeID) {
		return
	}
	terms, ok := a.typeParameterTerms(channel)
	if !ok {
		if !a.deferTypeParameterCheck(channel) {
			a.addDiagnostic("semantic.generic.send_constraint", "type parameter constraint does not permit send", stmt.Span)
		}
		return
	}
	var elem types.TypeRef
	for _, term := range terms {
		direction, current, valid := a.info.Relations.View(term).Waitable()
		if !valid || direction == types.ChannelReceive || elem.Valid() && !a.info.Relations.Identical(elem, current).OK {
			a.addDiagnostic("semantic.generic.send_constraint", "type parameter constraint does not permit send", stmt.Span)
			return
		}
		elem = current
	}
	a.validateAssignments(stmt.Right, []types.TypeRef{elem})
}

func (a *analyzer) validateBuiltinOperandTypes(expr *ast.Expression, name string) {
	name = strings.TrimSpace(name)
	for i := range expr.Args {
		if !builtinOperandPosition(name, i) {
			continue
		}
		ref := a.builtinArgumentType(expr.Args[i])
		if ref.Kind != types.TypeParameter || !a.typeParameterInScope(ref, expr.NodeID) {
			if a.inLayout && name != "complex" && a.info.TypeExact(ref) && !a.builtinTypesAllowed(name, i, []types.TypeRef{ref}) {
				a.addDiagnostic("hirgen.builtin."+name+".type", "invalid operand for "+name, expr.Args[i].Span)
				return
			}
			continue
		}
		terms, ok := a.typeParameterTerms(ref)
		if !ok && a.deferTypeParameterCheck(ref) {
			continue
		}
		if !ok || !a.builtinTypesAllowed(name, i, terms) {
			a.addDiagnostic("semantic.generic.builtin_constraint", "type parameter constraint does not permit "+name, expr.Args[i].Span)
			return
		}
	}
}

func builtinOperandPosition(name string, index int) bool {
	switch name {
	case "len", "cap", "append", "clear", "close", "delete", "make":
		return index == 0
	case "copy", "complex", "min", "max":
		return true
	default:
		return false
	}
}

func (a *analyzer) builtinTypesAllowed(name string, index int, terms []types.TypeRef) bool {
	for _, term := range terms {
		view := a.info.Relations.View(term)
		shape := view.Shape()
		allowed := true
		switch name {
		case "len":
			_, primitive := view.Primitive()
			_, _, pointerArray := a.indexTypes(term)
			allowed = shape == types.Array || shape == types.Slice || shape == types.Map || shape == types.Waitable ||
				shape == types.Pointer && pointerArray || primitive && isStringType(view)
		case "cap":
			_, _, pointerArray := a.indexTypes(term)
			allowed = shape == types.Array || shape == types.Slice || shape == types.Waitable || shape == types.Pointer && pointerArray
		case "append":
			allowed = shape == types.Slice
		case "clear":
			allowed = shape == types.Slice || shape == types.Map
		case "close":
			direction, _, ok := view.Waitable()
			allowed = ok && direction != types.ChannelReceive
		case "delete":
			allowed = shape == types.Map
		case "copy":
			allowed = shape == types.Slice || index == 1 && isStringType(view)
		case "complex":
			allowed = false
		case "min", "max":
			allowed = view.Ordered()
		case "make":
			allowed = shape == types.Slice || shape == types.Map || shape == types.Waitable
		}
		if !allowed {
			return false
		}
	}
	return len(terms) != 0
}
