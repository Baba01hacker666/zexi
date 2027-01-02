package sema_test

import (
	"slices"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/parser"
	"zexi/internal/sema"
	"zexi/internal/types"
)

// check parses and type-checks src, returning whether it is clean and the
// diagnostic codes that were produced.
func check(t *testing.T, src string) (ok bool, codes []string) {
	t.Helper()
	file, pd := parser.Parse(0, 0, []byte(src))
	if file == nil {
		t.Fatalf("parser returned nil for %q", src)
	}
	if len(pd) > 0 {
		t.Fatalf("unexpected parse diagnostics for %q: %v", src, codesOf(pd))
	}
	_, ds := sema.Check(file)
	return len(ds) == 0, codesOf(ds)
}

func codesOf(ds []diag.Diagnostic) []string {
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Code)
	}
	return out
}

func has(codes []string, want string) bool {
	return slices.Contains(codes, want)
}

func TestUseAfterMove(t *testing.T) {
	src := `struct S { x: i64 }
fn main() -> i32 {
    let a = S { x: 1 };
    let b = a;
    println(b.x);
    println(a.x);
    0
}`
	ok, codes := check(t, src)
	if ok {
		t.Fatal("expected a use-after-move error")
	}
	if !has(codes, "E0382") {
		t.Fatalf("expected E0382, got %v", codes)
	}
}

func TestUserFunctionShadowsBuiltin(t *testing.T) {
	// A helper named after a builtin must win: `fn len(buf: &[u8])` is how one
	// measures a C-style buffer, and the builtin would reject its argument.
	ok, codes := check(t, `fn len(buf: &[u8]) -> i64 { return buf[0] as i64; }
fn main() -> i32 {
    let a: [u8; 4] = [1, 2, 3, 0];
    println(len(&a));
    0
}`)
	if !ok {
		t.Fatalf("a user function must shadow a builtin of the same name, got %v", codes)
	}

	// The builtin is still there when nothing shadows it.
	ok, codes = check(t, `fn main() -> i32 {
    let s = "hello";
    println(len(s));
    0
}`)
	if !ok {
		t.Fatalf("the builtin `len` must keep working, got %v", codes)
	}

	// And a shadowing function is checked against its own signature, so a
	// mismatched argument is still caught rather than silently reaching the
	// builtin.
	ok, codes = check(t, `fn len(buf: &[u8]) -> i64 { return 0; }
fn main() -> i32 {
    println(len(1));
    0
}`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 against the user signature, got ok=%v codes=%v", ok, codes)
	}
}

func TestFieldLevelMoves(t *testing.T) {
	// Moving two different fields of one struct is legal: this is the swap
	// pattern, and rejecting it made a whole class of ordinary code unwritable.
	ok, codes := check(t, `struct Pair { first: i64, second: String }
impl Pair {
    fn swap(self) -> Pair2 {
        return Pair2 { first: self.second, second: self.first };
    }
}
struct Pair2 { first: String, second: i64 }
fn main() -> i32 {
    let p = Pair { first: 1, second: String::from("x") };
    let q = p.swap();
    println(q.first, q.second);
    0
}`)
	if !ok {
		t.Fatalf("a struct dismantled field by field must be accepted, got %v", codes)
	}

	// Reading one field after another was moved is fine, and abandoning the
	// binding afterwards is fine too: nothing is used again.
	ok, codes = check(t, `struct P { a: String, b: String }
fn main() -> i32 {
    let p = P { a: String::from("x"), b: String::from("y") };
    let a = p.a;
    let b = p.b;
    println(a, b);
    0
}`)
	if !ok {
		t.Fatalf("moving every field exactly once must be accepted, got %v", codes)
	}

	// But moving the same field twice still has to be caught.
	ok, codes = check(t, `struct P { a: String, b: String }
fn main() -> i32 {
    let p = P { a: String::from("x"), b: String::from("y") };
    let a = p.a;
    let b = p.a;
    println(a, b);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for moving one field twice, got ok=%v codes=%v", ok, codes)
	}

	// So does using the whole value once a field of it is gone: the remaining
	// move would duplicate ownership of that field.
	ok, codes = check(t, `struct P { a: String, b: String }
fn take(p: P) {}
fn main() -> i32 {
    let p = P { a: String::from("x"), b: String::from("y") };
    let a = p.a;
    take(p);
    println(a);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for moving a partially moved value, got ok=%v codes=%v", ok, codes)
	}

	// Writing the field back repairs it: a partial move is not permanent.
	ok, codes = check(t, `struct P { a: String, b: String }
fn main() -> i32 {
    let mut p = P { a: String::from("x"), b: String::from("y") };
    let a = p.a;
    p.a = String::from("z");
    println(a, p.a);
    0
}`)
	if !ok {
		t.Fatalf("reinitializing a moved field must clear the move, got %v", codes)
	}

	// Nested paths are tracked to the same depth: taking `o.inner.s` and then
	// handing away `o.inner` would put `s` in two places.
	ok, codes = check(t, `struct Inner { s: String }
struct Outer { inner: Inner, n: i64 }
fn take(i: Inner) {}
fn main() -> i32 {
    let o = Outer { inner: Inner { s: String::from("deep") }, n: 1 };
    let s = o.inner.s;
    take(o.inner);
    println(s);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for moving a parent of a moved field, got ok=%v codes=%v", ok, codes)
	}

	// Elements are places too: constant indices name distinct slots.
	ok, codes = check(t, `fn main() -> i32 {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    v.push(String::from("b"));
    let x = v[0];
    let y = v[1];
    println(x, y);
    0
}`)
	if !ok {
		t.Fatalf("moving distinct elements must be accepted, got %v", codes)
	}

	// ... but the same index twice, or the container afterwards, is still an
	// error: the element's owner would be duplicated.
	ok, codes = check(t, `fn main() -> i32 {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    let x = v[0];
    let y = v[0];
    println(x, y);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for the same element twice, got ok=%v codes=%v", ok, codes)
	}
	ok, codes = check(t, `fn take(v: Vec<String>) {}
fn main() -> i32 {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    let x = v[0];
    take(v);
    println(x);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for using a container with a moved element, got ok=%v codes=%v", ok, codes)
	}

	// A move in one arm of an `if` still counts after the join.
	ok, codes = check(t, `struct P { a: String, b: String }
fn main() -> i32 {
    let p = P { a: String::from("x"), b: String::from("y") };
    if 1 > 0 { let a = p.a; println(a); }
    println(p.a);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 after a conditional field move, got ok=%v codes=%v", ok, codes)
	}
}

// TestBuiltinMethodMoves checks the ownership the compiler's own methods imply.
// These never resolve to a declaration, so the mover cannot read their
// signatures; before it knew them, `v.push(s); println(s)` typechecked and then
// read a String that codegen had already moved out of.
func TestBuiltinMethodMoves(t *testing.T) {
	// `push` takes the element by value, so the push is a move even though it
	// resolves to no declaration — this is the shape that let
	// `v.push(N { path: child }); walk(child)` through.
	ok, codes := check(t, `struct N { path: String }
fn main() -> i32 {
    let mut v: Vec<N> = Vec::new();
    let child = String::from("x");
    v.push(N { path: child });
    println(child);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for using a value moved by Vec::push, got ok=%v codes=%v", ok, codes)
	}

	// Reading through the container is not a move: `len`, `index_of` and the
	// other lookups borrow, so the container stays usable afterwards.
	ok, codes = check(t, `fn main() -> i32 {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("x"));
    let n = v.len();
    let found = v.index_of("x");
    println(n, found);
    0
}`)
	if !ok {
		t.Fatalf("pushing, then reading through the Vec, must be accepted; got %v", codes)
	}

	// HashMap::insert takes both the key and the value, so using either one
	// afterwards is a use-after-move.
	ok, codes = check(t, `fn main() -> i32 {
    let mut m: HashMap<String, String> = HashMap::new();
    let k = String::from("k");
    let val = String::from("v");
    m.insert(k, val);
    println(m.len());
    println(k);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for using a key moved into HashMap::insert, got ok=%v codes=%v", ok, codes)
	}

	// A lookup borrows the key instead.
	ok, codes = check(t, `fn main() -> i32 {
    let mut m: HashMap<String, String> = HashMap::new();
    let k = String::from("k");
    m.insert(String::from("k"), String::from("v"));
    let hit = m.contains_key(k);
    println(hit);
    0
}`)
	if !ok {
		t.Fatalf("a HashMap lookup must borrow its key, got %v", codes)
	}
}

func TestMoveReinitAndBorrow(t *testing.T) {
	// Reassignment reinitializes; `&self` methods borrow rather than move.
	src := `struct S { x: i64 }
impl S { fn get(&self) -> i64 { return self.x; } }
fn main() -> i32 {
    let mut a = S { x: 1 };
    let b = a;
    a = S { x: 2 };
    println(a.get());
    println(b.get());
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestMoveFromReturningBranch(t *testing.T) {
	// A branch that returns leaves the function, so a value moved there cannot
	// be a use-after-move on the path that continues past the branch.
	src := `fn build(early: bool) -> String {
    let mut out = String::from("x");
    if early {
        out.push_str("!");
        return out;
    }
    out.push_str("?");
    return out;
}
fn main() -> i32 { println(build(true)); println(build(false)); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// The same shape with a move on a path that continues must still fail.
	ok, codes := check(t, `fn f(c: bool) -> i32 {
    let a = String::from("x");
    if c {
        let b = a;
        println(b);
    }
    println(a);
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for a move on a continuing path, got ok=%v codes=%v", ok, codes)
	}
	// An arm that returns does not poison the paths that continue past the
	// match either.
	if ok, codes := check(t, `enum E { A, B }
fn f(e: E) -> String {
    let owned = String::from("x");
    match e {
        E::A => { return owned; }
        E::B => { println(owned); }
    }
    println(owned);
    return String::from("y");
}
fn main() -> i32 { println(f(E::A)); 0 }`); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestLiteralExprAdoptsContextType(t *testing.T) {
	// A tree of integer literals adopts the annotated type instead of
	// defaulting to i32: `let x: i64 = 5 ^ 3` is i64.
	src := `fn main() -> i32 {
    let x: i64 = 5 ^ 3;
    let y: i64 = (1 + 2) * 3;
    let z: i64 = -7 + x + y;
    println(z);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestUnreachableArms(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"after-catchall", `fn main() -> i32 {
    let n = 5;
    match n {
        _ => println("a"),
        5 => println("b"),
    }
    0
}`, "E0001"},
		{"after-full-enum", `enum E { A, B }
fn main() -> i32 {
    let e = E::A;
    match e {
        E::A => println("a"),
        E::B => println("b"),
        _ => println("c"),
    }
    0
}`, "E0001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok {
				t.Fatal("expected an unreachable-pattern error")
			}
			if !has(codes, tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, codes)
			}
		})
	}
}

func TestCopyOptIn(t *testing.T) {
	src := `#[copy]
struct P { x: i64 }
fn main() -> i32 {
    let a = P { x: 1 };
    let b = a;
    println(a.x + b.x);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestNonExhaustiveMatch(t *testing.T) {
	src := `enum E { A, B }
fn f(e: E) -> i32 { match e { E::A => 1 } }
fn main() -> i32 { f(E::A) }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0004") {
		t.Fatalf("expected E0004, got %v", codes)
	}
}

func TestConstantOutOfBounds(t *testing.T) {
	src := `fn main() -> i32 {
    let xs: [i32; 3] = [1, 2, 3];
    println(xs[5]);
    0
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0502") {
		t.Fatalf("expected E0502, got %v", codes)
	}
}

func TestUnknownMethod(t *testing.T) {
	src := `struct S { x: i64 }
fn main() -> i32 { let s = S { x: 1 }; println(s.nope()); 0 }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0599") {
		t.Fatalf("expected E0599, got %v", codes)
	}
}

