package driver_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// compileLeakCase builds one program with ASan + LeakSanitizer and checks its
// output. A clean run exits zero; any leak or sanitizer error fails the test.
func compileLeakCase(t *testing.T, prog, want string) {
	t.Helper()
	compileASanCase(t, prog, want)
}

// compileASanCase is compileLeakCase with extra environment variables for the
// run, such as ASAN_OPTIONS=detect_leaks=0 to check only for memory errors.
func compileASanCase(t *testing.T, prog, want string, env ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping sanitizer build in short mode")
	}
	ccBin := os.Getenv("CC")
	if ccBin == "" {
		ccBin = "cc"
	}
	if _, err := exec.LookPath(ccBin); err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.zx")
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	em := diag.NewEmitter()
	// One translation unit, like scripts/leaks.sh: split output puts the
	// C in CHeader/CUnits rather than CSrc.
	art, ok := driver.FrontEnd(src, driver.Options{Jobs: 1}, em)
	if !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("build failed:\n%s", sb.String())
	}
	cFile := filepath.Join(dir, "out.c")
	if err := os.WriteFile(cFile, []byte(art.CSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "prog")
	cc := exec.Command(ccBin, "-std=gnu11", "-O1", "-g", "-fsanitize=address", "-o", bin, cFile)
	if out, err := cc.CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), env...)
	raw, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("run failed (exit %d)\nstdout: %q\nstderr: %s", ee.ExitCode(), raw, ee.Stderr)
		}
		t.Fatalf("run failed: %v", err)
	}
	if want != "" && string(raw) != want {
		t.Fatalf("output mismatch\n got: %q\nwant: %q", raw, want)
	}
}

// TestTempStringBorrowDoesNotLeak pins the fix for the borrowed-temporary
// leak (NEXT_STEPS §2): a method that returns a borrow of a temporary
// receiver (`as_str`, `as_bytes`) must schedule the receiver's drop, so the
// buffer is freed at scope exit instead of being lost. Each program is
// compiled with AddressSanitizer + LeakSanitizer, like scripts/leaks.sh, and
// must run cleanly with its expected output.
func TestTempStringBorrowDoesNotLeak(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping sanitizer build in short mode")
	}
	ccBin := os.Getenv("CC")
	if ccBin == "" {
		ccBin = "cc"
	}
	if _, err := exec.LookPath(ccBin); err != nil {
		t.Skip("no C compiler available")
	}

	cases := []struct {
		name   string
		prog   string
		stdout string
	}{
		{
			// The reported shape: a temporary owner borrowed out of a
			// statement, printed, and then lost.
			name:   "printed temporary",
			prog:   `fn main() { println((String::from("a") + "bc").as_str()); }`,
			stdout: "abc\n",
		},
		{
			// The same temporary consumed by a call inside the statement,
			// and the bytes twin.
			name: "temporary passed to a call",
			prog: `fn shout(n: i64) -> String {
    "n=" + n
}
fn main() {
    println(shout(9).as_str());
    println((String::from("x") + "y").as_bytes().len());
}`,
			stdout: "n=9\n2\n",
		},
		{
			// A borrow stored in a variable must stay valid for the whole
			// scope (the temporary outlives it), then be freed.
			name: "borrowed temporary escapes the statement",
			prog: `fn main() {
    let s = (String::from("ab") + "cd").as_str();
    println(s);
    println(s);
}`,
			stdout: "abcd\nabcd\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "prog.zx")
			if err := os.WriteFile(src, []byte(tc.prog), 0o644); err != nil {
				t.Fatal(err)
			}
			em := diag.NewEmitter()
			// One translation unit, like scripts/leaks.sh: split output puts the
			// C in CHeader/CUnits rather than CSrc.
			art, ok := driver.FrontEnd(src, driver.Options{Jobs: 1}, em)
			if !ok {
				var sb strings.Builder
				em.Render(&sb, em.FirstFileID())
				t.Fatalf("build failed:\n%s", sb.String())
			}
			cFile := filepath.Join(dir, "out.c")
			if err := os.WriteFile(cFile, []byte(art.CSrc), 0o644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "prog")
			cc := exec.Command(ccBin, "-std=gnu11", "-O1", "-g", "-fsanitize=address", "-o", bin, cFile)
			if out, err := cc.CombinedOutput(); err != nil {
				t.Fatalf("cc: %v\n%s", err, out)
			}
			cmd := exec.Command(bin)
			raw, err := cmd.Output()
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					t.Fatalf("run failed (exit %d)\nstdout: %q\nstderr: %s", ee.ExitCode(), raw, ee.Stderr)
				}
				t.Fatalf("run failed: %v", err)
			}
			// LeakSanitizer reports to stderr and exits non-zero, so a clean
			// run with the right stdout means no leaks and no other error.
			if got := string(raw); got != tc.stdout {
				t.Fatalf("output mismatch\n got: %q\nwant: %q", got, tc.stdout)
			}
		})
	}
}

