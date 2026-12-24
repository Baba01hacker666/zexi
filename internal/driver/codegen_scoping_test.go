package driver_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	zenc "zexi/internal/codegen/c"
	"zexi/internal/diag"
	"zexi/internal/driver"
)

// buildAndRun compiles src to a binary in a temp dir, runs it, and returns its
// combined stdout/stderr plus the process state.
func buildAndRun(t *testing.T, name, src string, opts driver.Options) (string, *exec.ExitError) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, name+".zx")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name)
	em := diag.NewEmitter()
	if _, ok := driver.Build(path, out, opts, em); !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("failed to build %s:\n%s", name, sb.String())
	}
	cmd := exec.Command(out)
	raw, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil {
		if !errors.As(err, &ee) {
			t.Fatalf("running %s: %v", name, err)
		}
	}
	return string(raw), ee
}

func wantOutput(t *testing.T, name, src, want string) {
	t.Helper()
	got, ee := buildAndRun(t, name, src, testOptions())
	if ee != nil {
		t.Fatalf("%s exited with %v\noutput: %q", name, ee, got)
	}
	if got != want {
		t.Fatalf("%s output mismatch\n got: %q\nwant: %q", name, got, want)
	}
}

// TestBoundsCheckElimination checks the conservative subset: a fixed array
// indexed by a `for i in 0..N` variable, and a shared slice indexed by a
// `for i in 0..s.len()` variable, need no run-time check. The counters must
// agree with the emitted C.
func TestBoundsCheckElimination(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "bce.zx")
	prog := `fn main() -> i32 {
    let mut a: [i64; 16] = [0; 16];
    for i in 0..16 {
        a[i] = i as i64;
    }
    let s: &[i64] = &a;
    let mut n: i64 = 0;
    for i in 0..s.len() {
        n += s[i];
    }
    println(n);
    0
}
`
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	var stats zenc.BoundsStats
	em := diag.NewEmitter()
	art, ok := driver.FrontEndFiles([]string{src}, driver.Options{Bounds: &stats}, em)
	if !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("front end reported errors:\n%s", sb.String())
	}
	if stats.Elided != 2 || stats.Checked != 0 {
		t.Fatalf("bounds stats = %d elided, %d kept; want 2 and 0", stats.Elided, stats.Checked)
	}
	// One occurrence is the helper's definition; a second would be a call.
	if got := strings.Count(art.CSrc, "zx_bounds("); got != 1 {
		t.Fatalf("generated C has %d zx_bounds occurrences, want only the definition", got)
	}
}

// TestBoundsCheckRequiresSameObject is the aliasing guard: a fact about
// `s.len()` where s views a different array must not elide the check on `a`.
func TestBoundsCheckRequiresSameObject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "bce_alias.zx")
	prog := `fn main() -> i32 {
    let a: [i64; 2] = [0; 2];
    let b: [i64; 4] = [0; 4];
    let s: &[i64] = &b;
    for i in 0..s.len() {
        println(a[i]);
    }
    0
}
`
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	var stats zenc.BoundsStats
	em := diag.NewEmitter()
	if _, ok := driver.FrontEndFiles([]string{src}, driver.Options{Bounds: &stats}, em); !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("front end reported errors:\n%s", sb.String())
	}
	if stats.Elided != 0 || stats.Checked != 1 {
		t.Fatalf("bounds stats = %d elided, %d kept; want 0 and 1", stats.Elided, stats.Checked)
	}
}

// TestBoundsCheckStaysAfterAssignment makes sure the proof is dropped when the
// loop variable is written inside the body, and that a genuinely dynamic index
// still panics rather than reading out of bounds.
func TestBoundsCheckStaysAfterAssignment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "bce_mut.zx")
	prog := `fn main() -> i32 {
    let mut a: [i64; 4] = [0; 4];
    for i in 0..4 {
        a[i] = 0;
        i = 9;
        a[i] = 1;
    }
    0
}
`
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	var stats zenc.BoundsStats
	em := diag.NewEmitter()
	if _, ok := driver.FrontEndFiles([]string{src}, driver.Options{Bounds: &stats}, em); !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("front end reported errors:\n%s", sb.String())
	}
	if stats.Elided != 1 || stats.Checked != 1 {
		t.Fatalf("bounds stats = %d elided, %d kept; want 1 and 1", stats.Elided, stats.Checked)
	}

	got, ee := buildAndRun(t, "bce_oob", `fn main() -> i32 {
    let a: [i64; 4] = [0; 4];
    let i: i64 = 9;
    println(a[i as usize]);
    0
}
`, testOptions())
	if ee == nil {
		t.Fatalf("out-of-bounds index did not fail; output %q", got)
	}
	if !strings.Contains(got, "index 9 out of bounds for length 4") {
		t.Fatalf("missing bounds panic, got %q", got)
	}
}

// TestStdTextCounters covers the text helpers used by wc-style tools,
// including the no-trailing-newline case and ASCII whitespace runs.
func TestStdTextCounters(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use text;
fn main() {
    println(text::count_lines(""));
    println(text::count_lines("a"));
    println(text::count_lines("a\n"));
    println(text::count_lines("a\nb\n"));
    println(text::count_lines("a\nb"));
    println(text::count_words(""));
    println(text::count_words("  \n\t"));
    println(text::count_words("a b\nc"));
    println(text::count_words("a  b"));
}
`
	wantOutput(t, "text_counters", src, "0\n0\n1\n2\n1\n0\n0\n3\n2\n")
}

// TestPrintBorrowedStringTemporary covers the print path that binds a
// `String` temporary behind `as_str()` and drops it after printing. The value
// has to be printed correctly, and the generated code must release the receiver
// rather than leaking it.
func TestPrintBorrowedStringTemporary(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    println((String::from("a") + "bc").as_str());
    println(f"value={(String::from("x") + "yz").as_str()}");
}
`
	wantOutput(t, "borrowed_temporary", src, "abc\nvalue=xyz\n")

	// The same expression must still produce a valid result when it escapes
	// as a `str`; that path intentionally keeps the temporary alive.
	escape := `fn make() -> str {
    return (String::from("a") + "bc").as_str();
}
fn main() { println(make()); }
`
	wantOutput(t, "borrowed_escape", escape, "abc\n")
}

