package compiler

import "testing"

func TestCompileSourceWithUnicodeIdentifierCategories(t *testing.T) {
	result, err := compileTestSource("example/unicode", "unicode.mgo", `
package main

const 变量١ = 41

func Main() int64 {
	return int64(变量١ + 1)
}
`)
	if err != nil {
		t.Fatalf("compileTestSource failed: %v", err)
	}
	if !result.OK() {
		t.Fatalf("expected no diagnostics, got %#v", result.Diagnostics)
	}
	requireArtifactHash(t, result)
}

func TestCompileSourceRejectsInvalidUnicodeIdentifierStart(t *testing.T) {
	result, err := compileTestSource("example/unicode", "unicode.mgo", `
package main

var ١abc = 1
`)
	if err != nil {
		t.Fatalf("compileTestSource failed: %v", err)
	}
	if result.OK() {
		t.Fatalf("expected diagnostics for invalid Unicode identifier start")
	}
	requireCompileDiagnostic(t, result.Diagnostics, "scanner.token.illegal")
}