// TestClosureEnvironmentsDoNotLeak pins NEXT_STEPS §2 item 1: a closure's
// environment owns its captures and is released when the last `fn` value
// pointing at it goes away. Each case is built with ASan + LeakSanitizer, so
// both a leaked environment and a double release (or a use after free) fail.
func TestClosureEnvironmentsDoNotLeak(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		prog   string
		stdout string
	}{
		{
			// An owning capture moves into the environment. The old code
			// shallow-copied it, leaving the buffer owned twice and the env
			// never freed.
			name: "owning capture is moved into the environment",
			prog: `fn main() {
    let s = String::from("abc");
    let f: fn() -> i64 = || s.len() as i64;
    println(f());
}`,
			stdout: "3\n",
		},
		{
			// `fn` is Copy: the alias shares the record and takes a second
			// reference. Both owners drop it exactly once.
			name: "copied function value releases one reference each",
			prog: `fn main() {
    let s = String::from("xy");
    let f: fn() -> i64 = || s.len() as i64;
    let g = f;
    println(f(), g());
}`,
			stdout: "2 2\n",
		},
		{
			// A captured String must move out of the environment when the
			// closure yields it: otherwise the caller's result and the
			// environment's capture alias the same buffer (double free).
			name: "captured owning value returned from a closure",
			prog: `fn maker() -> fn() -> String {
    let s = String::from("cap");
    return || s;
}
fn main() {
    println(maker()());
}`,
			stdout: "cap\n",
		},
		{
			// A closure returned straight into a call is a temporary that the
			// indirect-call path used to drop on the floor.
			name: "returned closure called inline",
			prog: `fn maker(n: i64) -> fn() -> i64 {
    return || n + 1;
}
fn main() {
    println(maker(8)());
}`,
			stdout: "9\n",
		},
		{
			// Each slot of `[f; N]` owns a reference. Repeating the same
			// unretained handle N times made the array's destructor release
			// one reference N+1 times.
			name: "array repeat of a function value",
			prog: `fn main() {
    let n = 9;
    let f: fn() -> i64 = || n;
    let a = [f; 3];
    println(a[0](), a[1](), a[2]());
}`,
			stdout: "9 9 9\n",
		},
		{
			// Cloning a Vec is a byte copy: Copy elements that own counted
			// references must be retained once per cloned slot.
			name: "cloned Vec of function values",
			prog: `fn main() {
    let n = 9;
    let f: fn() -> i64 = || n;
    let mut v: Vec<fn() -> i64> = Vec::new();
    v.push(f);
    let w = v.clone();
    v.clear();
    println(w[0]());
}`,
			stdout: "9\n",
		},
		{
			// A C body receives a `fn` parameter: it owns the reference the
			// caller retained, and releases it with `zx_clo_release` when done.
			name: "C body releases its function parameter",
			prog: `fn twice(f: fn(i64) -> i64, x: i64) -> i64 {
    c """
        int64_t a = ((int64_t (*)(void *, int64_t))(((zx_Closure *)f)->fn))(f, x);
        zx_clo_release(f);
        return a * 2;
    """
}
fn main() {
    let n = 21;
    let f: fn(i64) -> i64 = |x| x + n;
    println(twice(f, 1));
}`,
			stdout: "44\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			compileLeakCase(t, tc.prog, tc.stdout)
		})
	}
}