// TestNestedLoopVariablesKeepTheirScope is a regression test for a
// miscompilation: `for` lowering bound a placeholder name before the real loop
// variable, which recorded that placeholder in the loop's scope. A nested loop
// whose variable had a different name therefore shadowed the outer variable,
// and every reference to it inside the inner loop named a C identifier that was
// never declared.
func TestNestedLoopVariablesKeepTheirScope(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() -> i32 {
    let mut total = 0;
    for i in 0..3 {
        for j in 0..3 {
            if i == 2 { break; }
            total += i * 10 + j;
        }
    }
    println(total);

    let xs: [i32; 3] = [10, 20, 30];
    let mut prod = 0;
    for x in xs {
        for y in xs {
            prod += x * y;
        }
    }
    println(prod);

    // Three levels deep, with the outermost variable read in the innermost.
    let mut deep = 0;
    for a in 0..2 {
        for b in 0..2 {
            for c in 0..2 {
                deep += a * 100 + b * 10 + c;
            }
        }
    }
    println(deep);
    0
}
`
	// i=0: 0+1+2=3; i=1: 10+11+12=33; i=2 breaks immediately. 3+33=36.
	// (10+20+30)^2 = 3600.
	// a,b,c each in 0..2: (0+1)+(10+11)+(100+101)+(110+111) = 444.
	wantOutput(t, "nested_loops", src, "36\n3600\n444\n")
}

// TestMatchTemporariesDoNotShadowLocals is a regression test for a silent
// wrong-answer miscompilation: the scrutinee and result temporaries of a
// `match` were allocated from the user-name pool, so a user local named `m` or
// `r` was rebound to the compiler temporary inside the arms.
func TestMatchTemporariesDoNotShadowLocals(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `enum E { A(i64), B }

fn main() -> i32 {
    // ` + "`r`" + ` is the name the match-result temporary used to take.
    let r: i64 = 99;
    let y = match r { 99 => r + 1, _ => 0 };
    println(y, r);

    // ` + "`m`" + ` is the name the scrutinee temporary used to take.
    let m: i64 = 5;
    let e = E::A(1);
    match e {
        E::A(v) => println(m, v),
        E::B => println(m, -1),
    }
    println(m);
    0
}
`
	wantOutput(t, "match_shadow", src, "100 99\n5 1\n5\n")
}

// TestFloatToIntCastInRange checks that the guard on float-to-integer casts
// accepts every value whose truncation fits, including negative fractions and
// the top of an unsigned range, for both float widths.
func TestFloatToIntCastInRange(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() -> i32 {
    println(3.9 as i64);
    println(-3.9 as i64);
    println(255.9 as u8);
    let f: f32 = 3.5;
    println(f as i32);
    0
}
`
	wantOutput(t, "float_cast", src, "3\n-3\n255\n3\n")
}

// TestRuntimePanics checks that a run-time fault reports itself, keeps the
// output already written to stdout, and exits with a status a caller can test
// for. Before the panic runtime, every one of these killed the process with a
// signal or a bare abort(), and the C stdout buffer went with it.
func TestRuntimePanics(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "divide_by_zero",
			src: `fn main() -> i32 {
    let d = arg_count() - 1;
    println("before");
    println(5 / d);
    0
}
`,
			want: "before\nzexi panic: attempt to divide by zero\n",
		},
		{
			name: "remainder_by_zero",
			src: `fn main() -> i32 {
    let d = arg_count() - 1;
    println("before");
    println(5 % d);
    0
}
`,
			want: "before\nzexi panic: attempt to calculate the remainder of a division by zero\n",
		},
		{
			name: "index_out_of_bounds",
			src: `fn main() -> i32 {
    let xs: [i32; 3] = [1, 2, 3];
    let i = arg_count() as i64 + 2;
    println("before");
    println(xs[i]);
    0
}
`,
			want: "before\nzexi panic: index 3 out of bounds for length 3\n",
		},
		{
			name: "compound_divide_by_zero",
			src: `fn main() -> i32 {
    let mut x: i64 = 10;
    let d = arg_count() - 1;
    println("before");
    x /= d;
    println(x);
    0
}
`,
			want: "before\nzexi panic: attempt to divide by zero\n",
		},
		{
			name: "compound_remainder_by_zero",
			src: `fn main() -> i32 {
    let mut x: i64 = 10;
    let d = arg_count() - 1;
    println("before");
    x %= d;
    println(x);
    0
}
`,
			want: "before\nzexi panic: attempt to calculate the remainder of a division by zero\n",
		},
		{
			name: "compound_divide_overflow",
			src: `fn main() -> i32 {
    let mut x: i64 = -9223372036854775808;
    let d: i64 = -1;
    println("before");
    x /= d;
    0
}
`,
			want: "before\nzexi panic: attempt to divide with overflow\n",
		},
		{
			name: "compound_shift_count",
			src: `fn main() -> i32 {
    let mut x: i64 = 1;
    let n = arg_count() as i64 + 63;
    println("before");
    x <<= n;
    println(x);
    0
}
`,
			want: "before\nzexi panic: attempt to shift left with overflow\n",
		},
		{
			name: "compound_shift_count_right",
			src: `fn main() -> i32 {
    let mut x: i64 = 1;
    let n = arg_count() as i64 + 63;
    println("before");
    x >>= n;
    println(x);
    0
}
`,
			want: "before\nzexi panic: attempt to shift right with overflow\n",
		},
		{
			name: "float_to_int_out_of_range",
			src: `fn main() -> i32 {
    let f: f64 = 1e300;
    println("before");
    println(f as i64);
    0
}
`,
			want: "before\nzexi panic: attempt to cast a float out of range\n",
		},
		{
			name: "float_to_float_overflow",
			src: `fn main() -> i32 {
    let f: f64 = 1e300;
    println("before");
    let g = f as f32;
    println(g);
    0
}
`,
			want: "before\nzexi panic: attempt to cast a float out of range\n",
		},
		{
			name: "float_to_int_nan",
			src: `fn main() -> i32 {
    let f: f64 = 0.0 / 0.0;
    println("before");
    println(f as i64);
    0
}
`,
			want: "before\nzexi panic: attempt to cast a float out of range\n",
		},
		{
			name: "vec_capacity_overflow",
			src: `fn main() -> i32 {
    let mut v: Vec<i64> = Vec::new();
    let huge: usize = 18446744073709551615;
    println("before");
    v.reserve(huge);
    0
}
`,
			want: "before\nzexi panic: capacity overflow\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ee := buildAndRun(t, tc.name, tc.src, testOptions())
			if ee == nil {
				t.Fatalf("%s should have panicked, got output %q", tc.name, got)
			}
			if code := ee.ExitCode(); code != 101 {
				t.Fatalf("%s exit code = %d, want 101", tc.name, code)
			}
			if got != tc.want {
				t.Fatalf("%s output mismatch\n got: %q\nwant: %q", tc.name, got, tc.want)
			}
		})
	}
}

