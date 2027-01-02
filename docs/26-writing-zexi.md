# 26. Writing Zexi

This chapter is for people writing programs in Zexi, not for people changing the
compiler. It walks from a first file to a multi-file project with tests, using
only the language and the standard library. Chapters [2](02-language-spec.md)
(the specification), [3](03-memory-model.md) (ownership in depth) and
[7](07-cheatsheet.md) (the cheat-sheet) are the reference; this one is the
guided path.

## 26.1 One file is a program

```zx
fn main() -> i32 {
    println("hello from zexi");
    0
}
```

Run it with `zexic run hello.zx`, compile a binary with `zexic build hello.zx`.
`main` returns `i32`: the process exit status. `println` takes any number of
printable arguments and separates them with a single space.

Two idioms cover most output needs:

```zx
fn main() -> i32 {
    let name = "zexi";
    let n: i64 = 7;
    println("name:", name, "n:", n);          // name: zexi n: 7
    println(f"{name} has {n} bytes");          // an f-string hole is a real expression
    println(f"next is {n + 1}");                // ...not just a name
    0
}
```

## 26.2 Bindings, mutability, and ownership

```zx
fn main() -> i32 {
    let answer = 42;          // immutable
    let mut count = 0;        // `mut` is optional here: count changes below, so it is inferred
    count += 1;
    println(answer, count);
    0
}
```

Every value has exactly one owner. Assigning an owning value (`String`, `Vec`,
`HashMap`, a struct holding one) **moves** it; the source is dead afterwards:

```zx
fn main() -> i32 {
    let a = String::from("hi");
    let b = a;                 // the String moves into b
    println(b);
    // println(a);            // error[E0382]: use of moved value `a`
    0
}
```

Use `clone()` when you want two owners, and borrow (`&value`) when the callee
only needs to read:

```zx
fn length_of(s: &String) -> usize {
    return s.len();
}

fn main() -> i32 {
    let s = String::from("hello");
    let n = length_of(&s);      // borrow: s is still alive
    println(n, s);
    0
}
```

`Copy` types (integers, floats, `bool`, `char`, tuples/enums of them) are copied
instead of moved, so they can be used again freely.

## 26.3 Structs, enums, and `match`

```zx
struct Point { x: i64, y: i64 }

enum Shape {
    Circle(f64),
    Rect { w: f64, h: f64 },
    Empty,
}

fn area(s: Shape) -> f64 {
    match s {
        Shape::Circle(r) => 3.14159 * r * r,
        Shape::Rect { w, h } => w * h,
        Shape::Empty => 0.0,
    }
}

fn main() -> i32 {
    let p = Point { x: 3, y: 4 };
    println(p.x + p.y);
    let shapes: [Shape; 3] = [Shape::Circle(1.0), Shape::Rect { w: 2.0, h: 3.0 }, Shape::Empty];
    let mut i: usize = 0;
    while i < shapes.len() {
        println(area(shapes[i]));
        i += 1;
    }
    0
}
```

`match` must be exhaustive. A `Copy` payload (`f64` above) binds by value; an
owning payload matched through a borrow needs `ref x` / `ref mut x` to name the
borrow explicitly, since it cannot be moved out of a borrow. `_` ignores a
payload you do not need.

## 26.4 Methods

```zx
struct Counter { n: i64 }

impl Counter {
    fn new() -> Counter {
        return Counter { n: 0 };
    }
    fn bump(&mut self) -> i64 {
        self.n += 1;
        return self.n;
    }
    fn peek(&self) -> i64 {
        return self.n;
    }
}

fn main() -> i32 {
    let mut c = Counter::new();
    c.bump();
    c.bump();
    println(c.peek());
    0
}
```

The receiver decides what you can do: `&self` reads, `&mut self` writes, and a
by-value `self` method consumes the value (useful for `into_...` conversions).

## 26.5 Generics

```zx
struct Box<T> { value: T }

fn largest<T>(items: &Vec<T>, less: fn(T, T) -> bool) -> T {
    let mut best = items[0];
    let mut i: usize = 1;
    while i < items.len() {
        if less(best, items[i]) {
            best = items[i];
        }
        i += 1;
    }
    return best;
}

fn main() -> i32 {
    let mut nums: Vec<i64> = Vec::new();
    nums.push(3);
    nums.push(9);
    nums.push(4);
    println(largest(&nums, |a, b| a < b));
    let b = Box { value: 7 };
    println(b.value);
    0
}
```

