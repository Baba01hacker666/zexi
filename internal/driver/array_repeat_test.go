package driver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestLargeArrayRepeatDebugStack: `let a = [v; N]` over a few hundred KB must
// not build a temporary and copy it, which at -O0 doubles the stack use and
// overflows the default 8 MB stack. The program runs on the default stack.
func TestLargeArrayRepeatDebugStack(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: [i64; 524288] = [3; 524288];
    println(a[524287], a[0]);
    0
}
`
	got, ee := buildAndRun(t, "array_repeat_big", src, driver.Options{OptLevel: "0"})
	if ee != nil {
		t.Fatalf("exited with %v\noutput: %q", ee, got)
	}
	if got != "3 3\n" {
		t.Fatalf("output = %q, want %q", got, "3 3\n")
	}
}

// TestArrayRepeatExpressionFill: a long repeat in expression position (passed
// straight to a call) is filled by a loop and carries every element.
func TestArrayRepeatExpressionFill(t *testing.T) {
	t.Parallel()
	src := `fn pick(a: [i64; 40]) -> i64 {
    a[0] + a[39]
}
fn main() -> i32 {
    println(pick([3; 40]));
    let z: [i64; 20] = [0; 20];
    println(z[19]);
    0
}
`
	wantOutput(t, "array_repeat_expr", src, "6\n0\n")
}

// TestArrayRepeatSourceSize: the C source for a long repeat is a loop, not N
// copies of the element, so a large array does not bloat the emitted C.
func TestArrayRepeatSourceSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "repeat_size.zx")
	prog := "fn main() -> i32 {\n    let a: [i64; 100000] = [0; 100000];\n    println(a[0]);\n    0\n}\n"
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	em := diag.NewEmitter()
	art, ok := driver.FrontEnd(src, driver.Options{OptLevel: "0"}, em)
	if !ok || art == nil {
		t.Fatal("front end reported errors")
	}
	c := art.CSrc
	if len(c) > 64*1024 {
		t.Fatalf("emitted C is %d bytes; a 100000-element repeat should be a loop", len(c))
	}
	if strings.Count(c, "0, 0, 0, 0") > 2 {
		t.Fatalf("repeat literal was unrolled into the C source")
	}
}