// TestOverflowChecksFollowsOptLevel checks the documented contract: debug
// builds panic on integer overflow, release builds wrap.
func TestOverflowChecksFollowsOptLevel(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() -> i32 {
    let big: i64 = 9223372036854775807;
    println(big + 1);
    0
}
`
	// Release wraps.
	wantOutput(t, "overflow_release", src, "-9223372036854775808\n")

	// Debug panics, and keeps the exit status a caller can test for.
	got, ee := buildAndRun(t, "overflow_debug", src, driver.Options{OptLevel: "0"})
	if ee == nil {
		t.Fatalf("debug build should have panicked on overflow, got %q", got)
	}
	if code := ee.ExitCode(); code != 101 {
		t.Fatalf("debug overflow exit code = %d, want 101", code)
	}
	if want := "zexi panic: attempt to add with overflow\n"; got != want {
		t.Fatalf("debug overflow output mismatch\n got: %q\nwant: %q", got, want)
	}
}

// TestCheckedArithmeticStaysCorrect checks that inserting the checks did not
// change the value of any arithmetic, including the cases the checks rewrite
// (a divisor of -1, and compound assignment through a subscript).
func TestCheckedArithmeticStaysCorrect(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() -> i32 {
    println(7 / 2, -7 / 2, 7 / -2, -7 / -2);
    println(7 % 3, -7 % 3, 7 % -3, -7 % -3);
    let mut xs: [i64; 3] = [1, 2, 3];
    let mut i: i64 = 0;
    while i < 3 {
        xs[i] += 10;
        xs[i] *= 2;
        xs[i] -= 1;
        i += 1;
    }
    xs[0] /= 2;
    xs[1] %= 5;
    println(xs[0], xs[1], xs[2]);
    let m: i8 = -128;
    println(m / 2, m % 7);
    0
}
`
	want := "3 -3 -3 3\n" +
		"1 -1 1 -1\n" +
		"10 3 25\n" +
		"-64 -2\n"
	// Both profiles must agree: the checks report faults, they never change a
	// value that does not overflow.
	for _, level := range []string{"", "0"} {
		label := "release"
		if level == "0" {
			label = "debug"
		}
		got, ee := buildAndRun(t, "arith_"+label, src, driver.Options{OptLevel: level})
		if ee != nil {
			t.Fatalf("%s exited with %v\noutput: %q", label, ee, got)
		}
		if got != want {
			t.Fatalf("%s output mismatch\n got: %q\nwant: %q", label, got, want)
		}
	}
}

// TestBorrowedVecReceivers checks that a `&Vec<T>`/`&mut Vec<T>` receiver is
// dereferenced before lowering. Such a parameter is `Vec<T> *` in C; before the
// fix, `v.len()` emitted `(v).len`, mutation passed `&v` (a `Vec<T> **`), and
// indexing, `len`, and `for` rejected the borrow outright.
func TestBorrowedVecReceivers(t *testing.T) {
	t.Parallel()
	wantOutput(t, "vec_borrow", `fn grow(v: &mut Vec<i64>) {
    v.push(10);
    v.push(20);
    v[0] = 7;
    println(v.len(), v.capacity() >= 2, v.is_empty());
    println(v[0], len(v));
    for x in v { println(x); }
}

fn peek(v: &Vec<i64>) -> i64 {
    return v[0] + (v.len() as i64);
}

fn main() -> i32 {
    let mut v: Vec<i64> = Vec::new();
    grow(&mut v);
    println(v[0], v[1], peek(&v));
    0
}
`, "2 true false\n7 2\n7\n20\n7 20 9\n")
}

// TestIntegerLiteralInference checks that a binding defaulted from a bare
// integer literal adopts a concrete integer type when a later use demands one.
// The four shapes that used to fail are call arguments, struct-literal fields,
// a comparison against Vec::len()'s usize, and a for-range bound.
func TestIntegerLiteralInference(t *testing.T) {
	t.Parallel()
	wantOutput(t, "int_lit_infer", `fn next(i: i64) -> i64 { return i + 1; }
struct C { n: i64 }

fn main() -> i32 {
    let a = 0;
    println(next(a));

    let k = 7;
    let c = C { n: k };
    println(c.n);

    let mut v: Vec<i64> = Vec::new();
    v.push(5);
    let i = 0;
    println(i < v.len());

    let n: i64 = 3;
    for j in 0..n { println(j); }

    let alias = 4;
    let copy = alias;
    println(next(copy), next(alias));
    0
}
`, "1\n7\ntrue\n0\n1\n2\n5 5\n")
}

// TestStringBuilderGrowth covers the String append path now that the buffer
// carries a capacity and grows geometrically instead of reallocating to the
// exact size on every byte. The interesting cases are the ones where growth
// could go wrong: appending a slice of the string's own buffer (the source may
// be invalidated by the realloc), refilling after clear, and starting from a
// preallocated capacity.
func TestStringBuilderGrowth(t *testing.T) {
	t.Parallel()
	wantOutput(t, "strbuild", `fn main() -> i32 {
    let mut b = String::new();
    let mut i = 0;
    while i < 300 { b.push_byte(97); i = i + 1; }
    println(b.len());

    let mut c = String::new();
    c.push_str("abc");
    c.push_str(c.as_str());
    println(c);

    let mut d = String::with_capacity(64);
    let mut j = 0;
    while j < 10 { d.push_str("xy"); j = j + 1; }
    println(d, d.len());
    d.clear();
    println(d.len());
    d.push_str("refilled");
    println(d);

    let mut e = String::new();
    e.push('é');
    e.push_byte(33);
    println(e, e.len());
    0
}
`, "300\nabcabc\nxyxyxyxyxyxyxyxyxyxy 20\n0\nrefilled\né! 3\n")
}

// TestF32LiteralRounding checks that integer literals typed as f32 are emitted
// as float constants. Without the suffix, C evaluates the operation in double
// and the final cast can change the result.
func TestF32LiteralRounding(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	// -16777216f32 + 16777217f32 is 0f32 because 16777217 is not representable
	// in f32 and rounds to 16777216. If the literal is emitted as an unsuffixed
	// double, C computes the addition in double and the final cast gives 1.
	wantOutput(t, "f32_literal_rounding", `fn main() -> i32 {
    let x: f32 = -16777216;
    println(x + 16777217);
    0
}
`, "0\n")
}

