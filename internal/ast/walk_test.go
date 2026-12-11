package ast_test

import (
	"testing"

	"zexi/internal/ast"
	"zexi/internal/parser"
)

func TestWalkVisitsNestedExpressions(t *testing.T) {
	src := `fn add(a: i64, b: i64) -> i64 { a + b }
fn main() -> i32 {
    let f: fn(i64, i64) -> i64 = add;
    if f(1, 2) > 0 {
        println("yes");
    }
    0
}`
	file, diags := parser.Parse(0, 0, []byte(src))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}

	var calls, ifs int
	ast.Walk(file, func(e ast.Expr) {
		switch e.(type) {
		case *ast.CallExpr:
			calls++
		case *ast.IfExpr:
			ifs++
		}
	})
	if calls < 2 || ifs < 1 {
		t.Fatalf("Walk saw %d calls and %d if-expressions, want at least 2 calls and 1 if", calls, ifs)
	}
}