Type arguments are inferred from the arguments; write `largest::<i64>(...)`
when you want to be explicit. A closure argument is typed from the parameter it
fills (`fn(T, T) -> bool`), so `|a, b| a < b` needs no annotations.

## 26.6 `Option`, `Result`, and `?`

```zx
use strconv;

fn parse_positive(text: str) -> Result<i64, String> {
    match strconv::parse_i64(text) {
        Some(n) => {
            if n <= 0 {
                return Err(f"{text} is not positive");
            }
            return Ok(n);
        },
        None => Err(f"{text} is not a number"),
    }
}

fn doubled(text: str) -> Result<i64, String> {
    let n = parse_positive(text)?;      // `?` returns Err early
    return Ok(n * 2);
}

fn main() -> i32 {
    match doubled("21") {
        Ok(n) => println("ok", n),
        Err(e) => println("err", e),
    }
    match doubled("-1") {
        Ok(n) => println("ok", n),
        Err(e) => println("err", e),
    }
    0
}
```

`unwrap()` is fine in a scratch program and a bad idea in a tool: it panics with
the panic message and exit code 101. `unwrap_or(fallback)` is the quiet form.
`panic("message")` is the explicit one.

## 26.7 Closures and container helpers

```zx
fn main() -> i32 {
    let mut v: Vec<i64> = Vec::new();
    v.push(4);
    v.push(9);
    v.each(|x| println(x));
    println(v.count(|x| x > 5));
    println(v.fold(0, |acc, x| acc + x));

    // A closure that borrows its element works for owning elements too.
    let mut names: Vec<String> = Vec::new();
    names.push(String::from("ada"));
    names.push(String::from("grace"));
    let joined = names.fold(String::from(""), |acc: String, s: &String| {
        acc.push_str(s.as_str(), ",");
        acc
    });
    println(joined);
    0
}
```

The closure parameter type is inferred from the method: `each`/`count`/`any`/
`all` give it the element (or `&T` if you annotate it), `fold` gives it the
accumulator and the element. A closure captures its environment by moving
owning values in and copying scalars.

## 26.8 Splitting a program into files

A Zexi project is a directory with `main.zx` at the root (or `src/main.zx`).
There is no build file: the loader follows what the entry point reaches.

```text
myapp/
├── main.zx
├── report.zx              # a sibling module
└── util/
    ├── mod.zx             # facade: `pub use strings; pub use paths;`
    ├── strings.zx
    └── paths.zx
```

Three forms connect the files:

<!-- fragment -->
```zx
// main.zx
mod report;            // loads report.zx as a scoped module -> report::item
use util;              // loads the util/ folder package -> util::item, or unqualified

fn main() -> i32 {
    println(report::line("done"));
    0
}
```

<!-- fragment -->
```zx
// report.zx
use util;

pub fn line(label: str) -> String {
    let mut s = String::from(label);
    s.push_str(": ", util::strings::join("a", "b"));
    return s;
}
```

<!-- fragment -->
```zx
// util/mod.zx
pub use strings;
pub use paths;
```

Everything is private to its file unless marked `pub`. `use pkg;` also imports
the package's public names unqualified; two packages exporting the same name is
an ambiguity error (`E0659`) that `use pkg as alias;` fixes. Run the project with
`zexic run .` from its directory, or `zexic run myapp`.

An inline module needs no files at all, which makes it handy for a quick split:

```zx
mod util {
    pub fn join(a: str, b: str) -> String {
        let mut s = String::from(a);
        s.push_str("/", b);
        return s;
    }
}

fn main() -> i32 {
    println(util::join("a", "b"));
    0
}
```

```
a/b
```

A folder package can also be used by a single file: `use util;` finds `util/` next
to the importing file. That is how `examples/minidb/` is organized: `main.zx`,
`sql.zx`, `storage.zx`, `raft.zx`, `lincheck.zx`, and a `test.zx` that imports the
same modules.

## 26.9 Threads, channels, and shared state

```zx
use thread;

fn sum_range(lo: i64, hi: i64) -> i64 {
    let mut s: i64 = 0;
    let mut i = lo;
    while i < hi {
        s += i;
        i += 1;
    }
    return s;
}

fn main() -> i32 {
    // Fork-join: spawn a function with arguments, join for its result.
    let a = Thread::spawn2(sum_range, 0, 100);
    let b = Thread::spawn2(sum_range, 100, 200);
    println(a.join() + b.join());

    // A channel carries i64 handles; a worker sends, this thread drains.
    let ch = Chan::new(2);
    let t = Thread::spawn(feed, ch.id());
    let mut total: i64 = 0;
    let mut v: i64 = 0;
    while ch.recv(&mut v) {
        total += v;
    }
    t.join();
    println(total);

    // Atomics for a lock-free counter.
    let counter = Atomic::new(0);
    let h = spawn(bump, counter.id());
    join(h);
    println(counter.get());
    0
}

fn feed(ch: i64) -> i64 {
    chan_send(ch, 10);
    chan_send(ch, 20);
    chan_close(ch);
    return 0;
}

fn bump(counter: i64) -> i64 {
    atomic_add(counter, 1);
    return 0;
}
```