// C promotes narrow integer operands to int and unsuffixed literals to double.
// Expression results must still have Zexi's declared width, even when consumed
// directly instead of first being assigned to a narrow local.
func TestNarrowExpressionWidthInReleaseAndDebug(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	cases := []struct {
		name, src, release, debug string
	}{
		{
			"addition",
			`fn main() -> i32 { let n: i8 = 127; println(n + 1); 0 }`,
			"-128\n", "zexi panic: attempt to add with overflow\n",
		},
		{
			"negation",
			`fn main() -> i32 { let n: i8 = -128; println(-n); 0 }`,
			"-128\n", "zexi panic: attempt to negate with overflow\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ee := buildAndRun(t, tc.name+"_release", tc.src, driver.Options{OptLevel: "2"})
			if ee != nil || got != tc.release {
				t.Errorf("release: output %q, exit %v; want %q and success", got, ee, tc.release)
			}
			got, ee = buildAndRun(t, tc.name+"_debug", tc.src, driver.Options{OptLevel: "0"})
			if ee == nil || ee.ExitCode() != 101 || got != tc.debug {
				t.Errorf("debug: output %q, exit %v; want %q and exit 101", got, ee, tc.debug)
			}
		})
	}
}

// testOptions is the default for end-to-end tests. -O1 keeps release semantics
// (debug overflow checks are enabled only at -O0) while compiling noticeably
// faster than the production default -O2; tests that care about optimization
// level or overflow behavior pass an explicit Options.
func testOptions() driver.Options { return driver.Options{OptLevel: "1"} }

// TestInterpolateBorrowedValue is a regression test for a silent wrong answer:
// `interpStrValue` had no case for a `Ref`, so `f"{w}"` with `w: &String`
// pushed nothing and printed an empty field, while `println(w)` printed the
// value correctly. Every scalar form behind a borrow has to interpolate.
func TestInterpolateBorrowedValue(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `struct P { name: String, age: i64 }

fn show(r: &i64, s: &String, p: &P) {
    println(f"i64={r} str={s}");
    println(f"field={p.age} name={p.name}");
}

fn main() {
    let n: i64 = 42;
    let mut s = String::from("zexi");
    let p = P { name: String::from("Ada"), age: 36 };
    show(&n, &s, &p);
    let m = &mut s;
    m.push('!');
    println(f"after={s}");
    let b = true;
    let f = 1.5;
    let c = 'Q';
    println(f"bool={&b} f={&f} char={&c}");
    let mut words: Vec<String> = Vec::new();
    words.push(String::from("alpha"));
    for w in &words {
        println(f"word={w}");
    }
}
`
	want := "i64=42 str=zexi\n" +
		"field=36 name=Ada\n" +
		"after=zexi!\n" +
		"bool=true f=1.5 char=Q\n" +
		"word=alpha\n"
	wantOutput(t, "interp_borrow", src, want)
}

// TestVecBorrowsAsSlice pins the `&Vec<T>` -> `&[T]` coercion. A `Vec` is a
// `(ptr, len, cap)` header, so borrowing one is the same view a slice is; before
// this, no slice-taking function could be handed a `Vec` at all, which made
// `sort::i64`, `sort::by_i64`, and `text::join` unreachable from the container
// the standard library builds everything else out of.
func TestVecBorrowsAsSlice(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use sort;

fn total(xs: &[i64]) -> i64 {
    let mut t: i64 = 0;
    for x in xs { t += x; }
    t
}

fn bump_all(xs: &mut [i64]) {
    let mut i: usize = 0;
    while i < xs.len() {
        xs[i] += 100;
        i += 1;
    }
}

fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(3); v.push(1); v.push(4); v.push(1); v.push(5);
    println(total(&v));
    // The mutable borrow reaches the Vec's own storage.
    bump_all(&mut v);
    println(v[0], v[4]);
    // A slice-taking stdlib function now accepts the Vec directly.
    sort::i64(&mut v);
    println(v[0], v[1], v[4]);
    sort::by_i64(&mut v, |a, b| a > b);
    println(v[0], v[4]);
}
`
	want := "14\n103 105\n101 101 105\n105 101\n"
	wantOutput(t, "vec_as_slice", src, want)
}

// TestSortComparatorIsATotalOrder is a regression test for a comparator that
// broke qsort's contract: with a caller-provided `less`, the old comparator
// returned only -1/+1, so no pair could ever compare equal and the result
// depended on libc internals. The predicate is now asked both ways.
func TestSortComparatorIsATotalOrder(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use sort;

fn main() {
    let mut v: Vec<i64> = Vec::new();
    let mut i: i64 = 0;
    // Deliberately full of duplicates: duplicates are exactly the case a
    // comparator that never reports equality gets wrong.
    while i < 4000 {
        v.push(i % 7);
        i += 1;
    }
    sort::by_i64(&mut v, |a, b| a < b);
    let mut ok = true;
    let mut k: usize = 1;
    while k < v.len() {
        if v[k - 1] > v[k] { ok = false; }
        k += 1;
    }
    println(ok, v[0], v[3999]);
}
`
	wantOutput(t, "sort_total_order", src, "true 0 6\n")
}

// TestVecSafeAccessors pins `Vec::get`/`first`/`last`. Before these existed the
// only way to read an element was `v[i]`, which panics out of bounds: there was
// no way to ask "is there a last element?" without checking `len` first, and a
// lookup had to move the element out with `pop`.
func TestVecSafeAccessors(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(10); v.push(20); v.push(30);
    println(v.get(0).unwrap(), v.get(2).unwrap());
    println(v.get(3).is_none());
    println(v.first().unwrap(), v.last().unwrap());
    // The payload is a borrow, so only reads go through it.
    if let Some(x) = v.last() { println(*x + 1); }
    let mut s: Vec<String> = Vec::new();
    s.push(String::from("alpha"));
    println(s.first().unwrap());
    let e: Vec<i64> = Vec::new();
    println(e.first().is_none(), e.last().is_none(), e.get(0).is_none());
}
`
	want := "10 30\ntrue\n10 30\n31\nalpha\ntrue true true\n"
	wantOutput(t, "vec_safe_accessors", src, want)
}

// TestVecSearchAndReverse pins `reverse`, `index_of` and `contains`, including
// that elements compare by value rather than by pointer: the String elements
// are equal by content and the struct holds a String field.
func TestVecSearchAndReverse(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `struct Inner { tag: String, n: i64 }
struct Outer { name: String, inner: Inner }

fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(3); v.push(1); v.push(2);
    println(v.index_of(1), v.index_of(9), v.contains(2), v.contains(7));
    v.reverse();
    println(v[0], v[1], v[2]);

    let mut s: Vec<String> = Vec::new();
    s.push(String::from("a"));
    s.push(String::from("b"));
    println(s.index_of(String::from("b")), s.contains(String::from("z")));
    s.reverse();
    println(s[0], s[1]);

    let probe = Outer { name: String::from("y"), inner: Inner { tag: String::from("u"), n: 8 } };
    let mut o: Vec<Outer> = Vec::new();
    o.push(Outer { name: String::from("x"), inner: Inner { tag: String::from("t"), n: 7 } });
    o.push(Outer { name: String::from("y"), inner: Inner { tag: String::from("u"), n: 8 } });
    println(o.index_of(probe), o.contains(probe));

    // A Vec<String> search takes a borrowed str needle, so no key is
    // allocated to ask the question. The elements are ["b", "a"] here.
    println(s.contains("b"), s.index_of("a"), s.contains("zz"));

    let mut e: Vec<i64> = Vec::new();
    e.reverse();
    println(e.len(), e.index_of(1), e.contains(1));
}
`
	want := "1 -1 true false\n2 1 3\n1 false\nb a\n1 true\ntrue 1 false\n0 -1 false\n"
	wantOutput(t, "vec_search", src, want)
}

// TestVecSearchRejectsOwningPayload pins that an element type with no value
// comparison is a diagnostic, not a pointer comparison that answers -1.
func TestVecSearchRejectsOwningPayload(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "own.zx")
	src := `enum Op { Num(i64), Add }
fn main() {
    let mut v: Vec<Op> = Vec::new();
    v.push(Op::Add);
    println(v.contains(Op::Num(3)));
}
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	em := diag.NewEmitter()
	if _, ok := driver.Build(path, filepath.Join(dir, "own"), testOptions(), em); ok {
		t.Fatal("build succeeded for a non-comparable element type")
	}
	var sb strings.Builder
	em.Render(&sb, em.FirstFileID())
	if got := sb.String(); !strings.Contains(got, "E0277") || !strings.Contains(got, "contains") {
		t.Fatalf("unexpected diagnostic:\n%s", got)
	}
}

// TestHashMapKeyWithNUL pins that a String key containing an embedded NUL is
// distinct from its prefix. The runtime compares length + memcmp, so `"A\0B"`
// and `"A"` are different keys — a strcmp-based comparison would conflate them.
func TestHashMapKeyWithNUL(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut raw: Vec<u8> = Vec::new();
    raw.push(65); raw.push(0); raw.push(66);
    let k = String::from_bytes(&raw);
    let mut m: HashMap<String, i64> = HashMap::new();
    m.insert(String::from("A"), 1);
    m.insert(k, 2);
    println(m.len());
    println(m.contains_str("A"), m.contains_str("AB"));
}
`
	want := "2\ntrue false\n"
	wantOutput(t, "hashmap_nul_key", src, want)
}

// TestGenericFnClosureArgument pins a closure passed to a generic function
// whose parameter is `fn(T, T) -> bool`. The template's type is not yet
// concrete, so the closure never got a target type and the call was rejected
// with E0282 even though `T` was pinned by the argument before it. Typing the
// closure from the partially-substituted signature fixes it.
func TestGenericFnClosureArgument(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn max_of<T>(a: T, b: T, less: fn(T, T) -> bool) -> T {
    if less(a, b) { return b; }
    return a;
}

fn main() {
    println(max_of(3, 9, |x, y| x < y));
    println(max_of(3, 9, |x, y| x > y));
    println(max_of("apple", "fig", |x, y| x < y));
}
`
	want := "9\n3\nfig\n"
	wantOutput(t, "generic_fn_closure", src, want)
}

// TestStringFromBytes pins `String::from_bytes`. A lexer or decoder builds its
// output in a byte buffer; without this the only way to turn those bytes into an
// owned String was a NUL-terminated C pointer. Embedded NULs must survive (they
// are bytes, not terminators), and a `&Vec<u8>` must unsize to `&[u8]`.
func TestStringFromBytes(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let empty: Vec<u8> = Vec::new();
    println(String::from_bytes(&empty).len());

    let mut raw: Vec<u8> = Vec::new();
    raw.push(65); raw.push(0); raw.push(66);
    let b = String::from_bytes(&raw);
    println(b.len(), b.as_bytes()[1]);

    let s = "hello";
    println(String::from_bytes(s.as_bytes()).as_str());
    println(String::from_bytes(s.as_bytes()[1..4]).as_str());
}
`
	want := "0\n3 0\nhello\nell\n"
	wantOutput(t, "string_from_bytes", src, want)
}

// TestSortStrings pins `sort::str`. The stdlib could sort i64 and f64 but not
// strings, so a program with a list of names had to hand-roll a comparison sort.
// Byte order is also pinned: same order String equality uses, so equal strings
// end up adjacent and a prefix sorts before its extensions.
func TestSortStrings(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use sort;
fn main() {
    let input = ["banana", "apple", "app", "apples", "Zebra", "apple"];
    let mut v: Vec<String> = Vec::new();
    for w in &input {
        v.push(String::from(*w));
    }
    sort::str(&mut v);
    let mut i = 0;
    while i < v.len() {
        print(v[i].as_str());
        print(" ");
        i += 1;
    }
    println();
    // Degenerate inputs must be no-ops rather than faults.
    let mut one: Vec<String> = Vec::new();
    one.push(String::from("x"));
    sort::str(&mut one);
    let mut empty: Vec<String> = Vec::new();
    sort::str(&mut empty);
    println(one.len(), empty.len());
}
`
	want := "Zebra app apple apple apples banana \n1 0\n"
	wantOutput(t, "sort_strings", src, want)
}

// TestHashMapBorrowedKeyComputed pins `get_str`/`contains_str` with a *computed*
// String. The runtime wants a borrowed `const char *`, and the argument used to
// be passed as a `zx_String` value, so the C step failed to compile with
// "incompatible type for argument 2". The temporary must also be dropped.
func TestHashMapBorrowedKeyComputed(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut m: HashMap<String, i64> = HashMap::new();
    m.insert("n" + 7, 70);
    let hit = m.get_str("n" + 7);
    println(hit.is_some(), *hit.unwrap());
    println(m.get_str("n" + 8).is_none());
    println(m.contains_str("n" + 7), m.contains_str("n" + 8));
    let k = "n" + 7;
    println(m.contains_str(k.as_str()));
    println(m.contains_str(k));
    println(m.remove("n" + 7).is_some(), m.len());
}
`
	want := "true 70\ntrue\ntrue false\ntrue\ntrue\ntrue 0\n"
	wantOutput(t, "hashmap_computed_key", src, want)
}

// TestDivergingIfBranchValue pins `if c { v } else { return }` used as a value.
// The diverging branch yields no value, so codegen must not assign its statement
// expression to the result temp: that emitted `void value not ignored` and the
// C step failed, and the sema side had reported the inner `if` against the wrong
// type first.
func TestDivergingIfBranchValue(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn classify(x: i64) -> i64 {
    let k: i64 = if x == 1 { 10 } else if x == 2 { return 99 } else { 30 };
    return k;
}

fn pick(flag: bool) -> String {
    let s: String = if flag { String::from("yes") } else { return String::from("early") };
    return s;
}

fn main() {
    println(classify(1), classify(2), classify(3));
    println(pick(true), pick(false));
}
`
	want := "10 99 30\nyes early\n"
	wantOutput(t, "diverging_if_value", src, want)
}

