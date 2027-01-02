package driver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestWrappingOperators checks `+%`, `-%`, `*%` and their compound forms. They
// are modular in every profile: the result is the low bits of the exact value,
// with no debug overflow check, for every integer width and for signed types.
// The expected values are computed independently of the compiler.
func TestWrappingOperators(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: u8 = 250;
    let b: u8 = a +% 10;
    let c: i8 = 127;
    let d: i8 = c +% 1;
    let e: i64 = 6364136223846793005;
    let f: i64 = e *% 3 +% 7;
    let mut g: i32 = 2147483647;
    g +%= 1;
    let mut h: u16 = 3;
    h *%= 30000;
    let k: i64 = 0 -% 1;
    let mut m: u64 = 5;
    m -%= 7;
    println(b, d, f, g, h, k, m);
    0
}
`
	want := "4 -128 645664597830827406 -2147483648 24464 -1 18446744073709551614\n"
	for _, opt := range []string{"0", "1"} {
		got, ee := buildAndRun(t, "wrapping_"+opt, src, driver.Options{OptLevel: opt})
		if ee != nil {
			t.Fatalf("-O%s: exited with %v\noutput: %q", opt, ee, got)
		}
		if got != want {
			t.Fatalf("-O%s: output = %q, want %q", opt, got, want)
		}
	}
}

// TestWrappingOperatorsRejectNonIntegers: the wrapping forms are defined only
// on integers, so a float or a String operand is a type error.
func TestWrappingOperatorsRejectNonIntegers(t *testing.T) {
	t.Parallel()
	for _, prog := range []string{
		"fn main() -> i32 {\n    let x: f64 = 1.5 +% 2.0;\n    0\n}\n",
		"fn main() -> i32 {\n    let mut x: f64 = 1.5;\n    x *%= 2.0;\n    0\n}\n",
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "bad.zx")
		if err := os.WriteFile(path, []byte(prog), 0o644); err != nil {
			t.Fatal(err)
		}
		em := diag.NewEmitter()
		if _, ok := driver.FrontEndFiles([]string{path}, driver.Options{}, em); ok {
			t.Fatalf("expected a type error for %q", prog)
		}
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		if !strings.Contains(sb.String(), "wrapping operators require integers") {
			t.Fatalf("wrong diagnostic:\n%s", sb.String())
		}
	}
}

// TestWrappingLexing: `+%` is one token, so `a +%b` is a wrapping add rather
// than `a + %b`, and `a + b` and `a % b` keep their meaning.
func TestWrappingLexing(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: i64 = 7;
    let b: i64 = 3;
    println(a +%b, a + b, a % b, a *%b, a -%b);
    0
}
`
	wantOutput(t, "wrapping_lex", src, "10 10 1 21 4\n")
}