// TestOwningTemporariesDoNotLeak pins the fix for owning rvalues that were
// projected from without being destroyed: `f().field` and `f()[i]` used to
// leave the temporary's buffer (and every field the projection did not take)
// allocated forever.
func TestOwningTemporariesDoNotLeak(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		prog   string
		stdout string
	}{
		{
			name: "field of a returned struct",
			prog: `struct Pair { key: String, value: String }
fn make() -> Pair {
    return Pair { key: String::from("k"), value: String::from("v") };
}
fn main() {
    println(make().value);
}`,
			stdout: "v\n",
		},
		{
			name: "element of a returned Vec",
			prog: `fn make() -> Vec<String> {
    let mut v: Vec<String> = Vec::new();
    v.push(String::from("elem"));
    return v;
}
fn main() {
    println(make()[0]);
}`,
			stdout: "elem\n",
		},
		{
			name: "element of a returned array",
			prog: `fn make() -> [String; 2] {
    return [String::from("a"), String::from("b")];
}
fn main() {
    println(make()[1]);
}`,
			stdout: "b\n",
		},
		{
			// A tag test on an owning temporary borrows it for the tag read,
			// but the temporary still has to be destroyed: a `Some(String)`
			// payload used to leak here.
			name: "tag test on a temporary Option",
			prog: `fn make() -> Option<String> {
    return Some(String::from("xy"));
}
fn bad() -> Result<String, String> {
    return Err(String::from("no"));
}
fn main() {
    println(make().is_none(), make().is_some());
    println(bad().is_ok(), bad().is_err());
}`,
			stdout: "false true\nfalse true\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			compileLeakCase(t, tc.prog, tc.stdout)
		})
	}
}

// TestLeakCorpus runs ASan + LeakSanitizer over the programs NEXT_STEPS §2
// uses as the clean controls, so a new leak in a common path cannot go
// unnoticed. Each file must run cleanly; output is not pinned here (the
// driver's run-program tests already do that).
func TestLeakCorpus(t *testing.T) {
	t.Parallel()
	files := []string{
		"../../tests/vec.zx",
		"../../tests/tour.zx",
		"../../tests/strings.zx",
		"../../tests/std_bytes.zx",
		"../../tests/prelude_methods.zx",
		"../../tests/closures.zx",
		"../../tests/function_values.zx",
		"../../tests/threads.zx",
		"../../tests/pool.zx",
		"../../tests/fs_lib.zx",
		"../../examples/hello.zx",
		"../../examples/result.zx",
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			compileLeakCase(t, string(src), "")
		})
	}
}

// TestTemporariesInConditions covers `as_str` on a temporary where no
// statement can be put before the expression: a loop condition, the right side
// of `&&`/`||`, an `else if` condition and a match guard. The temporary used to
// be hoisted before the whole statement, so a `while` computed it once (and
// could loop forever), `&&` ran the right side anyway and `else if` produced C
// that did not compile. A guard or a `defer` also leaked it.
func TestTemporariesInConditions(t *testing.T) {
	t.Parallel()
	compileLeakCase(t, `struct Counter { n: i64 }

impl Counter {
    fn next(&mut self) -> String {
        self.n += 1;
        println("next", self.n);
        let mut s = String::new();
        let mut i = self.n;
        while i < 3 {
            s.push('x');
            i += 1;
        }
        return s;
    }
}

fn f(s: str) -> usize { return s.len(); }
fn mk() -> String { return String::from("abcdefgh"); }

fn pick(k: i32) -> i32 {
    if k == 0 {
        return 0;
    } elif f(mk().as_str()) > 100 {
        return 1;
    } elif f(mk().as_str()) > 1 {
        return 2;
    }
    3
}

fn guard(k: i32) {
    match k {
        0 if f(mk().as_str()) > 100 => println("big"),
        0 if f(mk().as_str()) > 1 => println("small"),
        _ => println("none"),
    }
}

fn deferred(k: i32) -> i32 {
    defer println("deferred", f(mk().as_str()));
    if k > 0 {
        return 1;
    }
    0
}

fn main() -> i32 {
    let mut c = Counter { n: 0 };
    let mut rounds = 0;
    while f(c.next().as_str()) > 0 && rounds < 10 {
        rounds += 1;
    }
    println("rounds", rounds);
    let no = false;
    if no && f(c.next().as_str()) > 0 {
        println("not reached");
    }
    if !no || f(c.next().as_str()) > 0 {
        println("short-circuited");
    }
    let both = !no && f(c.next().as_str()) == 0;
    println("both", both, pick(0), pick(1));
    guard(0);
    println(deferred(1), deferred(0));
    0
}
`, "next 1\nnext 2\nnext 3\nrounds 2\nshort-circuited\nnext 4\nboth true 0 2\nsmall\ndeferred 8\n1 deferred 8\n0\n")
}