What crosses a thread boundary must be `Send`: plain scalars, or handles
(`i64`) into the runtime. Owning values (`String`, `Vec`, maps), borrows, and
stored function values are rejected with `E0700`. For richer shared state, wrap
it in `Shared<Mutex<T>>` from `thread` and `sync` (see
[§11](11-concurrency.md) and [§21](21-typed-sync.md)).

## 26.10 Calling C

```zx
#[link("m")]
extern "C" fn sqrt(x: f64) -> f64;

fn main() -> i32 {
    println(sqrt(9.0));
    0
}
```

`extern "C"` declares the function, `#[link("m")]` adds `-lm`, and
`#[include("header.h")]` is available when the C needs a header. A `c """…"""`
block embeds C in the same translation unit when no existing library has what
you need. Chapter [9](09-c-bridge.md) covers the details; chapter
[17](17-extending.md) covers building a whole library this way.

## 26.11 Testing a Zexi program

Zexi has no separate test framework: a test is a Zexi program that checks
things and exits non-zero when one fails. The pattern used by
`examples/minidb/test.zx`:

```zx
fn expect(ok: bool, what: str, n: &mut i64) {
    if ok {
        *n += 1;
        return;
    }
    panic(what);           // exits 101 with the message
}

fn test_parser(n: &mut i64) {
    expect(1 + 1 == 2, "arithmetic", n);
    expect("abc".len() == 3, "string length", n);
}

fn main() -> i32 {
    let mut n: i64 = 0;
    test_parser(&mut n);
    println("tests:", n, "passed");
    0
}
```

```
tests: 2 passed
```

Why this shape:

- `panic(msg)` prints `zexi panic: msg` and exits 101, so any runner (a shell
  script, CI, or a Go test) sees a failure without parsing output.
- Counting passed checks and printing the total means a suite that silently
  stops running tests is caught too: the expected total is asserted by the
  runner.
- Each `test_*` function takes `&mut i64` for the counter and is called from
  `main`, so tests are ordinary code with no registration machinery.

Run it with `zexic run examples/minidb/test.zx`. If the file sits in a project
folder, its sibling modules (`use sql;`) resolve next to it. To make it part of
`go test ./...`, add it to `TestRunPrograms` in `internal/driver/driver_test.go`
with the exact expected output.

## 26.12 A debugging workflow

1. **Shrink the program.** Most bugs reproduce in a few dozen lines; keep the
   struct, the method, and the one call that misbehaves.
2. **Read the diagnostic.** Codes are stable (`E0382` moved value, `E0308`
   mismatched types, `E0277` missing capability, `E0507` move out of a borrow,
   `E0601` no `main`, `E9002` the C step failed). `E9002` includes the C
   compiler's own message.
3. **Print the state.** `println` accepts structs, enums, options, vectors and
   maps, so `println("state:", node)` is usually faster than a debugger.
4. **Check the generated C** with `zexic emit prog.zx > prog.c` when a runtime
   value looks wrong; the C is readable and the bug is often a missing move or
   a temporary that died too early.
5. **Sanitizer the program** with `scripts/leaks.sh prog.zx` (AddressSanitizer +
   LeakSanitizer) and `scripts/ubsan.sh prog.zx` (undefined behaviour) when the
   answer is wrong in a way that smells like a lifetime bug.
6. **Keep the reproduction.** Turn it into a `test_*` check, or an entry in the
   Go test that covers the compiler feature, before you fix it.

## 26.13 Where to go next

- [§7 Cheat-sheet](07-cheatsheet.md) for syntax you half-remember.
- [§10 Standard-library recipes](10-stdlib-recipes.md) for everyday tasks.
- [§16 Standard library reference](16-stdlib-reference.md) for the exact
  functions.
- `examples/` in the repository for complete programs: `calculator.zx` (a
  parser), `audit.zx` (a tool), `minidb/` (a multi-file project with a test
  suite), `zxutils/` (a multi-tool binary).