// TestVecSwapAndElementMoves pins two things that go together: `Vec::swap`
// exchanges elements without moving them, and moving one *element* out of a Vec
// leaves the others readable. Before, `let a = v[0]; let b = v[1];` was a
// spurious E0382 because the whole container was marked moved.
func TestVecSwapAndElementMoves(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut s: Vec<String> = Vec::new();
    s.push(String::from("a")); s.push(String::from("b")); s.push(String::from("c"));
    // Moving distinct elements out must be allowed.
    let first = s[0];
    let second = s[1];
    println(first, second);
    // swap moves nothing: it must work for move-only elements too.
    let mut t: Vec<String> = Vec::new();
    t.push(String::from("x")); t.push(String::from("y")); t.push(String::from("z"));
    t.swap(0, 2);
    t.swap(1, 1);
    println(t[0], t[1], t[2]);
    let mut n: Vec<i64> = Vec::new();
    n.push(1); n.push(2);
    n.swap(0, 1);
    println(n[0], n[1]);
}
`
	want := "a b\nz y x\n2 1\n"
	wantOutput(t, "vec_swap_element_moves", src, want)
}

// TestHashMapSnapshot pins `keys_vec`/`values_vec`. A `HashMap` has no
// iterator, so before this a program could insert and look up but never visit
// what it had stored.
func TestHashMapSnapshot(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut m: HashMap<String, i64> = HashMap::new();
    m.insert(String::from("pear"), 3);
    m.insert(String::from("apple"), 1);
    m.insert(String::from("fig"), 2);
    let keys = m.keys_vec();
    let vals = m.values_vec();
    println(keys.len(), vals.len());
    // Summing makes the output independent of the table's slot order.
    let mut total: i64 = 0;
    for v in &vals { total += *v; }
    println(total);
    // Every stored key is reachable, exactly once.
    let mut found = 0;
    for k in &keys {
        if m.contains_str(k.as_str()) { found += 1; }
    }
    println(found);
}
`
	want := "3 3\n6\n3\n"
	wantOutput(t, "map_snapshot", src, want)
}

// TestCSVReport exercises the pieces a data-wrangling script reaches for, in
// one program: parsed numbers with real error paths, `HashMap` grouping and
// snapshotting, checked `Vec` access, slice borrowing, and padded formatting.
// It is the shape of program that found the interpolation bug, so it stays as
// an end-to-end check rather than a unit test of each part.
func TestCSVReport(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use text;
use strconv;
use fmt;

struct Sale { region: String, units: i64, revenue: f64 }

fn parse_line(line: str) -> Result<Sale, String> {
    let cells = text::split(line, ",");
    if cells.len() != 3 {
        return Err(String::from("expected 3 columns"));
    }
    let units = match strconv::parse_i64(cells[1].as_str()) {
        Some(n) => n,
        None => return Err(String::from("bad units")),
    };
    let revenue = match strconv::parse_f64(cells[2].as_str()) {
        Some(x) => x,
        None => return Err(String::from("bad revenue")),
    };
    return Ok(Sale { region: cells[0].clone(), units: units, revenue: revenue });
}

fn main() -> i32 {
    let raw = "region,units,revenue\nnorth,10,120.5\nsouth,4,44.25\nnorth,5,60.0\nbroken,x,1\n";
    let mut sales: Vec<Sale> = Vec::new();
    let mut bad: i64 = 0;
    let lines = text::lines(raw);
    let mut n: i64 = 0;
    for line in &lines {
        n += 1;
        if n == 1 || text::is_blank(line.as_str()) { continue; }
        match parse_line(line.as_str()) {
            Ok(s) => sales.push(s),
            Err(_) => bad += 1,
        }
    }
    let mut units_by: HashMap<String, i64> = HashMap::new();
    for s in &sales {
        let k = s.region.clone();
        let prev = match units_by.get_str(k.as_str()) { Some(v) => *v, None => 0 };
        units_by.insert(k, prev + s.units);
    }
    let keys = units_by.keys_vec();
    let mut total: i64 = 0;
    for k in &keys { total += *units_by.get_str(k.as_str()).unwrap(); }
    println(fmt::pad_right("done", 8, '.'), sales.len(), bad, total);
    0
}
`
	wantOutput(t, "csv_report", src, "done.... 3 1 19\n")
}

// TestVecFoldOwning pins `Vec::fold` with owning elements. The closure's
// element parameter borrows the live slot (nothing is copied out of the Vec),
// while the accumulator is moved into the closure and back out each iteration
// so the value it replaces is dropped. Two folds with the same parameter name
// also catch closure-local moves leaking into the enclosing move state.
func TestVecFoldOwning(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    v.push(String::from("bc"));
    v.push(String::from("def"));

    // Reuse the accumulator in place; the elements stay in the vector.
    let joined = v.fold(String::from(""), |acc: String, x: &String| {
        acc.push_str(x.as_str());
        acc
    });
    println(joined);
    println(v[0], v[1], v[2]);

    // Replace the accumulator with a fresh value, then return the old one on
    // the next iteration: both paths must drop exactly what they replace.
    let longest = v.fold(String::from(""), |acc: String, x: &String| {
        if x.len() > acc.len() { x.clone() } else { acc }
    });
    println(longest);

    let e: Vec<String> = Vec::new();
    let empty = e.fold(String::from("z"), |acc: String, x: &String| acc);
    println(empty);

    let mut nums: Vec<i64> = Vec::new();
    nums.push(3); nums.push(9);
    println(nums.fold(0, |acc, x| acc + x));
}
`
	want := "abcdef\na bc def\ndef\nz\n12\n"
	wantOutput(t, "vec_fold_owning", src, want)
}

