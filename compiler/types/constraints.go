package types

// SatisfiesConstraint checks a concrete argument against a resolved type set.
// The second result reports whether the available type graph was sufficient.
func (r Relations) SatisfiesConstraint(argument, constraint TypeRef) (satisfies, complete bool) {
	if !r.Table.TypeExact(argument) || !r.Table.TypeExact(constraint) {
		return false, false
	}
	active := make(map[TypeRef]bool)
	var matches func(TypeRef) (bool, bool)
	matches = func(ref TypeRef) (bool, bool) {
		ref = r.ResolveAlias(ref)
		if !ref.Valid() || active[ref] || len(active) >= 128 {
			return false, false
		}
		if ref.Kind == Named {
			if _, resolved := r.Table.Named(ref.Named); !resolved {
				return false, false
			}
		}
		node, ok := r.interfaceNode(ref)
		if !ok {
			return r.Identical(argument, ref).OK, true
		}
		if r.View(ref).ComparableConstraint() {
			return r.Comparable(argument).OK, true
		}
		source, sourceInterface := r.interfaceNode(argument)
		if !r.implementsMethods(argument, source, sourceInterface, node.Methods).OK {
			return false, true
		}
		active[ref] = true
		defer delete(active, ref)
		union, unionMatch, unresolvedUnion := false, false, false
		for _, term := range node.Terms {
			var fits, known bool
			if term.Approx {
				fits, known = r.UnderlyingIdentical(argument, term.Type).OK, true
			} else {
				fits, known = matches(term.Type)
			}
			if term.Union {
				union = true
				unionMatch = unionMatch || fits
				unresolvedUnion = unresolvedUnion || !known
			} else if !fits {
				return false, known
			}
		}
		return !union || unionMatch, !union || unionMatch || !unresolvedUnion
	}
	return matches(constraint)
}
