package optimize

import (
	"strconv"
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
)

func FuzzDominanceAcrossBranches(f *testing.F) {
	f.Add([]byte{1, 2, 3, 0})
	f.Add([]byte{0})
	f.Add([]byte{128, 255, 1, 128})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		data = data[:min(len(data), 32)]
		body := make([]hir.Statement, 0, len(data)*2+1)
		for i, value := range data {
			kind := hir.StmtJumpIf
			if value&128 != 0 {
				kind = hir.StmtJump
			}
			body = append(body, hir.Statement{Kind: hir.StmtLabel, Label: strconv.Itoa(i)}, hir.Statement{Kind: kind, Label: strconv.Itoa(int(value) % len(data))})
		}
		body = append(body, hir.Statement{Kind: hir.StmtReturn})
		cfg := buildControlFlow(body)
		reachable := func(removed int) []bool {
			seen := make([]bool, len(body))
			pending := []int{0}
			for len(pending) != 0 {
				pc := pending[len(pending)-1]
				pending = pending[:len(pending)-1]
				if pc == removed || seen[pc] {
					continue
				}
				seen[pc] = true
				pending = append(pending, cfg.successors[pc]...)
			}
			return seen
		}
		all := reachable(-1)
		for definition := range body {
			without := reachable(definition)
			for use := range body {
				want := definition != use && all[use] && !without[use]
				if got := cfg.dominates(definition, use); got != want {
					t.Fatalf("dominates(%d,%d)=%v want %v edges=%v", definition, use, got, want, cfg.successors)
				}
			}
		}
	})
}