// TestTemporaryEvaluatedOnce checks that a temporary behind a method call,
// index or `match` is evaluated once even when it borrows from a temporary of
// its own. Each of these used to call `mk` twice.
func TestTemporaryEvaluatedOnce(t *testing.T) {
	t.Parallel()
	compileLeakCase(t, `enum E { A(String), B }

fn mk() -> String { println("mk"); return String::from("abc"); }
fn wrap(s: str) -> String { return String::from(s); }
fn ints(s: str) -> Vec<i64> { let mut v: Vec<i64> = Vec::new(); v.push(s.len() as i64); v }
fn map_of(s: str) -> HashMap<String, i64> {
    let mut m: HashMap<String, i64> = HashMap::new();
    let _old = m.insert(String::from(s), 1);
    m
}
fn e_of(s: str) -> E { E::A(String::from(s)) }

fn main() -> i32 {
    println(wrap(mk().as_str()).as_str().len());
    println(ints(mk().as_str()).len());
    println(ints(mk().as_str())[0]);
    println(map_of(mk().as_str()).len());
    match e_of(mk().as_str()) {
        E::A(s) => println(s),
        E::B => println("b"),
    }
    0
}
`, "mk\n3\nmk\n1\nmk\n3\nmk\n1\nmk\nabc\n")
}

// TestTemporariesDroppedOnReturn checks that a temporary borrowed by a result
// that cannot hold a borrow (a `return`, a closure body, a field assignment)
// is freed, along with a closure's by-value parameters.
func TestTemporariesDroppedOnReturn(t *testing.T) {
	t.Parallel()
	compileLeakCase(t, `struct C { total: usize }

fn mk() -> String { println("mk"); return String::from("abc"); }
fn n(s: str) -> usize { return s.len(); }
fn ret() -> usize { return n(mk().as_str()) + 1; }
fn tail() -> String { String::from(mk().as_str()) }
fn apply(f: fn(String) -> usize) -> usize { f(String::from("hello")) }
fn apply_u(f: fn(usize) -> usize) -> usize { f(3) }

fn main() -> i32 {
    println(ret());
    println(tail());
    println(apply(|s| s.len()));
    println(apply_u(|x| x + n(mk().as_str())));
    let mut c = C { total: 0 };
    c.total = n(mk().as_str());
    println(c.total);
    0
}
`, "mk\n4\nmk\nabc\n5\nmk\n6\nmk\n3\n")
}

// TestAssignedTemporaryBorrowOutlivesBlock: a `str` local declared outside a
// block keeps the borrow of a temporary assigned inside it, so the temporary
// must not be dropped with the block (a use-after-free). It is leaked instead,
// so only memory errors are checked here.
func TestAssignedTemporaryBorrowOutlivesBlock(t *testing.T) {
	t.Parallel()
	compileASanCase(t, `fn mk() -> String { return String::from("abcdef"); }

fn main() -> i32 {
    let mut last: str = "";
    {
        last = mk().as_str();
    }
    println(last);
    let mut i = 0;
    while i < 3 {
        last = mk().as_str();
        i += 1;
    }
    println(last);
    0
}
`, "abcdef\nabcdef\n", "ASAN_OPTIONS=detect_leaks=0")
}

// TestClosureReturnDropsLocals: a `return` inside a closure body leaves the
// closure, so its locals (and any temporary in the returned expression) must be
// dropped on that path, and `return` must not escape into the enclosing
// function.
func TestClosureReturnDropsLocals(t *testing.T) {
	t.Parallel()
	compileLeakCase(t, `fn applys(f: fn(i32) -> String) -> String { f(1) }

fn main() {
    let s = applys(|n| {
        let a = String::from("x");
        if n > 0 { return String::from("early"); }
        a
    });
    println(s.as_str());
    let t = applys(|n| {
        let a = String::from("y");
        if n > 0 { return a; }
        String::from("late")
    });
    println(t.as_str());
}
`, "early\ny\n")
}
