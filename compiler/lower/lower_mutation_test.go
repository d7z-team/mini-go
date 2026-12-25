package lower

import (
	"testing"

	"github.com/d7z-team/mini-go/compiler/ast"
	ir "github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/parser"
)

func TestLowerCompoundAssignment(t *testing.T) {
	intType := ast.TypeExpr{Kind: ast.TypeName, Name: "Int64"}
	program, diagnostics := lowerTestProgram(ast.Program{
		ModulePath: "example/main",
		Package:    "main",
		Files: []ast.File{{
			Path: "main.mgo",
			Decls: []ast.Decl{{
				Kind: ast.DeclFunc,
				Func: &ast.FuncDecl{
					Name:    "Main",
					Results: []ast.Field{{Type: intType}},
					Body: ast.BlockStmt{Stmts: []ast.Statement{{
						Kind: ast.StmtDecl,
						Decls: []ast.Decl{{
							Kind: ast.DeclVar,
							Var: &ast.ValueDecl{
								Names:  []string{"x"},
								Type:   intType,
								Values: []ast.Expression{{Kind: ast.ExprLiteral, Literal: "40", Type: &intType}},
							},
						}},
					}, {
						Kind:  ast.StmtAssign,
						Op:    "+=",
						Left:  []ast.Expression{{Kind: ast.ExprIdent, Name: "x"}},
						Right: []ast.Expression{{Kind: ast.ExprLiteral, Literal: "2", Type: &intType}},
					}, {
						Kind:    ast.StmtReturn,
						Results: []ast.Expression{{Kind: ast.ExprIdent, Name: "x"}},
					}}},
				},
			}},
		}},
	})
	if len(diagnostics) != 0 {
		t.Fatalf("Lower returned diagnostics: %#v", diagnostics)
	}
	fn, ok := findFunction(program.Functions, "fn.Main")
	if !ok {
		t.Fatalf("expected Main function, got %#v", program.Functions)
	}
	if len(fn.Body) < 2 || fn.Body[1].Kind != ir.StmtStoreLocal {
		t.Fatalf("expected compound assignment to lower to local store, got %#v", fn.Body)
	}
	value := fn.Body[1].Expr
	if value.Kind != ir.ExprBinary || value.Operator != "+" {
		t.Fatalf("expected += to lower to + binary expression, got %#v", value)
	}
	if value.Left == nil || value.Left.Kind != ir.ExprLocal || value.Left.Local != "local.x" {
		t.Fatalf("expected compound assignment to read x, got %#v", value.Left)
	}
}

func TestLowerBitClearAssignment(t *testing.T) {
	intType := ast.TypeExpr{Kind: ast.TypeName, Name: "Uint8"}
	program, diagnostics := lowerTestProgram(ast.Program{
		ModulePath: "example/main",
		Package:    "main",
		Files: []ast.File{{
			Path: "main.mgo",
			Decls: []ast.Decl{{
				Kind: ast.DeclFunc,
				Func: &ast.FuncDecl{
					Name:    "Main",
					Results: []ast.Field{{Type: intType}},
					Body: ast.BlockStmt{Stmts: []ast.Statement{{
						Kind: ast.StmtDecl,
						Decls: []ast.Decl{{
							Kind: ast.DeclVar,
							Var: &ast.ValueDecl{
								Names:  []string{"bits"},
								Type:   intType,
								Values: []ast.Expression{{Kind: ast.ExprLiteral, Literal: "7", Type: &intType}},
							},
						}},
					}, {
						Kind:  ast.StmtAssign,
						Op:    "&^=",
						Left:  []ast.Expression{{Kind: ast.ExprIdent, Name: "bits"}},
						Right: []ast.Expression{{Kind: ast.ExprLiteral, Literal: "2", Type: &intType}},
					}, {
						Kind:    ast.StmtReturn,
						Results: []ast.Expression{{Kind: ast.ExprIdent, Name: "bits"}},
					}}},
				},
			}},
		}},
	})
	if len(diagnostics) != 0 {
		t.Fatalf("Lower returned diagnostics: %#v", diagnostics)
	}
	fn, ok := findFunction(program.Functions, "fn.Main")
	if !ok || len(fn.Body) < 2 {
		t.Fatalf("expected Main function, got %#v", program.Functions)
	}
	value := fn.Body[1].Expr
	if value.Kind != ir.ExprBinary || value.Operator != "&^" {
		t.Fatalf("expected &^= to lower to &^ binary expression, got %#v", value)
	}
}