// TestBindUnitPayload is a regression test: binding the `()` payload of a
// Result (in a `match` arm or `if let`) declared a `void` C variable, which cc
// rejected.
func TestBindUnitPayload(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn f(x: i32) -> Result<(), i32> {
    if x > 0 { return Err(x); }
    Ok(())
}

fn main() -> i32 {
    match f(0) {
        Ok(u) => println("ok"),
        Err(e) => println("err", e),
    }
    let v = f(0);
    if let Ok(w) = v {
        println("again");
    }
    match f(3) {
        Ok(u) => println("ok"),
        Err(e) => println("err", e),
    }
    0
}
`
	wantOutput(t, "bind_unit_payload", src, "ok\nagain\nerr 3\n")
}

// TestEmptyStringMethods: a String with no buffer yet (String::new(), or a
// clone of an empty one, which does not allocate) must answer like any other
// empty string. find(""), contains(""), starts_with("") and ends_with("") used
// to fail for String::new().
func TestEmptyStringMethods(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn show(s: &String) {
    println(s.len(), s.find(""), s.find("a"), s.contains(""), s.starts_with(""), s.ends_with(""), s.starts_with("a"));
}

fn main() -> i32 {
    let a = String::new();
    let b = String::from("");
    let c = b.clone();
    show(&a);
    show(&b);
    show(&c);
    let mut m: HashMap<String, i64> = HashMap::new();
    m.insert(c.clone(), 1);
    println(m.contains_str(""), m.len(), c.trim().len(), c.substr(0, 1).len());
    let mut d = c.clone();
    d.push_byte(120);
    println(d, d.find("x"), c == a);
    0
}
`
	line := "0 0 -1 true true true false\n"
	wantOutput(t, "empty_string_methods", src, line+line+line+"true 1 0 0\nx 0 true\n")
}

// TestJSONStringifyEdgeValues: non-finite numbers have no JSON spelling and
// must print as null (they printed as `inf`/`nan`), and a string containing
// U+0000 must keep the bytes after it instead of being cut off there.
func TestJSONStringifyEdgeValues(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use json;

fn show(x: f64) {
    let v = json::of_num(x);
    println(json::stringify(&v));
}

fn main() -> i32 {
    let inf = 1.0e308 * 10.0;
    show(inf);
    show(0.0 - inf);
    show(inf - inf);
    show(100.0);
    show(0.1);
    match json::parse("{\"k\\u0000y\": \"a\\u0000b\"}") {
        Ok(v) => println(json::stringify(&v)),
        Err(e) => println(e),
    }
    0
}
`
	wantOutput(t, "json_edge_values", src,
		"null\nnull\nnull\n1e+02\n0.1\n{\"k\\u0000y\":\"a\\u0000b\"}\n")
}

// TestStringsLongResults: strings results are owned Strings of any length; they
// were silently cut to 8191 bytes by a fixed C scratch buffer.
func TestStringsLongResults(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use strings;

fn main() -> i32 {
    let mut s = String::new();
    for i in 0..5000 {
        s.push_str("ab,");
    }
    println(strings::to_upper(s.as_str()).len(), strings::to_lower(s.as_str()).len(),
        strings::trim(s.as_str()).len(), strings::replace(s.as_str(), ",", ", ").len());
    let parts = strings::split(s.as_str(), ",");
    println(parts.len(), strings::join(&parts, "::").len());
    0
}
`
	wantOutput(t, "strings_long_results", src, "15000 15000 15000 20000\n5001 20000\n")
}

// TestPathAndURLLongInputs: path::clean overflowed a stack buffer on a path
// over 8 KiB, and url::parse read past the end of its input when a `?` came
// after the `#`. Results are no longer capped, and "://" inside a path or
// query is no longer taken for the end of a scheme.
func TestPathAndURLLongInputs(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use path;
use url;

fn show(s: str) {
    let u = url::parse(s);
    println(u.scheme.len(), "[" + u.scheme.as_str() + "|" + u.host.as_str() + "|" + u.path.as_str() + "|" + u.query.as_str() + "|" + u.fragment.as_str() + "]", u.port);
}

fn main() -> i32 {
    let mut long = String::from("/");
    for i in 0..8190 {
        long.push_str("a");
    }
    long.push_str("/");
    for i in 0..810 {
        long.push_str("a");
    }
    println(path::clean(long.as_str()).len(), path::base(long.as_str()).len(), path::dir(long.as_str()).len());
    println(path::join(long.as_str(), "b").len(), url::encode(long.as_str()).len());
    let mut q = String::from("h/p?k=");
    q.push_str(long.as_str());
    println(url::parse(q.as_str()).query.len(), url::query_get(url::parse(q.as_str()).query.as_str(), "k").len());
    show("http://h/p#frag?x");
    show("http://h:80#?");
    show("/login?next=http://x:1/y");
    0
}
`
	wantOutput(t, "path_url_long_inputs", src,
		"9002 810 8191\n9004 9006\n9004 9002\n"+
			"4 [http|h|/p||frag?x] -1\n"+
			"4 [http|h|||?] 80\n"+
			"0 [||/login|next=http://x:1/y|] -1\n")
}

// TestNestedSortAndWalkCallbacks: sort::by_i64 and path::walk kept their
// callback in a C global, so a sort or walk started from inside a callback
// cleared it and the outer call crashed.
func TestNestedSortAndWalkCallbacks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := `use path;
use sort;

fn count(p: str, is_dir: i32) -> i32 {
    println("inner", path::base(p));
    0
}

fn visit(p: str, is_dir: i32) -> i32 {
    println("outer", path::base(p));
    if path::base(p) == String::from("a") {
        path::walk(p, count);
    }
    0
}

fn main() -> i32 {
    let mut v: [i64; 5] = [23, 11, 42, 30, 4];
    sort::by_i64(&mut v[0..5], |a, b| {
        let mut w: [i64; 3] = [1, 3, 2];
        sort::by_i64(&mut w[0..3], |x, y| x > y);
        a % (w[0] + 7) < b % (w[0] + 7)
    });
    println(v[0], v[1], v[2], v[3], v[4]);
    println(path::walk("` + filepath.Join(dir, "a") + `", visit));
    0
}
`
	wantOutput(t, "nested_callbacks", src, "30 11 42 23 4\nouter a\ninner a\ninner b\nouter b\n0\n")
}

// TestCodecLongInputs checks codec against zlib and Python's base64 on inputs
// long enough to cross Adler-32's block boundary, including the all-0xFF input
// that grows its sums fastest.
func TestCodecLongInputs(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use codec;

fn main() -> i32 {
    let mut a = String::new();
    let mut b = String::new();
    for i in 0..100000 {
        a.push_byte(((i * 7 + 3) % 256) as u8);
        b.push_byte(255);
    }
    println(codec::crc32_bytes(a.as_bytes()), codec::adler32_bytes(a.as_bytes()));
    println(codec::crc32_bytes(b.as_bytes()), codec::adler32_bytes(b.as_bytes()));
    println(codec::crc32(""), codec::adler32(""));
    let e = codec::base64_encode_bytes(a.as_bytes());
    let h = codec::hex_encode_bytes(a.as_bytes());
    println(e.len(), codec::crc32_bytes(e.as_bytes()), codec::crc32_bytes(h.as_bytes()));
    let d = codec::base64_decode(e.as_str());
    let u = codec::hex_decode(h.as_str());
    println(d == a, u == a, codec::hex_decode(" 4A\t4b\r\n") == String::from("JK"));
    0
}
`
	wantOutput(t, "codec_long_inputs", src,
		"4147169960 771462159\n1757859524 345649196\n0 1\n133336 4097312280 2620621347\ntrue true true\n")
}

