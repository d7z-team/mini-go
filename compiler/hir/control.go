package hir

// Successors returns control-flow edges for a statement in a labeled body.
func Successors(body []Statement, labels map[string]int, index int) []int {
	statement := body[index]
	switch statement.Kind {
	case StmtSwitchValue:
		out := []int{labels[statement.Label]}
		for _, match := range statement.ValueCases {
			out = append(out, labels[match.Label])
		}
		return out
	case StmtTypeDispatch:
		out := []int{labels[statement.Label]}
		for _, match := range statement.TypeCases {
			out = append(out, labels[match.Label])
		}
		return out
	case StmtJump:
		return []int{labels[statement.Label]}
	case StmtJumpIf:
		out := []int{labels[statement.Label]}
		if index+1 < len(body) {
			out = append(out, index+1)
		}
		return out
	case StmtReturn, StmtTailCallDirect, StmtPanic:
		return nil
	default:
		if index+1 < len(body) {
			return []int{index + 1}
		}
		return nil
	}
}
