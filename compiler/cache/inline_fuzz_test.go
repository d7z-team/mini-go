package cache

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/d7z-team/mini-go/compiler/hir"
)

func FuzzInlineBodyRecords(f *testing.F) {
	f.Add(encodeInlineFunction(&hir.Function{ID: "seed"}))
	f.Add(encodeInlineFunction(&hir.Function{ID: "wrapper", Body: []hir.Statement{{
		Kind: hir.StmtExpr, Expr: hir.Expression{
			Kind: hir.ExprCallDirect, ModulePath: "lib", Function: "work", CallSite: &hir.Location{File: "main.mgo", Line: 5, Column: 12},
		},
	}}}))
	f.Add([]byte{1, 255})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		function, err := decodeInlineFunction(data)
		if err != nil {
			return
		}
		encoded := encodeInlineFunction(&function)
		restored, err := decodeInlineFunction(encoded)
		if err != nil || !reflect.DeepEqual(function, restored) {
			t.Fatalf("inline record round trip: %v", err)
		}
		if !bytes.Equal(encoded, encodeInlineFunction(&restored)) {
			t.Fatal("inline encoding is unstable")
		}
	})
}