// TestExactLogarithms: log2 is exact for powers of two and log10 for powers of
// ten, so floor(log10(1000.0)) is 3 rather than 2.
func TestExactLogarithms(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use math;

fn main() -> i32 {
    let mut bad: i32 = 0;
    let mut p = 1.0;
    for k in 0..23 {
        if math::log10(p) != k as f64 { bad += 1; }
        p *= 10.0;
    }
    let mut q = 1.0;
    for k in 0..1023 {
        if math::log2(q) != k as f64 { bad += 1; }
        q *= 2.0;
    }
    println(bad, math::log10(0.001) == -3.0, math::log10(1e-15) == -15.0, math::log2(0.125) == -3.0);
    0
}
`
	wantOutput(t, "exact_logarithms", src, "0 true true true\n")
}

// TestTextSearchBlocks checks text searching around the 16-byte block boundary
// used by its vectorised search, on needles that overlap and repeat.
func TestTextSearchBlocks(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use text;

fn naive(s: str, sub: str, from: usize) -> i64 {
    let h = s.as_bytes();
    let n = sub.as_bytes();
    let mut i = from;
    while i + n.len() <= h.len() {
        if text::match_at(h, n, i) {
            return i as i64;
        }
        i += 1;
    }
    return -1;
}

fn main() -> i32 {
    let mut s = String::new();
    for i in 0..80 {
        s.push_byte(if i % 7 == 3 || i % 11 == 5 { 98 } else { 97 }); // 'b' or 'a'
    }
    let subs = ["a", "b", "ab", "ba", "aab", "abaaab", "aaaaaaaaaaaaaaaaaaaab", "bbbb", ""];
    let mut bad: i32 = 0;
    for k in 0..len(subs) {
        let mut from: usize = 0;
        while from <= s.len() {
            let h = s.as_str().as_bytes();
            if text::find_bytes(h, subs[k].as_bytes(), from) != naive(s.as_str(), subs[k], from) {
                bad += 1;
            }
            from += 1;
        }
        print(text::count_occurrences(s.as_str(), subs[k]), "");
    }
    println("", bad);
    println(text::to_upper("abc-XYZ{|}~@_"), text::to_lower("ABC-xyz{|}~@["));
    0
}
`
	wantOutput(t, "text_search_blocks", src, "63 17 15 15 13 2 0 0 0  0\nABC-XYZ{|}~@_ abc-xyz{|}~@[\n")
}

// TestHashMapGetMut pins in-place updates through `get_mut`/`get_mut_str`.
// Updating a value through lookup used to take a clone + reinsert (two probes),
// and a String key lived in a 24-byte slot instead of the compact 16-byte
// (ptr, len) storage. Mutating a miss must leave the map untouched.
func TestHashMapGetMut(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `fn main() {
    let mut m: HashMap<String, i64> = HashMap::new();
    m.insert(String::from("a"), 1);
    m.insert(String::from("b"), 2);
    match m.get_mut_str("a") {
        Some(v) => *v += 10,
        None => println("missing"),
    }
    match m.get_mut_str("a") {
        Some(v) => *v *= 2,
        None => println("missing"),
    }
    match m.get_str("a") {
        Some(v) => println(*v),
        None => println("missing"),
    }
    match m.get_mut(String::from("b")) {
        Some(v) => *v = 7,
        None => println("missing"),
    }
    match m.get_str("b") {
        Some(v) => println(*v),
        None => println("missing"),
    }
    println(m.get_mut_str("zz").is_none(), m.get_mut(String::from("zz")).is_none());
    println(m.len());
    m.remove(String::from("a"));
    println(m.contains_str("a"), m.len());

    let mut s: HashMap<String, String> = HashMap::new();
    s.insert(String::from("hello"), String::from("world"));
    match s.get_mut_str("hello") {
        Some(v) => v.push_str("!"),
        None => println("missing"),
    }
    match s.get_str("hello") {
        Some(v) => println(v.as_str()),
        None => println("missing"),
    }
    match s.get_mut_str("hello") {
        Some(v) => *v = String::from("replaced"),
        None => println("missing"),
    }
    match s.get_str("hello") {
        Some(v) => println(v.as_str()),
        None => println("missing"),
    }
    let keys = s.keys_vec();
    let vals = s.values_vec();
    println(keys.len(), keys[0].as_str(), vals[0].as_str());

    let mut raw: Vec<u8> = Vec::new();
    raw.push(65); raw.push(0); raw.push(66);
    let nk = String::from_bytes(&raw);
    let mut nm: HashMap<String, i64> = HashMap::new();
    nm.insert(nk.clone(), 4);
    match nm.get_mut(nk) {
        Some(v) => *v += 1,
        None => println("missing"),
    }
    match nm.get(nk) {
        Some(v) => println(*v),
        None => println("missing"),
    }
}
`
	want := "22\n7\ntrue true\n2\nfalse 1\nworld!\nreplaced\n1 hello replaced\n5\n"
	wantOutput(t, "hashmap_get_mut", src, want)
}

// TestJSONBorrowedAccessors pins the default borrowing API: get/item/value_at
// hand back `&Value`, get_str/text/key_at hand back `str`, absent lookups yield
// the shared null or "", and clone gives an independent owned copy.
func TestJSONBorrowedAccessors(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	src := `use json;

fn main() {
    let raw = "{\"name\":\"zexi\",\"nums\":[10,20],\"n\":null}";
    let mut doc = match json::parse(raw) {
        Ok(v) => v,
        Err(e) => {
            println(e);
            return;
        }
    };
    println(doc.get("name").text(), doc.get_str("name"));
    println(String::from(doc.get_str("name")).len());
    println(doc.get("missing").is_null(), doc.get_str("missing").len(), doc.key_at(99).len());
    let nums = doc.get("nums");
    println(nums.len(), nums.item(0).as_i64(), nums.item(1).as_i64(), nums.item(9).is_null());
    println(doc.get("n").is_null(), doc.value_at(99).is_null());
    let mut i: usize = 0;
    while i < doc.len() {
        println(doc.key_at(i).len(), doc.value_at(i).is_null());
        i += 1;
    }
    let owned = doc.get("name").clone();
    doc.set_str("name", "changed");
    println(owned.text(), doc.get_str("name"));
}
`
	want := "zexi zexi\n4\ntrue 0 0\n2 10 20 true\ntrue true\n4 false\n4 false\n1 true\nzexi changed\n"
	wantOutput(t, "json_borrowed_accessors", src, want)
}