func TestStringUseAfterMove(t *testing.T) {
	src := `fn main() -> i32 {
    let a = String::from("x");
    let b = a;
    println(b.len());
    println(a.len());
    0
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382, got %v", codes)
	}
}

func TestStringBorrowDoesNotMove(t *testing.T) {
	src := `fn main() -> i32 {
    let mut a = String::from("x");
    a.push_str("y");
    println(a.len());
    println(a.as_str());
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestStringMethodArgType(t *testing.T) {
	src := `fn main() -> i32 {
    let mut s = String::from("x");
    s.push_str(5);
    0
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308, got %v", codes)
	}
}

func TestStringNotCopyable(t *testing.T) {
	src := `#[copy]
struct S { name: String }
fn main() -> i32 {
    let s = S { name: String::from("x") };
    0
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0204") {
		t.Fatalf("expected E0204, got %v", codes)
	}
}

func TestEnumOwningPayloadAccepted(t *testing.T) {
	// Enum variants may carry resource-owning payloads; a `match` moves the
	// payload into the binding (see the codegen move-glue tests).
	src := `enum E { S(String), A }
fn main() -> i32 {
    let e = E::S(String::from("x"));
    match e { E::A => println(0), E::S(s) => println(s.len()) }
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestConstAdaptsToDeclaredIntType(t *testing.T) {
	src := `const N: usize = 4;
fn main() -> i32 {
    let xs: [i32; N] = [0; N];
    println(len(xs));
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestConstMismatchedTypeRejected(t *testing.T) {
	src := `const N: i32 = true;
fn main() -> i32 { 0 }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308, got %v", codes)
	}
}

func TestArrayLitAdoptsExpectedElemType(t *testing.T) {
	src := `fn main() -> i32 {
    let xs: [i64; 3] = [0; 3];
    println(xs[0]);
    let ys: [i64; 2] = [1, 2];
    println(ys[1]);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

// TestNewDiagnostics covers the checks added in the robustness pass.
func TestNewDiagnostics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
	}{
		{"return-value-in-unit-fn",
			"fn f() { return 5; }\nfn main() -> i32 { f(); 0 }", "E0308"},
		{"match-on-string",
			"fn main() -> i32 { let s = String::from(\"x\"); match s { _ => println(1) } 0 }", "E0308"},
		{"duplicate-catch-all",
			"enum E { A, B }\nfn main() -> i32 { match E::A { _ => println(1), _ => println(2) } 0 }", "E0001"},
		{"duplicate-variant-arm",
			"enum E { A, B }\nfn main() -> i32 { match E::A { E::A => println(1), E::A => println(2), _ => println(3) } 0 }", "E0001"},
		{"float-percent",
			"fn main() -> i32 { let x = 5.0 % 2.0; println(x); 0 }", "E0308"},
		{"negative-array-len",
			"fn main() -> i32 { let xs: [i32; -1] = [0; -1]; println(len(xs)); 0 }", "E0080"},
		{"method-without-self",
			"struct F { n: i32 }\nimpl F { fn make() -> i32 { 7 } }\nfn main() -> i32 { let f = F { n: 1 }; println(f.make()); 0 }", "E0599"},
		{"ref-to-temporary",
			"fn main() -> i32 { let r = &String::from(\"x\"); 0 }", "E0716"},
		{"recursive-type",
			"struct S { s: S }\nfn main() -> i32 { 0 }", "E0072"},
		{"array-repeat-non-copy",
			"fn main() -> i32 { let s = String::from(\"hi\"); let xs: [String; 3] = [s; 3]; println(xs[0]); 0 }", "E0204"},
		{"int-literal-out-of-range",
			"fn main() -> i32 { let x: u8 = 300; println(x); 0 }", "E0080"},
		{"nested-enum-pattern",
			"enum I { A, B }\nenum O { W(I), N }\nfn main() -> i32 { let o = O::W(I::B); match o { O::W(I::A) => println(1), O::N => println(2), _ => println(3) } 0 }", "E0900"},
		{"array-literal-moves-twice",
			"fn main() -> i32 { let a = String::from(\"x\"); let xs = [a, a]; println(xs[0]); 0 }", "E0382"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestErgonomicsAccepted covers the additive syntax changes.
func TestErgonomicsAccepted(t *testing.T) {
	cases := []struct{ name, src string }{
		{"for-in-array",
			"fn main() -> i32 { let xs: [i32; 3] = [1, 2, 3]; let mut t = 0; for x in xs { t += x; } println(t); 0 }"},
		{"for-in-array-non-copy-rejected",
			"fn main() -> i32 { let xs = [String::from(\"a\")]; for x in xs { println(x); } 0 }"},
		{"string-concat",
			"fn f(a: str) -> String { return \"hi \" + a + \"!\"; }\nfn main() -> i32 { let s = String::from(\"bob\"); println(f(s)); 0 }"},
		{"string-pluseq",
			"fn main() -> i32 { let mut s = String::from(\"a\"); s += \"b\"; println(s); 0 }"},
		{"string-as-str-arg",
			"fn f(a: str) -> usize { return len(a); }\nfn main() -> i32 { let s = String::from(\"abcd\"); println(f(s)); 0 }"},
		{"string-eq-str",
			"fn main() -> i32 { let s = String::from(\"x\"); if s == \"x\" { println(1); } 0 }"},
		{"len-sugar",
			"fn main() -> i32 { let xs: [i32; 4] = [0; 4]; let s = String::from(\"hi\"); println(xs.len()); println(len(s)); 0 }"},
		{"match-self-ref",
			"enum E { A, B }\nimpl E { fn v(&self) -> i32 { match self { E::A => 1, E::B => 2 } } }\nfn main() -> i32 { let e = E::B; println(e.v()); 0 }"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			rejected := has(codes, "E0507")
			if tc.name == "for-in-array-non-copy-rejected" {
				if ok || !rejected {
					t.Fatalf("expected E0507, got %v", codes)
				}
				return
			}
			if !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
}

// TestImmutableBindings covers the `mut` enforcement pass. `mut` is optional:
// a `let` is mutable when the rest of its block mutates it, so most of these
// programs compile. Mutating through an immutable shared reference is still an
// error, because that reference's type forbids it, not the binding.
func TestImmutableBindings(t *testing.T) {
	rejected := []struct{ name, src string }{
		{"assign-field-in-ref-self",
			"struct C { n: i32 }\nimpl C { fn bad(&self) { self.n += 1; } }\nfn main() -> i32 { let c = C { n: 0 }; c.bad(); 0 }"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, "E0596") {
				t.Fatalf("expected E0596, got %v", codes)
			}
		})
	}

	inferred := []struct{ name, src string }{
		{"assign-to-let",
			"fn main() -> i32 { let x = 1; x = 2; println(x); 0 }"},
		{"compound-assign-to-let",
			"fn main() -> i32 { let x = 1; x += 2; println(x); 0 }"},
		{"field-assign-through-let",
			"struct S { n: i32 }\nfn main() -> i32 { let s = S { n: 1 }; s.n = 2; println(s.n); 0 }"},
		{"index-assign-through-let",
			"fn main() -> i32 { let xs: [i32; 2] = [1, 2]; xs[0] = 9; println(xs[0]); 0 }"},
		{"ref-mut-of-let",
			"fn f(p: &mut i32) { *p = 1; }\nfn main() -> i32 { let x = 0; f(&mut x); println(x); 0 }"},
		{"str-method-on-let",
			"fn main() -> i32 { let s = String::from(\"a\"); s.push_str(\"b\"); println(s); 0 }"},
		{"str-pluseq-on-let",
			"fn main() -> i32 { let s = String::from(\"a\"); s += \"b\"; println(s); 0 }"},
		{"mutation-in-tail",
			"fn main() -> i32 { let x = 1; { x = 5; }; println(x); 0 }"},
		{"deferred-init-let",
			"fn main() -> i32 { let x: i32; x = 4; println(x); 0 }"},
		{"read-only-let-stays-fine",
			"fn main() -> i32 { let x = 1; let y = x + 1; println(y); 0 }"},
	}
	for _, tc := range inferred {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected the binding to be inferred mutable, got %v", codes)
			}
		})
	}

	accepted := []struct{ name, src string }{
		{"assign-to-mut-let",
			"fn main() -> i32 { let mut x = 1; x = 2; x += 3; println(x); 0 }"},
		{"field-assign-through-mut",
			"struct S { n: i32 }\nfn main() -> i32 { let mut s = S { n: 1 }; s.n = 2; println(s.n); 0 }"},
		{"ref-mut-of-mut-let",
			"fn f(p: &mut i32) { *p = 1; }\nfn main() -> i32 { let mut x = 0; f(&mut x); println(x); 0 }"},
		{"assign-through-mut-handle",
			"struct S { n: i32 }\nfn main() -> i32 { let mut s = S { n: 1 }; let r = &mut s; r.n = 5; println(s.n); 0 }"},
		{"mutate-self-in-ref-mut-self",
			"struct C { n: i32 }\nimpl C { fn inc(&mut self) { self.n += 1; } }\nfn main() -> i32 { let mut c = C { n: 0 }; c.inc(); println(c.n); 0 }"},
		{"param-mutation-permissive",
			"fn f(mut n: i32) -> i32 { n += 1; n }\nfn main() -> i32 { println(f(1)); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
}

// TestMatchGuards covers exhaustiveness and typing of `pat if cond` arms.
func TestMatchGuards(t *testing.T) {
	rejected := []struct{ name, src, code string }{
		{"guarded-arm-not-exhaustive",
			"enum E { A, B }\nfn main() -> i32 { match E::A { _ if true => println(1) } 0 }", "E0004"},
		{"guarded-variant-not-exhaustive",
			"enum E { A, B }\nfn main() -> i32 { match E::A { E::A if true => println(1), E::B => println(2) } 0 }", "E0004"},
		{"int-guard-needs-catch-all",
			"fn main() -> i32 { match 1 { x if x > 0 => println(1) } 0 }", "E0004"},
		{"non-bool-guard",
			"fn main() -> i32 { match 1 { x if x => println(1), _ => println(2) } 0 }", "E0308"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}

	accepted := []struct{ name, src string }{
		{"guard-with-fallthrough-and-catch-all",
			"fn main() -> i32 { match 5 { x if x > 10 => println(1), x if x > 3 => println(2), _ => println(3) } 0 }"},
		{"same-variant-twice-when-guarded",
			"enum E { A(i32), B }\nfn main() -> i32 { match E::A(1) { E::A(n) if n > 0 => println(1), E::A(n) => println(n), E::B => println(0) } 0 }"},
		{"guarded-wildcard-then-uncovered",
			"enum E { A, B }\nfn main() -> i32 { match E::A { _ if true => println(1), E::A => println(2), E::B => println(3) } 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
}

// TestLiteralAndArrayBounds covers range checking of (negative) integer
// literals and array lengths.
func TestLiteralAndArrayBounds(t *testing.T) {
	rejected := []struct{ name, src, code string }{
		{"neg-repeat-count",
			"fn main() -> i32 { let a = [0; -1]; println(len(a)); 0 }", "E0080"},
		{"huge-repeat-count",
			"fn main() -> i32 { let a = [0; 99999999999]; println(len(a)); 0 }", "E0080"},
		{"huge-array-type",
			"fn main() -> i32 { let a: [i32; 99999999999] = [0; 3]; println(len(a)); 0 }", "E0080"},
		{"neg-array-type",
			"fn main() -> i32 { let a: [i8; -3] = [0; 3]; println(len(a)); 0 }", "E0080"},
		{"u8-underflow",
			"fn main() -> i32 { let x: u8 = -1; println(x); 0 }", "E0080"},
		{"i8-underflow",
			"fn main() -> i32 { let x: i8 = -129; println(x); 0 }", "E0080"},
		{"i8-overflow",
			"fn main() -> i32 { let x: i8 = 128; println(x); 0 }", "E0080"},
		{"ref-to-temporary-field",
			"struct P { a: i32 }\nfn mk() -> P { return P { a: 1 }; }\nfn main() -> i32 { let r = &mk().a; println(*r); 0 }", "E0716"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}

	accepted := []struct{ name, src string }{
		{"i8-min-literal",
			"fn main() -> i32 { let x: i8 = -128; println(x); 0 }"},
		{"i32-min-literal",
			"fn main() -> i32 { let x: i32 = -2147483648; println(x); 0 }"},
		{"i64-min-literal",
			"fn main() -> i32 { let x: i64 = -9223372036854775808; println(x); 0 }"},
		{"inferred-negative",
			"fn main() -> i32 { let x = -5; println(x); 0 }"},
		{"field-of-temporary",
			"struct P { a: i32 }\nfn mk() -> P { return P { a: 1 }; }\nfn main() -> i32 { println(mk().a); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
}

// TestConstRange covers range checking of folded integer constants.
func TestConstRange(t *testing.T) {
	rejected := []struct{ name, src, code string }{
		{"u8-overflow", "const X: u8 = 300; fn main() -> i32 { println(X); 0 }", "E0080"},
		{"u8-sum-overflow", "const X: u8 = 200 + 100; fn main() -> i32 { println(X); 0 }", "E0080"},
		{"i8-overflow", "const X: i8 = 200; fn main() -> i32 { println(X); 0 }", "E0080"},
		{"u8-negative", "const X: u8 = -1; fn main() -> i32 { println(X); 0 }", "E0080"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}

	accepted := []struct{ name, src string }{
		{"u8-max", "const X: u8 = 255; fn main() -> i32 { println(X); 0 }"},
		{"i8-min", "const X: i8 = -128; fn main() -> i32 { println(X); 0 }"},
		{"i64-min", "const X: i64 = -9223372036854775808; fn main() -> i32 { println(X); 0 }"},
		{"u64-max", "const X: u64 = 18446744073709551615; fn main() -> i32 { println(X); 0 }"},
		{"inferred", "const X = -5000000000; fn main() -> i32 { println(X); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
}

// TestReturnTypePropagation covers bidirectional inference for a function body's
// trailing expression and the branches of a trailing `if`/`match`.
func TestReturnTypePropagation(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"int-literal-tail", "fn f() -> i64 { 5 }\nfn main() -> i32 { println(f()); 0 }"},
		{"u8-literal-tail", "fn f() -> u8 { 200 }\nfn main() -> i32 { println(f() as i32); 0 }"},
		{"if-branches", "fn f(c: bool) -> i64 { if c { 1 } else { 2 } }\nfn main() -> i32 { println(f(true)); 0 }"},
		{"match-arms", "fn f(n: i32) -> i64 { match n { 0 => 10, _ => 20 } }\nfn main() -> i32 { println(f(0)); 0 }"},
		{"annotated-let-if", "fn main() -> i32 { let x: i64 = if true { 1 } else { 2 }; println(x); 0 }"},
		{"annotated-let-match", "fn main() -> i32 { let x: u8 = match 0 { 0 => 1, _ => 2 }; println(x as i32); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"literal-too-big-for-tail", "fn f() -> u8 { 300 }\nfn main() -> i32 { println(f() as i32); 0 }", "E0080"},
		{"bad-branch", "fn f(c: bool) -> i64 { if c { 1 } else { \"s\" } }\nfn main() -> i32 { println(f(true)); 0 }", "E0308"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestEscapeDiagnostics covers malformed escapes in string/char/byte literals.
func TestEscapeDiagnostics(t *testing.T) {
	bad := []string{
		`fn main() -> i32 { println("a\q"); 0 }`,
		`fn main() -> i32 { println("a\xZZ"); 0 }`,
		`fn main() -> i32 { println("a\u{zz}"); 0 }`,
	}
	for _, src := range bad {
		ok, codes := check(t, src)
		if ok || !has(codes, "E0001") {
			t.Fatalf("expected E0001 for %q, got %v", src, codes)
		}
	}
	good := []string{
		`fn main() -> i32 { println("a\tb\nc\\d\"e\x41\u{1F600}"); 0 }`,
		`fn main() -> i32 { println(r"a\qb"); 0 }`,
		`fn main() -> i32 { let b = b'\n'; println(b as i32); 0 }`,
		`fn main() -> i32 { let c = 'é'; println(c); 0 }`,
	}
	for _, src := range good {
		if ok, codes := check(t, src); !ok {
			t.Fatalf("expected clean for %q, got %v", src, codes)
		}
	}
}

// TestAssociatedFunctions covers `Type::name(args)` calls that resolve to an
// `impl` function declared without `self`.
func TestAssociatedFunctions(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"struct-ctor",
			"struct P { x: i32, y: i32 }\nimpl P { fn new(x: i32, y: i32) -> P { P { x, y } } }\nfn main() -> i32 { let p = P::new(1, 2); println(p.x + p.y); 0 }"},
		{"static-calls-static",
			"struct P { x: i32 }\nimpl P { fn zero() -> P { P { x: 0 } } fn one() -> P { let p = P::zero(); P { x: p.x + 1 } } }\nfn main() -> i32 { println(P::one().x); 0 }"},
		{"enum-associated-fn",
			"enum E { A, B }\nimpl E { fn make() -> E { E::A } }\nfn main() -> i32 { match E::make() { E::A => println(1), E::B => println(2) } 0 }"},
		{"string-arg-coercion",
			"struct S { s: String }\nimpl S { fn of(name: str) -> S { S { s: String::from(name) } } }\nfn main() -> i32 { let s = S::of(\"hi\"); println(s.s); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"self-method-via-colons",
			"struct P { x: i32 }\nimpl P { fn get(&self) -> i32 { self.x } }\nfn main() -> i32 { P::get(); 0 }", "E0599"},
		{"wrong-arg-count",
			"struct P { x: i32 }\nimpl P { fn new(x: i32) -> P { P { x } } }\nfn main() -> i32 { println(P::new(1, 2).x); 0 }", "E0061"},
		{"wrong-arg-type",
			"struct P { x: i32 }\nimpl P { fn new(x: i32) -> P { P { x } } }\nfn main() -> i32 { println(P::new(\"s\").x); 0 }", "E0308"},
		{"unknown-type-still-reported",
			"fn main() -> i32 { Nope::f(); 0 }", "E0412"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestInferTypeParamInsideVec pins that a type parameter nested in a builtin
// container is inferred from the argument. `unify` had no case for `Vec<T>` or
// `HashMap<K,V>` (they are VecKind/MapKind carrying Elem, not StructKind), so
// every `fn len_of<T>(v: &Vec<T>)` call reported E0282 even though the argument
// is a `Vec<i64>` that states what T is. Identical code with an explicit
// `len_of::<i64>(&v)` compiled, which is how the hole went unnoticed.
func TestInferTypeParamInsideVec(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"ref-vec-param",
			"fn len_of<T>(v: &Vec<T>) -> i64 { return v.len() as i64; }\nfn main() -> i32 { let mut v: Vec<i64> = Vec::new(); v.push(1); println(len_of(&v)); 0 }"},
		{"vec-param-by-value",
			"fn count<T>(v: Vec<T>) -> i64 { return v.len() as i64; }\nfn main() -> i32 { let mut v: Vec<i64> = Vec::new(); v.push(1); println(count(v)); 0 }"},
		{"vec-of-strings",
			"fn first_len<T>(v: &Vec<T>) -> i64 { return v.len() as i64; }\nfn main() -> i32 { let mut v: Vec<String> = Vec::new(); v.push(String::from(\"a\")); println(first_len(&v)); 0 }"},
		{"vec-of-struct",
			"struct P { x: i64 }\nfn n<T>(v: &Vec<T>) -> i64 { return v.len() as i64; }\nfn main() -> i32 { let mut v: Vec<P> = Vec::new(); v.push(P { x: 1 }); println(n(&v)); 0 }"},
		{"closure-still-inferred",
			"fn max_of<T>(a: T, b: T, less: fn(T, T) -> bool) -> T { if less(a, b) { return b; } return a; }\nfn main() -> i32 { println(max_of(3, 9, |x, y| x < y)); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}
	// A parameter that really cannot be inferred must still be an error.
	if ok, codes := check(t, "fn f<T>(v: Vec<T>) -> i64 { 0 }\nfn main() -> i32 { let v: Vec<_> = Vec::new(); 0 }"); ok && !has(codes, "E0282") {
		t.Fatalf("expected E0282 for an uninferable parameter, got %v", codes)
	}
}

// TestUnresolvedReturnTypeDoesNotCascade pins that an unknown return type
// produces exactly the E0412 that names it, and no phantom mismatch on every
// `return value` in the body. Without this, one missing `use` produced one real
// error plus one "this function returns `()`" per return statement, which buried
// the cause (found in examples/http_server.zx: 36 phantom errors).
func TestUnresolvedReturnTypeDoesNotCascade(t *testing.T) {
	src := "fn f() -> Answer {\n    return Answer::text(403, \"no\");\n}\nfn main() -> i32 { 0 }\n"
	ok, codes := check(t, src)
	if ok {
		t.Fatal("expected the unresolved type to be reported")
	}
	if !has(codes, "E0412") {
		t.Fatalf("expected E0412, got %v", codes)
	}
	for _, c := range codes {
		if c == "E0308" {
			t.Fatalf("phantom E0308 on top of the unresolved return type (got %v)", codes)
		}
	}
	// The real diagnostic must survive: a `()` function returning a value.
	if ok, codes := check(t, "fn g() { return 5; }\nfn main() -> i32 { g(); 0 }"); ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 for a value returned from `()`, got %v", codes)
	}
}

// TestBreakValues covers `break <expr>` as the value of a `loop`.
func TestBreakValues(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"simple",
			"fn main() -> i32 { let x = loop { break 5; }; println(x); 0 }"},
		{"typed-by-let",
			"fn main() -> i32 { let x: i64 = loop { break 5; }; println(x); 0 }"},
		{"typed-by-return",
			"fn f() -> i64 { loop { break 5; } }\nfn main() -> i32 { println(f()); 0 }"},
		{"conditional",
			"fn main() -> i32 { let x = loop { if true { break 5; } }; println(x); 0 }"},
		{"owned-value",
			"fn main() -> i32 { let s: String = loop { break String::from(\"a\"); }; println(s); 0 }"},
		{"str-value",
			"fn main() -> i32 { let s = loop { break \"a\"; }; println(s); 0 }"},
		{"nested-loop",
			"fn main() -> i32 { let r = loop { loop { break; } break 3; }; println(r); 0 }"},
		{"break-in-match-arm",
			"fn main() -> i32 { let mut n = 0; let x = loop { n += 1; match n { 2 => break n * 10, _ => {} } }; println(x); 0 }"},
		{"plain-loop-still-unit",
			"fn main() -> i32 { loop { break; } println(1); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"while-does-not-yield",
			"fn main() -> i32 { while true { break 5; } 0 }", "E0308"},
		{"for-does-not-yield",
			"fn main() -> i32 { for i in 0..3 { break i; } 0 }", "E0308"},
		{"mismatched-break-types",
			"fn main() -> i32 { let x = loop { if true { break 1; } break 2.0; }; println(x); 0 }", "E0308"},
		{"bare-break-in-valued-loop",
			"fn main() -> i32 { let x = loop { if true { break 1; } break; }; println(x); 0 }", "E0308"},
		{"value-outside-loop",
			"fn main() -> i32 { break 5; 0 }", "E0268"},
		{"break-type-mismatch",
			"fn main() -> i32 { let x: i32 = loop { break \"no\"; }; 0 }", "E0308"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestPrintAndStringSugar covers multi-value `println` and concatenating a
// number, `bool`, or `char` onto a string.
func TestPrintAndStringSugar(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"println-many",
			`fn main() -> i32 { println("a", 1, 2.5, true, 'c'); 0 }`},
		{"print-many",
			`fn main() -> i32 { print("a", 1); println(); 0 }`},
		{"println-many-strings",
			`fn main() -> i32 { println(String::from("a"), "b"); 0 }`},
		{"println-none",
			`fn main() -> i32 { println(); 0 }`},
		{"str-plus-int",
			`fn main() -> i32 { println("n = " + 1); 0 }`},
		{"int-plus-str",
			`fn main() -> i32 { println(1 + " items"); 0 }`},
		{"str-plus-float-bool-char",
			`fn main() -> i32 { println("x" + 1.5 + true + 'c'); 0 }`},
		{"string-plus-int",
			`fn main() -> i32 { println(String::from("n = ") + 1); 0 }`},
		{"push-eq-scalar",
			`fn main() -> i32 { let mut s = String::from("v: "); s += 7; println(s); 0 }`},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"unprintable-struct",
			`struct P { x: i32 } fn main() -> i32 { println("p", P { x: 1 }); 0 }`, "E0277"},
		{"str-plus-struct",
			`struct P { x: i32 } fn main() -> i32 { println("p" + P { x: 1 }); 0 }`, "E0308"},
		{"push-eq-struct",
			`struct P { x: i32 } fn main() -> i32 { let mut s = String::from("a"); s += P { x: 1 }; 0 }`, "E0308"},
		{"int-plus-int",
			`fn main() -> i32 { println(1 + 2); 0 }`, ""},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if tc.code == "" {
				if !ok {
					t.Fatalf("expected clean, got %v", codes)
				}
				return
			}
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestMatchBoolCharAndDuplicates covers `match` on `bool`/`char` and the
// rejection of duplicate literal arms (which would be duplicate C `case`s).
func TestMatchBoolCharAndDuplicates(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"bool-both-arms",
			"fn main() -> i32 { let b = true; match b { true => println(1), false => println(0) } 0 }"},
		{"bool-catch-all",
			"fn main() -> i32 { match 1 > 2 { true => println(1), _ => println(0) } 0 }"},
		{"bool-as-value",
			"fn main() -> i32 { let n = match 3 > 2 { true => 10, false => 20 }; println(n); 0 }"},
		{"char-match",
			`fn main() -> i32 { match (98 as char) { 'a' => println(1), 'b' => println(2), _ => println(0) } 0 }`},
		{"bool-guard-catch-all",
			"fn main() -> i32 { let b = false; match b { x if x => println(1), _ => println(0) } 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"duplicate-int-arm",
			"fn main() -> i32 { match 1 { 1 => println(1), 1 => println(2), _ => println(3) } 0 }", "E0001"},
		{"duplicate-int-arm-different-spelling",
			"fn main() -> i32 { match 1 { 1 => println(1), 0x1 => println(2), _ => println(3) } 0 }", "E0001"},
		{"duplicate-bool-arm",
			"fn main() -> i32 { match true { true => println(1), true => println(2), _ => println(3) } 0 }", "E0001"},
		{"bool-not-exhaustive",
			"fn main() -> i32 { match true { true => println(1) } 0 }", "E0004"},
		{"char-not-exhaustive",
			`fn main() -> i32 { match 'a' { 'a' => println(1) } 0 }`, "E0004"},
		{"bool-pattern-on-int",
			"fn main() -> i32 { match 1 { true => println(1), _ => println(0) } 0 }", "E0308"},
		{"int-pattern-on-bool",
			"fn main() -> i32 { match true { 1 => println(1), _ => println(0) } 0 }", "E0308"},
		{"char-pattern-on-bool",
			`fn main() -> i32 { match true { 'a' => println(1), _ => println(0) } 0 }`, "E0308"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestNegativePatterns covers negative integer patterns and range checking.
func TestNegativePatterns(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"negative-literal",
			"fn main() -> i32 { match -1 { -1 => println(1), _ => println(0) } 0 }"},
		{"negative-smallest-i8",
			"fn f(n: i8) -> i32 { match n { -128 => 1, _ => 0 } }\nfn main() -> i32 { println(f(-128)); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	rejected := []struct{ name, src, code string }{
		{"negative-on-unsigned",
			"fn f(n: u8) -> i32 { match n { -1 => 1, _ => 0 } }\nfn main() -> i32 { println(f(3)); 0 }", "E0080"},
		{"literal-too-large",
			"fn f(n: i8) -> i32 { match n { 300 => 1, _ => 0 } }\nfn main() -> i32 { println(f(3)); 0 }", "E0080"},
		{"duplicate-negative",
			"fn main() -> i32 { match -1 { -1 => println(1), -1 => println(2), _ => println(3) } 0 }", "E0001"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}

// TestIntLiteralInFloatContext covers an untyped integer literal adopting a
// float type from its context.
func TestIntLiteralInFloatContext(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"let-annotation", "fn main() -> i32 { let x: f64 = 1; println(x); 0 }"},
		{"let-annotation-neg", "fn main() -> i32 { let x: f64 = -1; println(x); 0 }"},
		{"return-type", "fn f() -> f64 { 1 }\nfn main() -> i32 { println(f()); 0 }"},
		{"call-arg", "fn f(x: f64) -> f64 { x }\nfn main() -> i32 { println(f(2)); 0 }"},
		{"struct-field", "struct P { x: f64 }\nfn main() -> i32 { let p = P { x: 1 }; println(p.x); 0 }"},
		{"arith-mixed", "fn main() -> i32 { println(1 + 2.5); 0 }"},
		{"compare-mixed", "fn main() -> i32 { let x = 2.0; println(x == 2); 0 }"},
		{"f32-context", "fn main() -> i32 { let x: f32 = 3; println(x); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected clean, got %v", codes)
			}
		})
	}

	if ok, codes := check(t, "fn main() -> i32 { let x: f64 = 99999999999999999999; println(x); 0 }"); ok || !has(codes, "E0080") {
		t.Fatalf("expected E0080 for an oversized literal, got %v", codes)
	}
}

func TestCharLiteralMustBeOneChar(t *testing.T) {
	for _, src := range []string{
		`fn main() -> i32 { let c = 'ab'; 0 }`,
		`fn main() -> i32 { let c = ''; 0 }`,
		"fn main() -> i32 { let b = b'\\u{1F600}'; 0 }",
		"fn main() -> i32 { let c = '\\u{D800}'; 0 }",
		`fn main() -> i32 { match 'x' { 'ab' => 1, _ => 0 } }`,
	} {
		ok, codes := check(t, src)
		if ok || !has(codes, "E0001") {
			t.Fatalf("%q: expected E0001, got ok=%v codes=%v", src, ok, codes)
		}
	}
	// Valid forms still check cleanly.
	for _, src := range []string{
		`fn main() -> i32 { let c = 'a'; let b = b'x'; let u = '\u{1F600}'; 0 }`,
	} {
		if ok, codes := check(t, src); !ok {
			t.Fatalf("%q: expected clean, got %v", src, codes)
		}
	}
}

func TestTypeAliases(t *testing.T) {
	src := `type Meters = i64;
type Distance = Meters;
type Scores = [i32; 2];
fn add(a: Meters, b: Meters) -> Meters { a + b }
fn main() -> i32 {
    let d: Distance = 40;
    let s: Scores = [5, 6];
    println(add(d, 2) + s[1] as i64);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestCyclicTypeAlias(t *testing.T) {
	src := `type A = B;
type B = A;
fn main() -> i32 { 0 }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0072") {
		t.Fatalf("expected E0072, got ok=%v codes=%v", ok, codes)
	}
}

func TestConstForwardReference(t *testing.T) {
	src := `const LIMIT = BASE + 2;
const BASE = 40;
fn main() -> i32 { println(LIMIT); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// A genuinely non-constant initializer is still rejected.
	ok, codes := check(t, `const X = f(1);
fn f(n: i32) -> i32 { n }
fn main() -> i32 { 0 }`)
	if ok || !has(codes, "E0602") {
		t.Fatalf("expected E0602, got ok=%v codes=%v", ok, codes)
	}
}

func TestTupleStructConstruction(t *testing.T) {
	src := `struct Pair(i32, i32);
fn main() -> i32 { let p = Pair(3, 4); println(p.0 + p.1); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	ok, codes := check(t, `struct Pair(i32, i32);
fn main() -> i32 { let p = Pair(3); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for arity, got ok=%v codes=%v", ok, codes)
	}
	ok, codes = check(t, `struct Named { x: i32 }
fn main() -> i32 { let p = Named(3); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for named struct called as tuple, got ok=%v codes=%v", ok, codes)
	}
}

func TestEnumAssociatedFnViaDotDoesNotPanic(t *testing.T) {
	// Regression: this used to dereference a nil struct pointer and crash
	// the compiler when the receiver was an enum.
	src := `enum E { A, B }
impl E { fn make() -> E { E::A } }
fn main() -> i32 { let e = E::A; println(e.make()); 0 }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0599") {
		t.Fatalf("expected E0599, got ok=%v codes=%v", ok, codes)
	}
}

func TestOrAndRangePatterns(t *testing.T) {
	src := `enum E { A, B, C }
fn f(n: i32) -> i32 {
    match n {
        1 | 2 => 10,
        3..=5 => 30,
        6..9 => 60,
        _ => 0,
    }
}
fn g(e: E) -> i32 {
    match e {
        E::A | E::B => 1,
        E::C => 2,
    }
}
fn main() -> i32 { f(2) + g(E::B) }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestOrPatternCannotBind(t *testing.T) {
	src := `fn main() -> i32 {
    match 1 {
        x | _ => x,
    }
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0900") {
		t.Fatalf("expected E0900, got ok=%v codes=%v", ok, codes)
	}
}

func TestEmptyRangePattern(t *testing.T) {
	src := `fn main() -> i32 {
    match 1 {
        5..=1 => 1,
        _ => 0,
    }
}`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0080") {
		t.Fatalf("expected E0080, got ok=%v codes=%v", ok, codes)
	}
}

func TestIfLetAndWhileLet(t *testing.T) {
	src := `enum E { V(i32), None }
fn make(i: i32) -> E { if i < 2 { E::V(i) } else { E::None } }
fn main() -> i32 {
    let mut total = 0;
    if let E::V(x) = make(1) {
        total += x;
    } else {
        total += 100;
    }
    let mut i = 0;
    while let E::V(x) = make(i) {
        total += x;
        i += 1;
    }
    total
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestUntilAndElif(t *testing.T) {
	src := `fn grade(n: i32) -> str {
    if n > 90 { "A" } elif n > 50 { "B" } else { "F" }
}
fn main() -> i32 {
    let mut i = 0;
    until i >= 3 { i += 1; }
    println(grade(95), i);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestDefer(t *testing.T) {
	src := `fn main() -> i32 {
    let mut s = String::from("x");
    defer println(s);
    defer println("later");
    s.push_str("y");
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestDefaultAndNamedArgs(t *testing.T) {
	src := `fn area(w: i64, h: i64 = 10) -> i64 { w * h }
fn main() -> i32 { println(area(5), area(5, h = 3), area(h = 4, w = 2)); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// Computed constant defaults are fine.
	ok, codes := check(t, `fn f(a: i32, b: i32 = 20 + 22) -> i32 { a + b }
fn main() -> i32 { println(f(0)); 0 }`)
	if !ok {
		t.Fatalf("expected clean const default, got %v", codes)
	}
	// Unknown parameter name.
	ok, codes = check(t, `fn area(w: i64, h: i64 = 10) -> i64 { w * h }
fn main() -> i32 { println(area(5, z = 1)); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for unknown name, got ok=%v codes=%v", ok, codes)
	}
	// Same parameter twice (positionally and by name).
	ok, codes = check(t, `fn area(w: i64, h: i64 = 10) -> i64 { w * h }
fn main() -> i32 { println(area(5, w = 2)); 0 }`)
	if ok || !has(codes, "E0062") {
		t.Fatalf("expected E0062 for duplicate, got ok=%v codes=%v", ok, codes)
	}
	// A required argument is still required.
	ok, codes = check(t, `fn area(w: i64, h: i64 = 10) -> i64 { w * h }
fn main() -> i32 { println(area()); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for missing arg, got ok=%v codes=%v", ok, codes)
	}
	// Defaults must be constant expressions.
	ok, codes = check(t, `fn g() -> i32 { 1 }
fn f(a: i32, b: i32 = g()) -> i32 { a + b }
fn main() -> i32 { println(f(1)); 0 }`)
	if ok || !has(codes, "E0602") {
		t.Fatalf("expected E0602 for non-const default, got ok=%v codes=%v", ok, codes)
	}
	// A parameter without a default may not follow one with a default.
	ok, codes = check(t, `fn f(a: i32 = 1, b: i32) -> i32 { a + b }
fn main() -> i32 { println(f(1, 2)); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for non-trailing default, got ok=%v codes=%v", ok, codes)
	}
	// Named arguments are not accepted by builtins.
	ok, codes = check(t, `fn main() -> i32 { println(x = 1); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("expected E0061 for named arg to println, got ok=%v codes=%v", ok, codes)
	}
}

func TestFStrings(t *testing.T) {
	src := `fn main() -> i32 {
    let name = "zexi";
    let s = f"hi {name}, {1 + 2} + {2.5} = fun? {true} {'!'}";
    println(s);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// Interpolating a String borrows it: it stays usable afterwards.
	ok, codes := check(t, `fn main() -> i32 {
    let s = String::from("x");
    println(f"{s}");
    println(s);
    0
}`)
	if !ok {
		t.Fatalf("expected clean String interpolation, got %v", codes)
	}
	// Non-printable values cannot be interpolated.
	ok, codes = check(t, `struct P { x: i32 }
fn main() -> i32 { let p = P { x: 1 }; println(f"{p}"); 0 }`)
	if ok || !has(codes, "E0277") {
		t.Fatalf("expected E0277 for struct interpolation, got ok=%v codes=%v", ok, codes)
	}
}

func TestCBridgeBuiltins(t *testing.T) {
	// cstr borrows a String (it is not moved), from_cstr owns a copy.
	src := `extern "C" fn puts2(s: *u8) -> i32;
fn main() -> i32 {
    let s = String::from("hi");
    let n = puts2(cstr(s));
    println(s);
    let back = from_cstr(cstr(s));
    println(back, n);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// cstr needs a string, from_cstr needs a pointer.
	ok, codes := check(t, `fn main() -> i32 { let p = cstr(42); 0 }`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 for cstr(int), got ok=%v codes=%v", ok, codes)
	}
	ok, codes = check(t, `fn main() -> i32 { let s = from_cstr("literal"); println(s); 0 }`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 for from_cstr(str), got ok=%v codes=%v", ok, codes)
	}
}

func TestStrMatch(t *testing.T) {
	src := `fn kind(cmd: str) -> i32 {
    match cmd {
        "quit" | "exit" => 0,
        "help" => 1,
        _ => 2,
    }
}
fn main() -> i32 { println(kind("help")); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	// String matches need a catch-all.
	ok, codes := check(t, `fn main() -> i32 {
    let n = match "x" { "x" => 1 };
    println(n);
    0
}`)
	if ok || !has(codes, "E0004") {
		t.Fatalf("expected E0004, got ok=%v codes=%v", ok, codes)
	}
	// Non-string patterns do not fit a string scrutinee.
	ok, codes = check(t, `fn main() -> i32 {
    let n = match "x" { 1 => 1, _ => 0 };
    println(n);
    0
}`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308, got ok=%v codes=%v", ok, codes)
	}
}

func TestArgBuiltins(t *testing.T) {
	src := `fn main() -> i32 {
    if arg_count() > 1 { println(arg_at(1)); }
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
	ok, codes := check(t, `fn main() -> i32 { println(arg_at("x")); 0 }`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308, got ok=%v codes=%v", ok, codes)
	}
}

func TestDidYouMeanStillErrors(t *testing.T) {
	// A mistyped function name is E0425 (with a "did you mean" hint in
	// the message), not a panic or a silent pass.
	ok, codes := check(t, `fn main() -> i32 { pritnln("hi"); 0 }`)
	if ok || !has(codes, "E0425") {
		t.Fatalf("expected E0425, got ok=%v codes=%v", ok, codes)
	}
	ok, codes = check(t, `fn main() -> i32 { let total = 1; println(totla); 0 }`)
	if ok || !has(codes, "E0425") {
		t.Fatalf("expected E0425, got ok=%v codes=%v", ok, codes)
	}
}

// TestSuggestionsCoverFieldsVariantsMethodsAndTypes checks that a spelling
// mistake gets a suggestion at every name-shaped diagnostic, not just for bare
// function names.
func TestSuggestionsCoverFieldsVariantsMethodsAndTypes(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "field",
			src: `struct Point { x: i64, y: i64 }
fn main() -> i32 { let p = Point { x: 1, y: 2 }; println(p.xx); 0 }`,
			want: "did you mean `x`",
		},
		{
			name: "method",
			src: `struct Point { x: i64 }
impl Point { fn norm(&self) -> i64 { self.x } }
fn main() -> i32 { let p = Point { x: 1 }; println(p.nrom()); 0 }`,
			want: "did you mean `norm`",
		},
		{
			name: "variant",
			src: `enum Color { Red, Green }
fn main() -> i32 { let c = Color::Red; match c { Color::Reed => {}, _ => {} } 0 }`,
			want: "did you mean `Red`",
		},
		{
			name: "type",
			src: `struct Point { x: i64 }
fn main() -> i32 { let p: Pont = Point { x: 1 }; 0 }`,
			want: "did you mean `Point`",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file, pd := parser.Parse(0, 0, []byte(tc.src))
			if len(pd) > 0 {
				t.Fatalf("unexpected parse diagnostics: %v", codesOf(pd))
			}
			_, ds := sema.Check(file)
			for _, d := range ds {
				if strings.Contains(d.Message, tc.want) {
					return
				}
			}
			t.Fatalf("no diagnostic contained %q; got %v", tc.want, ds)
		})
	}
}

func TestGenericTemplatesAreDeclaredNotEmitted(t *testing.T) {
	src := `struct Pair<A, B> { first: A, second: B }
enum Opt<T> { Some(T), None }
fn id<T>(x: T) -> T { x }
fn main() -> i32 {
    let p = Pair { first: 1, second: true };
    let o = Opt::Some(2);
    0
}`
	file, pd := parser.Parse(0, 0, []byte(src))
	if len(pd) > 0 {
		t.Fatalf("unexpected parse diagnostics: %v", codesOf(pd))
	}
	info, ds := sema.Check(file)
	if len(ds) > 0 {
		t.Fatalf("unexpected diagnostics: %v", codesOf(ds))
	}
	id := info.Fns["id"]
	if id == nil || !id.Generic || len(id.Generics) != 1 || id.Generics[0] != "T" {
		t.Fatalf("generic fn not registered as a template: %#v", id)
	}
	if id.Params[0].Kind != types.ParamKind || id.Ret.Kind != types.ParamKind {
		t.Fatalf("template signature did not resolve to parameter types: %s", id.Sig())
	}
	st := info.Structs["Pair"]
	if st == nil || !st.Generic || len(st.Generics) != 2 {
		t.Fatalf("generic struct not registered as a template: %#v", st)
	}
	en := info.Enums["Opt"]
	if en == nil || !en.Generic || len(en.Generics) != 1 {
		t.Fatalf("generic enum not registered as a template: %#v", en)
	}
	if len(info.StructOrd) != 1 || len(info.EnumOrd) != 1 {
		t.Fatalf("expected exactly the two instantiations to be queued, got %d structs and %d enums", len(info.StructOrd), len(info.EnumOrd))
	}
	for _, s := range info.StructOrd {
		if s.Generic || s.Base != "Pair" || len(s.Args) != 2 || len(s.Fields) != 2 {
			t.Fatalf("struct instantiation not concrete: %#v", s)
		}
	}
	for _, e := range info.EnumOrd {
		if e.Generic || e.Base != "Opt" || len(e.Args) != 1 {
			t.Fatalf("enum instantiation not concrete: %#v", e)
		}
	}
	for _, fn := range info.FnOrder {
		if fn == id {
			t.Fatal("generic template must not be in FnOrder")
		}
	}
}

func TestGenericBoundsValidateTrait(t *testing.T) {
	// A bound naming an undefined trait is rejected; a defined one is accepted
	// and checked when the generic is instantiated with a concrete type.
	_, codes := check(t, `fn max<T: Ord>(a: T, b: T) -> T { a }
fn main() -> i32 { 0 }`)
	if !has(codes, "E0405") {
		t.Fatalf("expected E0405 for an unknown trait bound, got %v", codes)
	}
	_, codes = check(t, `trait Ord { fn cmp(&self) -> i64; }
fn max<T: Ord>(a: T, b: T) -> T { a }
fn main() -> i32 { 0 }`)
	if len(codes) != 0 {
		t.Fatalf("a defined trait bound should type-check, got %v", codes)
	}
}

func TestDuplicateTypeParameterRejected(t *testing.T) {
	_, codes := check(t, `fn f<T, T>(x: T) -> T { x }
fn main() -> i32 { 0 }`)
	if !has(codes, "E0428") {
		t.Fatalf("expected E0428 for a duplicate parameter, got %v", codes)
	}
}

func TestGenericImplMethodInstantiation(t *testing.T) {
	src := `struct Pair<T> { v: T }
impl<T> Pair<T> { fn get(&self) -> T { self.v } }
fn main() -> i32 {
    let p = Pair { v: 1 };
    println(p.get());
    0
}`
	file, pd := parser.Parse(0, 0, []byte(src))
	if len(pd) > 0 {
		t.Fatalf("unexpected parse diagnostics: %v", codesOf(pd))
	}
	info, ds := sema.Check(file)
	if len(ds) > 0 {
		t.Fatalf("unexpected diagnostics: %v", codesOf(ds))
	}
	tmpl := info.Methods["Pair"]["get"]
	if tmpl == nil || !tmpl.Generic {
		t.Fatalf("method template not registered: %#v", tmpl)
	}
	found := false
	for _, fn := range info.FnOrder {
		if fn.Name == "get" && fn.Recv != nil && fn.Recv.St != nil && fn.Recv.St.Base == "Pair" && len(fn.Recv.St.Args) == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("no `Pair<i64>::get` instantiation in FnOrder")
	}
}

func TestGenericImplImplicitParams(t *testing.T) {
	// `impl Pair<T>` (parameters introduced by the self type) is accepted too.
	ok, codes := check(t, `struct Pair<T> { v: T }
impl Pair<T> { fn get(&self) -> T { self.v } }
fn main() -> i32 { let p = Pair { v: 1 }; println(p.get()); 0 }`)
	if !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestGenericFunctionInstantiation(t *testing.T) {
	src := `fn id<T>(x: T) -> T { return x; }
fn main() -> i32 {
    let a: i64 = id(1);
    let b = id::<i32>(2);
    let c = id(a);
    let d = id(b);
    println(a);
    println(b);
    println(c);
    println(d);
    0
}`
	file, pd := parser.Parse(0, 0, []byte(src))
	if len(pd) > 0 {
		t.Fatalf("unexpected parse diagnostics: %v", codesOf(pd))
	}
	info, ds := sema.Check(file)
	if len(ds) > 0 {
		t.Fatalf("unexpected diagnostics: %v", codesOf(ds))
	}
	insts := 0
	for name, fn := range info.Fns {
		if len(name) > 3 && name[:3] == "id$" {
			insts++
			if fn.Generic {
				t.Fatalf("instantiation %s must not be a template", name)
			}
		}
	}
	// One for i64 (a and c share it) and one for i32 (b and d share it).
	if insts != 2 {
		t.Fatalf("expected 2 monomorphizations, got %d", insts)
	}
	if info.Fns["id"] == nil || !info.Fns["id"].Generic {
		t.Fatal("the generic template must still be registered")
	}
}

func TestGenericInferenceAndErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "uninferable",
			src:  "fn make<T>() -> i64 { 0 }\nfn main() -> i32 { let x = make(); 0 }",
			want: "E0282",
		},
		{
			name: "too many type args",
			src:  "fn id<T>(x: T) -> T { return x; }\nfn main() -> i32 { println(id::<i32, i64>(1)); 0 }",
			want: "E0107",
		},
		{
			name: "type args on non-generic",
			src:  "fn f(x: i32) -> i32 { x }\nfn main() -> i32 { println(f::<i32>(1)); 0 }",
			want: "E0107",
		},
		{
			name: "argument type mismatch",
			src:  "fn pair<T>(a: T, b: T) -> T { return a; }\nfn main() -> i32 { println(pair(1, \"x\")); 0 }",
			want: "E0308",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok {
				t.Fatalf("expected an error, got none")
			}
			if !has(codes, tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, codes)
			}
		})
	}
}

func TestGenericStructInference(t *testing.T) {
	src := `struct Pair<A, B> { first: A, second: B }
impl<A, B> Pair<A, B> {
    fn swap(&self) -> Pair<B, A> { Pair { first: self.second, second: self.first } }
}
fn main() -> i32 {
    let p = Pair { first: 1, second: true };
    let q: Pair<bool, i32> = p.swap();
    let r = Pair::<str, i64> { first: "x", second: 2 };
    println(q.first);
    println(r.second);
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestGenericStructNeedsAnnotation(t *testing.T) {
	_, codes := check(t, `struct Box<T> { v: T }
fn main() -> i32 { let b = Box { }; 0 }`)
	if !has(codes, "E0282") {
		t.Fatalf("expected E0282, got %v", codes)
	}
}

func TestGenericTypeArity(t *testing.T) {
	_, codes := check(t, `struct Pair<A, B> { first: A, second: B }
fn main() -> i32 { let p: Pair<i32> = Pair { first: 1, second: 2 }; 0 }`)
	if !has(codes, "E0107") {
		t.Fatalf("expected E0107, got %v", codes)
	}
}

func TestRecursiveGenericTypeRejected(t *testing.T) {
	_, codes := check(t, `struct N<T> { next: N<T> }
fn f(n: N<i32>) -> i32 { 0 }
fn main() -> i32 { 0 }`)
	if !has(codes, "E0072") {
		t.Fatalf("expected E0072, got %v", codes)
	}
}

func TestRecursiveGenericTypeBehindReferenceAllowed(t *testing.T) {
	ok, codes := check(t, `struct N<T> { v: T, next: &N<T> }
fn f(n: N<i32>) -> i32 { return n.v; }
fn main() -> i32 { 0 }`)
	if !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestOwnedPayloadMatchByBorrowRejected(t *testing.T) {
	_, codes := check(t, `enum E { S(String), A }
fn peek(e: &E) -> i32 { match e { E::S(s) => s.len() as i32, E::A => 0 } }
fn main() -> i32 { 0 }`)
	if !has(codes, "E0507") {
		t.Fatalf("expected E0507, got %v", codes)
	}
}

func TestGenericEnumStructVariant(t *testing.T) {
	src := `enum R<T, E> { Ok(T), Err { e: E, code: i64 } }
fn code(r: R<String, str>) -> i64 {
    match r { R::Ok(s) => s.len() as i64, R::Err { code, .. } => code }
}
fn main() -> i32 {
    let a: R<String, str> = R::Ok(String::from("abc"));
    let b: R<String, str> = R::Err { e: "bad", code: 7 };
    println(code(a) + code(b));
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestGenericAssociatedFunction(t *testing.T) {
	src := `struct P<T> { v: T }
impl<T> P<T> {
    fn make(v: T) -> P<T> { P { v: v } }
    fn get(&self) -> T { self.v }
}
fn main() -> i32 {
    let p = P::<i64>::make(5);
    let q: P<str> = P::make("hi");
    println(p.get());
    println(q.get());
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestQuestionOperatorDesugars(t *testing.T) {
	src := `enum E { No }
fn parse(s: str) -> Result<i64, E> {
    if s == "" { return Err(E::No); }
    return Ok(1);
}
fn twice(s: str) -> Result<i64, E> {
    let n = parse(s)?;
    return Ok(n + n);
}
fn maybe(x: i64) -> Option<i64> {
    if x > 0 { return Some(x); }
    return None;
}
fn call(x: i64) -> Option<i64> {
    let v = maybe(x)?;
    return Some(v + 1);
}
fn main() -> i32 {
    match twice("a") { Ok(v) => println(v), Err(_) => println(0) }
    match call(1) { Some(v) => println(v), None => println(0) }
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestQuestionRequiresResultReturn(t *testing.T) {
	_, codes := check(t, `fn f() -> i64 { let x = g()?; x }
fn g() -> Result<i64, str> { Ok(1) }
fn main() -> i32 { 0 }`)
	if !has(codes, "E0277") {
		t.Fatalf("expected E0277, got %v", codes)
	}
}

func TestQuestionCanonicalErrorMismatch(t *testing.T) {
	_, codes := check(t, `enum A { X }
enum B { Y }
fn one() -> Result<i64, A> { Ok(1) }
fn two() -> Result<i64, B> {
    let n = one()?;
    Ok(n)
}
fn main() -> i32 { 0 }`)
	if !has(codes, "E0308") {
		t.Fatalf("expected E0308, got %v", codes)
	}
}

func TestBareVariantsNeedContext(t *testing.T) {
	_, codes := check(t, `fn main() -> i32 { let x = Some(1); 0 }`)
	if !has(codes, "E0425") {
		t.Fatalf("expected E0425 for an uninferable bare variant, got %v", codes)
	}
}

func TestMatchThroughBorrowRejected(t *testing.T) {
	src := `enum E { S(String), A }
fn peek(e: &E) -> i32 { match *e { E::S(s) => s.len() as i32, E::A => 0 } }
fn main() -> i32 { 0 }`
	if _, codes := check(t, src); !has(codes, "E0507") {
		t.Fatalf("expected E0507, got %v", codes)
	}
}

func TestMatchThroughFieldBorrowRejected(t *testing.T) {
	src := `enum E { S(String), A }
struct H { e: E }
impl H {
    fn take(&self) -> i32 { match self.e { E::S(s) => s.len() as i32, E::A => 0 } }
}
fn main() -> i32 { 0 }`
	if _, codes := check(t, src); !has(codes, "E0507") {
		t.Fatalf("expected E0507, got %v", codes)
	}
}

func TestMatchNoDropEnumTwice(t *testing.T) {
	src := `enum Color { Red, Green }
fn main() -> i32 {
    let c = Color::Red;
    match c { Color::Red => println(1), Color::Green => println(2) }
    match c { Color::Red => println(3), Color::Green => println(4) }
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestMatchBorrowedNoDropFieldDoesNotMoveStruct(t *testing.T) {
	src := `enum Color { Red, Green }
struct S { c: Color }
fn peek(s: &S) -> bool { match s.c { Color::Red => true, Color::Green => false } }
fn main() -> i32 {
    let s = S { c: Color::Red };
    println(peek(&s));
    match s.c { Color::Red => println(1), Color::Green => println(2) }
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestGenericNominalArgumentInference(t *testing.T) {
	src := `struct Boxed<T> { value: T }
fn unbox<T>(b: Boxed<T>) -> T { b.value }
struct Pair<A, B> { first: A, second: B }
fn first<A, B>(p: Pair<A, B>) -> A { p.first }
fn main() -> i32 {
    let b: Boxed<i64> = Boxed { value: 3 };
    let p: Pair<bool, i64> = Pair { first: true, second: 1 };
    println(unbox(b));
    println(first(p));
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

func TestGenericCallWithBareVariantTurbofish(t *testing.T) {
	src := `fn take<T>(o: Option<T>) -> T {
    match o { Some(v) => v, None => 0 }
}
fn main() -> i32 {
    println(take::<i64>(Some(41)));
    let p: Option<i64> = None;
    println(take(p));
    0
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("expected clean, got %v", codes)
	}
}

// TestGenericExportIsRejected checks that `#[export]`/`#[no_mangle]` cannot be
// put on a generic function. An instantiation is named with an `instKey` such
// as `id$3:i64`; with NoMangle that name would reach the C backend, where `$`
// and `:` are not valid identifier characters. C also needs one concrete
// symbol, not a template.
func TestGenericExportIsRejected(t *testing.T) {
	for _, attr := range []string{"export", "no_mangle"} {
		src := "#[" + attr + "]\nfn id<T>(x: T) -> T { x }\nfn main() -> i32 { println(id(1)); 0 }"
		ok, codes := check(t, src)
		if ok || !has(codes, "E0599") {
			t.Fatalf("#[%s] on a generic: expected E0599, got ok=%v codes=%v", attr, ok, codes)
		}
	}
	// The same attribute stays legal on a plain function.
	src := `#[export]
fn plain(x: i64) -> i64 { x }
fn main() -> i32 { println(plain(1)); 0 }`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("plain function: expected clean, got %v", codes)
	}
}

// TestDefaultedIntegerLiteralNegatives checks the limits of literal
// adoption: it never crosses into floats, never admits a literal that does
// not fit, and first demand wins when two demands conflict.
func TestDefaultedIntegerLiteralNegatives(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "float expected",
			src: `fn want(x: f64) -> f64 { return x; }
fn main() -> i32 { let x = 0; println(want(x)); 0 }`,
		},
		{
			name: "does not fit",
			src:  `fn main() -> i32 { let x = 300; let y: i8 = x; println(y); 0 }`,
		},
		{
			name: "conflicting demands",
			src: `fn next(i: i64) -> i64 { return i + 1; }
fn main() -> i32 { let x = 0; println(next(x)); let y: u32 = x; println(y); 0 }`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, "E0308") {
				t.Fatalf("expected E0308, got ok=%v codes=%v", ok, codes)
			}
		})
	}
}

// TestHashMapKeyTypes checks the closed set of key types with a built-in hash:
// a struct key is rejected, and the arity is enforced.
func TestHashMapKeyTypes(t *testing.T) {
	src := `struct Point { x: i32, y: i32 }
fn main() -> i32 { let m: HashMap<Point, i32> = HashMap::new(); println(m.len()); 0 }`
	ok, codes := check(t, src)
	if ok || !has(codes, "E0308") {
		t.Fatalf("struct key: expected E0308, got ok=%v codes=%v", ok, codes)
	}

	ok, codes = check(t, `fn main() -> i32 { let m: HashMap<i32> = HashMap::new(); println(m.len()); 0 }`)
	if ok || !has(codes, "E0107") {
		t.Fatalf("arity: expected E0107, got ok=%v codes=%v", ok, codes)
	}

	ok, codes = check(t, `fn main() -> i32 {
    let mut m: HashMap<i32, String> = HashMap::new();
    m.insert(1, String::from("x"));
    println(m.len(), m.contains_key(1));
    0
}`)
	if !ok {
		t.Fatalf("hashable key: expected clean, got %v", codes)
	}
}

// TestHashMapTemporaryGet checks that `get`, which returns `Option<&V>`, is
// rejected on a temporary map that would be dropped at the end of the call.
// Place and borrowed receivers stay valid.
func TestHashMapTemporaryGet(t *testing.T) {
	ok, codes := check(t, `fn make() -> HashMap<i32, i32> { HashMap::new() }
fn first(m: &HashMap<i32, i32>) -> bool {
    match m.get(1) {
        Some(_) => true,
        None => false,
    }
}
fn main() -> i32 {
    let mut m: HashMap<i32, i32> = HashMap::new();
    m.insert(1, 2);
    let _p = m.get(1);
    println(first(&m));
    0
}`)
	if !ok {
		t.Fatalf("place/borrowed get: expected clean, got %v", codes)
	}

	ok, codes = check(t, `fn make() -> HashMap<i32, i32> { HashMap::new() }
fn main() -> i32 {
    let _p = make().get(1);
    0
}`)
	if ok || !has(codes, "E0716") {
		t.Fatalf("temporary get: expected E0716, got ok=%v codes=%v", ok, codes)
	}
}

// TestPrintlnFormat checks `{}` interpolation in println/print: the literal
// first argument becomes the format string, each placeholder is type-checked
// as printable, and arity mismatches are diagnosed.
func TestPrintlnFormat(t *testing.T) {
	ok, codes := check(t, `fn main() -> i32 {
    println("x = {}", 42);
    println("{} and {}", true, 'Z');
    0
}`)
	if !ok {
		t.Fatalf("format call: expected clean, got %v", codes)
	}

	ok, codes = check(t, `fn main() -> i32 { println("a {} b", 1, 2); 0 }`)
	if ok || !has(codes, "E0061") {
		t.Fatalf("arity: expected E0061, got ok=%v codes=%v", ok, codes)
	}

	ok, codes = check(t, `struct P { x: i32 }
fn main() -> i32 { println("p {}", P { x: 1 }); 0 }`)
	if ok || !has(codes, "E0277") {
		t.Fatalf("non-printable: expected E0277, got ok=%v codes=%v", ok, codes)
	}

	// Without `{}` the call keeps its old space-separated meaning.
	ok, codes = check(t, `fn main() -> i32 { println("a", 1, 2); 0 }`)
	if !ok {
		t.Fatalf("space separated: expected clean, got %v", codes)
	}
}

func TestSendBoundary(t *testing.T) {
	const boundary = `#[send_boundary]
fn boundary(f: fn(i64) -> i64) -> i64 { return f(1); }
`

	// A named function has no environment; a closure over Copy values is
	// copied into its environment, so both are safe to hand to a worker.
	ok, codes := check(t, boundary+`fn step(n: i64) -> i64 { return n + 1; }
fn main() -> i32 {
    let h = boundary(step);
    let base = 2;
    let g = boundary(|n| n + base);
    println(h, g);
    0
}`)
	if !ok {
		t.Fatalf("unexpected errors for Send captures: %v", codes)
	}

	// An owning capture is shared by every copy of the fn value, so two
	// workers would own the same buffer. The boundary rejects it.
	ok, codes = check(t, boundary+`fn main() -> i32 {
    let s = String::from("x");
    println(boundary(|n| s.len() as i64 + n));
    0
}`)
	if ok || !has(codes, "E0700") {
		t.Fatalf("expected E0700 for a non-Send capture, got %v", codes)
	}

	// A stored fn value hides its captures, so it cannot be checked at the
	// boundary; the caller must write the closure at the call or pass a name.
	ok, codes = check(t, boundary+`fn main() -> i32 {
    let s = String::from("x");
    let f: fn(i64) -> i64 = |n| s.len() as i64 + n;
    println(boundary(f));
    0
}`)
	if ok || !has(codes, "E0700") {
		t.Fatalf("expected E0700 for a stored fn value, got %v", codes)
	}
}

func TestClosuresCaptureAndMove(t *testing.T) {
	// A closure over a Copy value leaves the binding usable.
	ok, codes := check(t, `fn main() -> i32 {
    let base = 2;
    let f: fn(i32) -> i32 = |n| n + base;
    println(f(base));
    0
}`)
	if !ok {
		t.Fatalf("unexpected errors for a Copy capture: %v", codes)
	}

	// A closure over an owning value moves it into the environment.
	ok, codes = check(t, `fn main() -> i32 {
    let s = String::from("x");
    let f: fn() -> String = || s.clone();
    println(f().as_str());
    println(s.as_str());
    0
}`)
	if ok || !has(codes, "E0382") {
		t.Fatalf("expected E0382 for a use after moving a String into a closure, got %v", codes)
	}

	// Without a target type the parameter types cannot be inferred.
	ok, codes = check(t, `fn main() -> i32 {
    let f = |n| n + 1;
    0
}`)
	if ok || !has(codes, "E0282") {
		t.Fatalf("expected E0282 for an unannotated closure, got %v", codes)
	}

	// The arity has to match the target type.
	ok, codes = check(t, `fn main() -> i32 {
    let f: fn(i32) -> i32 = |a, b| a + b;
    0
}`)
	if ok || !has(codes, "E0057") {
		t.Fatalf("expected E0057 for a closure with the wrong arity, got %v", codes)
	}
}

// TestCompoundAssignmentRejectsBorrow is a regression test for a soundness
// hole: `n += &m` type-checked, and C then added a *pointer* to the integer.
// The C compiler emitted only a warning, so the program ran and printed a
// pointer value. The binary operators always rejected this; `op=` did not.
func TestCompoundAssignmentRejectsBorrow(t *testing.T) {
	t.Parallel()
	cases := []string{
		"let mut n: i64 = 0; let m: i64 = 5; let r = &m; n += r;",
		"let mut n: i64 = 0; let m: i64 = 5; let r = &m; n -= r;",
		"let mut n: i32 = 0; let m: i64 = 5; let r = &m; n += r;",
		"let mut n: i64 = 0; let m: i64 = 5; let mut r: &i64 = &m; r += 1;",
	}
	for _, body := range cases {
		ok, codes := check(t, "fn f() { "+body+" }")
		if ok {
			t.Errorf("%q type-checked clean, want E0308", body)
		} else if !has(codes, "E0308") {
			t.Errorf("%q produced %v, want E0308", body, codes)
		}
	}
}

// TestCompoundAssignmentAcceptsScalars keeps the legitimate forms working:
// every numeric operator, and `String` append of any printable scalar.
func TestCompoundAssignmentAcceptsScalars(t *testing.T) {
	t.Parallel()
	src := `fn main() {
    let mut n: i64 = 10;
    n += 5; n -= 3; n *= 2; n /= 4; n %= 4; n <<= 1; n >>= 1; n &= 7; n |= 1; n ^= 2;
    let mut x: f64 = 1.5;
    x += 2.0; x *= 3.0;
    let mut s = String::from("a");
    s += "b"; s += 42; s += 'c'; s += 1.5; s += true;
}`
	if ok, codes := check(t, src); !ok {
		t.Fatalf("legitimate compound assignments rejected: %v", codes)
	}
}

// TestVecFoldElementMustBeBorrowed pins the remaining restriction: an owning
// element can still be folded, but only through a borrowed element parameter.
// Taking it by value would shallow-copy the String and double-free it.
func TestVecFoldElementMustBeBorrowed(t *testing.T) {
	t.Parallel()
	byValue := `fn main() {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    let s = v.fold(String::from(""), |acc: String, x: String| acc);
    println(s);
}`
	if ok, codes := check(t, byValue); ok || !has(codes, "E0277") {
		t.Fatalf("by-value owning fold: ok=%v codes=%v, want E0277", ok, codes)
	}
	byRef := `fn main() {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("a"));
    let s = v.fold(String::from(""), |acc: String, x: &String| {
        acc.push_str(x.as_str());
        acc
    });
    println(s);
}`
	if ok, codes := check(t, byRef); !ok {
		t.Fatalf("borrowed owning fold rejected: %v", codes)
	}
}

// TestClosureReturnTargetsTheClosure pins that `return` and `?` inside a
// closure leave the closure, not the enclosing function: they used to be
// checked against the *function's* return type, so a closure returning a value
// from `main` was rejected as "this function returns `()`".
func TestClosureReturnTargetsTheClosure(t *testing.T) {
	t.Parallel()
	ok, codes := check(t, `fn apply(f: fn(i32) -> i32) -> i32 { f(0) }
fn main() {
    println(apply(|n| {
        if n > 1 { return n * 2; }
        n + 1
    }));
}`)
	if !ok {
		t.Fatalf("`return` in a closure rejected: %v", codes)
	}

	ok, codes = check(t, `fn apply(f: fn(i32) -> Result<i32, String>) -> Result<i32, String> { f(0) }
fn get(n: i32) -> Result<i32, String> { Ok(n) }
fn main() {
    let r = apply(|n| {
        let v = get(n)?;
        Ok(v + 1)
    });
    println(r.unwrap());
}`)
	if !ok {
		t.Fatalf("`?` in a closure rejected: %v", codes)
	}

	// The closure's own return type still has to match what it returns, and
	// the enclosing function's does not leak into the diagnostic.
	ok, codes = check(t, `fn apply(f: fn(i32) -> i32) -> i32 { f(0) }
fn main() {
    println(apply(|n| {
        if n > 1 { return "s"; }
        n
    }));
}`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 for a wrong closure return, got %v", codes)
	}

	// A `return` with no value inside a value-returning closure is an error.
	ok, codes = check(t, `fn apply(f: fn(i32) -> i32) -> i32 { f(0) }
fn main() {
    println(apply(|n| {
        if n > 1 { return; }
        n
    }));
}`)
	if ok || !has(codes, "E0308") {
		t.Fatalf("expected E0308 for a bare return in a value closure, got %v", codes)
	}
}

// TestBorrowCheckerRejects covers the three mistakes the borrow checker
// diagnoses: a reference returned to a local, a reference stored where it
// outlives its lender, and a write to a value while a reference into it is
// still read. Each case ran as a use-after-free before the pass existed.
func TestBorrowCheckerRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, src, want string
	}{
		{"return local", `fn f() -> &i64 {
    let n: i64 = 7;
    &n
}
fn main() { println(f()); }`, "E0515"},
		{"return local field", `struct S { n: i64 }
fn f() -> &i64 {
    let s = S { n: 7 };
    &s.n
}
fn main() { println(f()); }`, "E0515"},
		{"explicit return of a local", `fn f() -> &S {
    let s = S { n: 1 };
    return &s;
}
struct S { n: i64 }
fn main() { println(f().n); }`, "E0515"},
		{"outer binding borrows an inner local", `struct S { n: i64 }
fn main() {
    let mut r: &S = &S { n: 0 };
    {
        let n = S { n: 2 };
        r = &n;
    }
    println(r.n);
}`, "E0597"},
		{"block value borrows its own local", `struct S { n: i64 }
fn main() {
    let r = {
        let n = S { n: 2 };
        &n
    };
    println(r.n);
}`, "E0597"},
		{"break value borrows a loop local", `struct S { n: i64 }
fn main() {
    let r = loop {
        let n = S { n: 2 };
        break &n;
    };
    println(r.n);
}`, "E0597"},
		{"mutation while borrowed", `fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(1);
    let first = &v[0];
    v.push(2);
    println(*first);
}`, "E0499"},
		{"method borrow then mutation", `struct Node { id: i64, kids: Vec<Node> }
impl Node {
    fn find(&self, id: i64) -> Option<&Node> {
        if self.id == id { return Some(self); }
        None
    }
}
fn main() {
    let mut root = Node { id: 0, kids: Vec::new() };
    let found = root.find(0);
    root.kids = Vec::new();
    println(found.is_some());
}`, "E0499"},
	}
	for _, tc := range cases {
		ok, codes := check(t, tc.src)
		if ok {
			t.Errorf("%s: type-checked clean, want %s", tc.name, tc.want)
			continue
		}
		if !has(codes, tc.want) {
			t.Errorf("%s: produced %v, want %s", tc.name, codes, tc.want)
		}
	}
}

// TestBorrowCheckerAccepts pins the programs the pass must not reject: a borrow
// that ends before the write, a borrow of a temporary, a reference into a
// parameter, and a call that copies out of its receiver.
func TestBorrowCheckerAccepts(t *testing.T) {
	t.Parallel()
	srcs := map[string]string{
		"borrow out of scope before the write": `fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(1);
    {
        let first = &v[0];
        println(*first);
    }
    v.push(2);
    println(v.len());
}`,
		"last use before the write": `fn main() {
    let mut s = String::from("a");
    let t = s.as_str();
    println(t.len());
    s.push_str("b");
    println(s);
}`,
		"borrow of a temporary": `fn n(s: str) -> usize { s.len() }
fn mk() -> String { String::from("abcdef") }
fn main() { println(n(mk().as_str())); }`,
		"reference into a parameter": `fn first(v: &Vec<i64>) -> &i64 { &v[0] }
fn main() {
    let mut v: Vec<i64> = Vec::new();
    v.push(1);
    println(*first(&v));
}`,
		"method that copies out of its receiver": `struct P { name: String }
impl P {
    fn name(&self) -> String { return self.name.clone(); }
}
fn main() {
    let mut p = P { name: String::from("a") };
    let n = p.name();
    p.name = String::from("b");
    println(n);
}`,
		"mutation through a &mut borrow": `fn main() {
    let mut s = String::from("zexi");
    let m = &mut s;
    m.push('!');
    println(s);
}`,
		"clone of a Vec of function values": `fn main() {
    let n = 9;
    let f: fn() -> i64 = || n;
    let mut v: Vec<fn() -> i64> = Vec::new();
    v.push(f);
    let w = v.clone();
    v.clear();
    println(w[0]());
}`,
	}
	for name, src := range srcs {
		if ok, codes := check(t, src); !ok {
			t.Errorf("%s: rejected with %v", name, codes)
		}
	}
}

// TestInferredReturnTypes covers functions written without `->`: the return
// type is the tail's type, callers may come first, and recursion needs `->`
// unless the function returns `()`.
func TestInferredReturnTypes(t *testing.T) {
	accepted := []struct{ name, src string }{
		{"tail-type", "fn square(n: i64) { n * n }\nfn main() -> i32 { let x: i64 = square(3); 0 }"},
		{"caller-first", "fn main() -> i32 { let x: i64 = twice(2); 0 }\nfn twice(n: i64) { n * 2 }"},
		{"unit-when-no-tail", "fn show(n: i64) { println(n) }\nfn main() -> i32 { show(1); 0 }"},
		{"unit-recursion", "fn walk(n: i64) { if n > 0 { walk(n - 1) } }\nfn main() -> i32 { walk(2); 0 }"},
		{"chain", "fn a() { b() + 1 }\nfn b() { 41 }\nfn main() -> i32 { let x: i32 = a(); 0 }"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if ok, codes := check(t, tc.src); !ok {
				t.Fatalf("expected success, got %v", codes)
			}
		})
	}
	rejected := []struct{ name, src, code string }{
		{"value-recursion", "fn fact(n: i64) { if n < 2 { 1 } else { n * fact(n - 1) } }\nfn main() -> i32 { let _ = fact(3); 0 }", "E0308"},
		{"mutual-recursion", "fn ping(n: i64) { if n > 0 { pong(n - 1) } else { 0 } }\nfn pong(n: i64) { ping(n) }\nfn main() -> i32 { let _ = ping(3); 0 }", "E0308"},
		{"return-value-without-arrow", "fn f(n: i64) { return n + 1; }\nfn main() -> i32 { let _ = f(3); 0 }", "E0308"},
		{"bare-return-in-value-fn", "fn f(n: i64) { if n > 0 { return; } n + 1 }\nfn main() -> i32 { let _ = f(3); 0 }", "E0308"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok || !has(codes, tc.code) {
				t.Fatalf("expected %s, got %v", tc.code, codes)
			}
		})
	}
}