func TestLowerIncDecAssignment(t *testing.T) {
	intType := ast.TypeExpr{Kind: ast.TypeName, Name: "Int64"}
	program, diagnostics := lowerTestProgram(ast.Program{
		ModulePath: "example/main",
		Package:    "main",
		Files: []ast.File{{
			Path: "main.mgo",
			Decls: []ast.Decl{{
				Kind: ast.DeclFunc,
				Func: &ast.FuncDecl{
					Name:    "Main",
					Results: []ast.Field{{Type: intType}},
					Body: ast.BlockStmt{Stmts: []ast.Statement{{
						Kind: ast.StmtDecl,
						Decls: []ast.Decl{{
							Kind: ast.DeclVar,
							Var: &ast.ValueDecl{
								Names:  []string{"x"},
								Type:   intType,
								Values: []ast.Expression{{Kind: ast.ExprLiteral, Literal: "40", Type: &intType}},
							},
						}},
					}, {
						Kind: ast.StmtAssign,
						Op:   "++",
						Left: []ast.Expression{{Kind: ast.ExprIdent, Name: "x"}},
					}, {
						Kind: ast.StmtAssign,
						Op:   "--",
						Left: []ast.Expression{{Kind: ast.ExprIdent, Name: "x"}},
					}, {
						Kind:    ast.StmtReturn,
						Results: []ast.Expression{{Kind: ast.ExprIdent, Name: "x"}},
					}}},
				},
			}},
		}},
	})
	if len(diagnostics) != 0 {
		t.Fatalf("Lower returned diagnostics: %#v", diagnostics)
	}
	fn, ok := findFunction(program.Functions, "fn.Main")
	if !ok {
		t.Fatalf("expected Main function, got %#v", program.Functions)
	}
	if len(fn.Body) < 3 || fn.Body[1].Kind != ir.StmtStoreLocal || fn.Body[2].Kind != ir.StmtStoreLocal {
		t.Fatalf("expected inc/dec to lower to local stores, got %#v", fn.Body)
	}
	inc := fn.Body[1].Expr
	if inc.Kind != ir.ExprBinary || inc.Operator != "+" {
		t.Fatalf("expected ++ to lower to + binary expression, got %#v", inc)
	}
	dec := fn.Body[2].Expr
	if dec.Kind != ir.ExprBinary || dec.Operator != "-" {
		t.Fatalf("expected -- to lower to - binary expression, got %#v", dec)
	}
}

func TestLowerIndexedAndFieldUpdates(t *testing.T) {
	parsed := parser.ParseSource("example/main", "main.mgo", `package main
type Box struct { Value int }
func Main(values []int, i int, box Box) {
	values[i] = values[i] + 1
	values[i]++
	values[i] += 2
	box.Value--
	box.Value += 2
}
`)
	if len(parsed.Diagnostics) != 0 {
		t.Fatal(parsed.Diagnostics)
	}
	program, diagnostics := lowerTestProgram(parsed.Program)
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics)
	}
	fn, ok := findFunction(program.Functions, "fn.Main")
	if !ok {
		t.Fatal("missing Main")
	}
	if got := countStatements(fn.Body, ir.StmtStoreIndex); got != 3 {
		t.Errorf("indexed slice writes = %d, want 3", got)
	}
	fields := 0
	for _, stmt := range fn.Body {
		if stmt.Kind == ir.StmtStoreIndirect && stmt.Object.Kind == ir.ExprAddressOf &&
			len(stmt.Object.Path) == 1 && stmt.Object.Path[0].Kind == "field" {
			fields++
		}
	}
	if fields != 2 {
		t.Errorf("indirect field writes = %d, want 2", fields)
	}
}
