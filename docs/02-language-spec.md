# 2. Language Specification (draft v0.1)

This is the *normative-shaped* spec for the M0 language. Features tagged
**M1/M2** are designed here; the lightweight source loader described in §2.8
supports qualified, `pub`-checked module paths on top of a still-flat merged
program namespace.

## 2.1 Lexical structure

- **Encoding:** UTF-8 source; identifiers are ASCII for M0.
- **Line comments:** `// ...` and `# ...` (a `#` that opens an attribute,
  `#[...]`, is not a comment; this also makes `#!/usr/bin/env zexi`
  shebang lines work).
- **Block comments:** `/* ... */`, nesting.
- **Doc comments:** `///` (attached to the following item).
- **Statement termination:** a statement ends at `;` *or* at a newline.
  Two statements on one line still need `;` between them; an expression
  continues across a newline wherever an operator or opener follows, as
  before. Semicolons are therefore always safe and never required at a
  line end.
- **Identifiers:** `[A-Za-z_][A-Za-z0-9_]*`.
- **Types** are identifiers; there is no separate type namespace.

### Literals

| Form | Examples |
| --- | --- |
| Decimal int | `0`, `42`, `1_000` |
| Hex / binary / octal | `0xFF`, `0b1010`, `0o755` |
| Float | `3.14`, `1e9`, `2.5e-3` |
| Byte | `b'A'`, `b'\n'` |
| Char (a Unicode scalar) | `'A'`, `'\u{1F600}'` |
| String (UTF-8, immutable) | `"hi\n"`, `"élan"` |
| Interpolated string (`String`) | `f"hi {name}, {n + 1} pts"` (`{{`/`}}` are literal braces; a hole may contain nested literals and braces: `f"{"inner"}"`) |
| Raw string (no escapes) | `r"C:\path"`, `r#"say "hi""#`, `r##"a #" b"##` |
| Triple-quoted raw string | `"""a "quoted" line\nand a second one"""` — the spelling to use for C, HTML, or SQL |
| Boolean | `true`, `false` |
| Unit/void | `()` |

Integer literals are **untyped** until inference; they default to `i32` and may
also adopt a float context. There are no implicit numeric conversions (see 2.4).

### Keywords

```
as      break   const   continue  defer   else    elif    enum    extern
false   fn      for     if        impl    import  in      let     loop
match   mod     mut     pub       ref     return  struct  true    type
unsafe  until   use     while   i8 i16 i32 i64 isize u8 u16 u32 u64 usize f32 f64
bool    char    str     never
```

### Operators & punctuation

```
+ - * / %            == != < <= > >=      && || !
& | ^ << >>          = += -= *= /= %= &= |= ^= <<= >>=
( ) { } [ ]          . :: , ; : -> =>     .. ..=   ? @ _ 
```

Precedence (tightest → loosest): unary (`- ! & *`) → `as` → `* / %` →
`+ -` → `<< >>` → `&` → `^` → `|` → `.. ..=` → comparisons → `&&` → `||` →
`=` (right-assoc). `?` binds tighter than unary postfix on an expression.

Shift operators are integers-only (`f64 << 2` is `E0308`), and the shift count
must lie in `0..width`: a constant outside the type's width is `E0073`, and a
runtime count outside it panics (see `03-memory-model.md` §3.6).

## 2.2 Grammar (EBNF, selected)

```ebnf
program     = { item } ;

item        = fn_item | struct_item | enum_item | const_item
            | mod_item | use_item | import_item | impl_item | type_item ;

fn_item     = [ "pub" ] [ "unsafe" ] "fn" ident [ generics ]
              "(" [ params ] ")" [ "->" type ] ( block | ";" ) ;
params      = param { "," param } [ "," "..." ] ;   // `...` only in extern fn
param       = [ "mut" ] ident ":" type ;
generics    = "<" generic { "," generic } ">" ;
generic     = ident [ ":" bound { "+" bound } ] ;

struct_item = [ "pub" ] "struct" ident [ generics ] struct_body ;
struct_body = "{" [ field { "," field } ] "}" | "(" types ")" | ";" ;
field       = [ "pub" ] ident ":" type ;

enum_item   = [ "pub" ] "enum" ident [ generics ] "{" variant { "," variant } "}" ;
variant     = ident [ "(" types ")" ] | ident "{" fields "}" ;

const_item  = [ "pub" ] "const" ident [ ":" type ] "=" expr ";" ;
type_item   = [ "pub" ] "type" ident [ generics ] "=" type ";" ;
mod_item    = [ "pub" ] "mod" ident ( ";" | "{" { item } "}" ) ;
use_item    = "use" ( path | string ) [ "as" ident ] ";" ;
import_item = "import" ( import_path | string ) [ "as" ident ] ";" ;
import_path = ident { ( "." | "::" ) ident } ;
impl_item   = "impl" [ generics ] type [ "for" type ] "{" { fn_item } "}" ;

block       = "{" { stmt } [ expr ] "}" ;
stmt        = let_stmt | defer_stmt | item | expr [ ";" ] ;
let_stmt    = "let" "mut"? pattern [ ":" type ] [ "=" expr ] ";" ;
defer_stmt  = "defer" expr ";" ;

expr        = assign ;
assign      = logic_or [ ( "=" | op="=" ) expr ] ;
logic_or    = logic_and { "||" logic_and } ;
logic_and   = equality { "&&" equality } ;
equality    = compare { ( "==" | "!=" ) compare } ;
compare     = bitor  { ( "<" | "<=" | ">" | ">=" ) bitor } ;
bitor       = bitxor { "|" bitxor } ;
bitxor      = bitand { "^" bitand } ;
bitand      = shift  { "&" shift } ;
shift       = range  { ( "<<" | ">>" ) range } ;
range       = additive [ ( ".." | "..=" ) additive ] ;
additive    = multiplicative { ( "+" | "-" ) multiplicative } ;
multiplicative = cast { ( "*" | "/" | "%" ) cast } ;
cast        = unary { "as" type } ;
unary       = ( "-" | "!" | "&" | "&mut" | "*" ) unary | postfix ;
postfix     = primary { "." ident
                      | "." ident "(" [ args ] ")"
                      | "[" expr "]"
                      | "(" [ args ] ")"
                      | "?" } ;
primary     = literal | ident | path
            | "(" [ expr { "," expr } ] ")"
            | "[" [ expr { "," expr } ] "]"
            | "{" block } | "if" if_expr | "match" match_expr
            | "loop" block | "while" expr block | "while" "let" pattern "=" expr block
            | "until" expr block | "for" pattern "in" expr block
            | "return" [ expr ] | "break" [ expr ] | "continue"
            | "unsafe" block
            | path struct_lit ;
if_expr     = "if" expr block { "elif" expr block } [ "else" ( if_expr | block ) ]
            | "if" "let" pattern "=" expr block [ "else" ( if_expr | block ) ] ;
pattern     = single_pat { "|" single_pat } ;
single_pat  = "_" | "ref"? "mut"? ident | path [ "(" patterns ")" | "{" field_pats "}" ]
            | literal | "-" number | literal ( ".." | "..=" ) literal ;
struct_lit  = "{" [ field_init { "," field_init } ] "}" ;
path        = ident { "::" ident } ;
```

Statements and the final expression of a block are distinguished the same way
as in Rust: a block's value is its trailing expression, and `;` discards it.

## 2.3 Types

### Primitives

```
bool                1 byte, values true/false (no implicit bool<->int)
i8 i16 i32 i64      signed integers
u8 u16 u32 u64      unsigned integers
isize usize         pointer-width integers
f32 f64             IEEE-754
char                one Unicode scalar value (32-bit), not a byte
never               the type of `return`/`panic`; coerces to anything
```

### Composites

<!-- fragment -->
```zexi
[T; N]        fixed array, N a compile-time constant
[T]           slice: (pointer, len) fat pointer, bounds-checked
&[T] &mut [T] borrowed slice
(T, U, ...)   tuple; () is the unit type
str           immutable borrowed text (a C-ABI `const char *`, NUL-terminated;
              `str::as_bytes()` yields a `[u8]` view with an explicit length)
*T *mut T     raw pointer (no `unsafe` block exists; it is created only by an
              explicit `as` cast and exists to cross into C)
&T &mut T     shared / exclusive references
fn(A, B) -> R function pointer
```

### User-defined

- `struct` — product type, C-compatible layout by default (`#[repr(C)]` in M1/M2).
- `enum` — **tagged union**; a discriminant plus the largest variant payload.
  Variants may own resources (`Some(String::from("x"))`). `Option<T>` and
  `Result<T,E>` are predeclared generic enums, so they need no import; they
  have no compiler magic beyond being always in scope.
- `impl` — inherent and trait methods. A function declared without a `self`
  parameter is an *associated function*, called as `Type::name(args)` (for
  example `Point::new(1, 2)`); one with `self` is called on a value
  (`p.len()`, `p.shift(1.0, 2.0)`).

### Heap types

The only heap type implemented today is **`String`**: an owning, growable UTF-8
buffer. It is *not* `Copy` — it owns heap memory and is freed by its destructor.

```zexi
let mut s = String::from("hello");
s.push_str(", world");
s.push('!');
println(s.len());
println(s.as_str());     // borrows a `str` (valid while `s` lives)
let t = s.clone();       // independent deep copy
```

| method | signature | notes |
| --- | --- | --- |
| `String::new()` | `-> String` | empty |
| `String::from(str)` | `-> String` | allocates and copies |
| `String::with_capacity(usize)` | `-> String` | pre-sized buffer |
| `len(&self)` | `-> usize` | byte length |
| `is_empty(&self)` | `-> bool` | |
| `as_str(&self)` | `-> str` | borrowed view |
| `clone(&self)` | `-> String` | deep copy |
| `clear(&mut self)` | | truncate to empty |
| `push(&mut self, char)` | | append one code point (UTF-8) |
| `push_str(&mut self, str, ...)` | | append one or more string slices, in order |
| `push_byte(&mut self, u8)` | | append one raw byte (no UTF-8 encoding) |
| `push_bytes(&mut self, &[u8])` | | append a whole byte slice |
| `as_bytes(&self)` | `-> &[u8]` | borrow the contents as a byte slice |

`str` is still C-ABI-shaped (`const char *`, NUL-terminated) at the FFI
boundary. `str::as_bytes()` borrows its length via `strlen`, so the slice API
works over literals and borrowed text without a copy.

### Borrowed slices

`[T]` is a `(pointer, length)` view. `&[T]` and `&mut [T]` denote the same
two-word value: a slice is `Copy`, so borrowing one adds no indirection, and an
extern `"C"` function may take one directly.

```zexi
fn sum(buf: &[u8]) -> u32 {
    let mut total: u32 = 0;
    for b in buf {
        total += b as u32;
    }
    total
}

fn main() {
    let mut a: [u8; 4] = [1, 2, 3, 4];
    println(sum(&a));          // 10: &[u8; 4] unsizes to &[u8]
    println(sum(&a[1..3]));    // 5: a borrowed sub-slice, no copy
    a[0] = 10;                 // slices index and assign like arrays
    println(sum(&a));          // 19
}
```

Sub-slicing `a[lo..hi]` (or `a[lo:hi]`) yields a borrowed `[T]`; either bound
may be omitted. Indexing is bounds-checked at run time, and `for b in slice`
yields each element by value.

Owning values compose: a `struct`, `enum` variant, or array containing a
`String` is itself an owning type and gets a generated destructor, so dropping
it drops each field/element/variant payload. `Vec<T>` follows the same rule;
`Box<T>` is not implemented yet.

`+` concatenates any mix of `str` and `String`, allocating a fresh `String`. A
number, `bool`, or `char` operand is rendered as text first, so labels are easy
to build without a helper (`"count: " + n`, `s += n`). `println`/`print` accept
any number of printable values and separate them with a single space.

### Generics (M1)

Generics are **monomorphized**: each concrete instantiation becomes its own
function or type in the generated C; no vtable or boxing is involved. Type
arguments are inferred from arguments and the expected type, or written
explicitly with a turbofish.

```zexi
fn id<T>(x: T) -> T { x }

struct Pair<A, B> { first: A, second: B }

impl<A, B> Pair<A, B> {
    fn swap(&self) -> Pair<B, A> {
        Pair { first: self.second, second: self.first }
    }
}

enum Maybe<T> { Just(T), Nothing }

let p = Pair { first: 1, second: "one" };
let q = p.swap();               // Pair<str, i32>
let n = id::<i64>(7);           // explicit turbofish
let m: Maybe<i64> = Maybe::Just(3);
```

Type parameters are currently **unconstrained**: there are no trait bounds
(`fn max<T: Ord>(..)` reports `E0900`), no `dyn Trait`, and no associated
types or const generics. Explicit arguments may appear on calls and types
(`id::<i64>`, `Pair::<i32, str>`).

`Option<T>` and `Result<T, E>` are predeclared generic enums with variants
`Some(T)`/`None` and `Ok(T)`/`Err(E)`. The variant names may be written bare
(`Ok(n)`, `None`) when the expected type makes the enum unambiguous.

Both enums have a fixed set of **builtin methods**. They are not `impl` methods
(the prelude enums are compiler templates and cannot be extended), but they are
specified by their desugaring, so their move and evaluation semantics are the
same as an explicit `match`:

| Method | Type | Desugaring | Receiver |
| --- | --- | --- | --- |
| `r.unwrap()` | `T` | `match r { Err(_) => panic(..), Ok(v) => v }` | moved |
| `r.expect(msg)` | `T` | same, with `panic(msg)` as the failing arm | moved |
| `r.unwrap_or(d)` | `T` | failing arm evaluates `d` | moved |
| `r.is_ok()` | `bool` | discriminant test | borrowed |
| `r.is_err()` | `bool` | discriminant test | borrowed |
| `o.is_some()` | `bool` | discriminant test | borrowed |
| `o.is_none()` | `bool` | discriminant test | borrowed |

The extractors consume their receiver, so unwrapping twice is `E0382`; the tag
tests only read, so testing and then unwrapping is legal. Asking an `Option` for
`is_ok`, a `Result` for `is_some`, or passing `unwrap_or` a value of the wrong
type is an error (`E0599`/`E0308`), never a silently wrong answer. A unit payload
(`Result<(), E>`) unwraps to `()`.

## 2.4 Type system rules

- **Static, strong, nominal** for structs/enums; `dyn Trait` is structural.
- **Inference:** bidirectional (like Rust). A function's parameter types are
  always written. Its return type may be omitted when the function is not
  generic and is not `main`: the return type is then the type of the body's
  tail expression, or `()` when there is none (see "Return types" below). A
  function that calls itself, directly or through others, must write `-> T`
  (E0282). Un-annotated integer literals default `i32`,
  but wherever the expected type is known — a `let` annotation, a function's
  return type, an `if`/`match` branch in such a position, a call argument — an
  integer literal adopts it (`fn f() -> i64 { 5 }` and
  `let x: u8 = 1;` both work).
- **No implicit conversions**, including `i32 -> i64` and `bool -> int`. Use
  `as` for primitive casts; `as` between numeric types is the only implicit-ish
  operation and is explicit. An *untyped* integer literal, however, may be used
  where a float is expected (`let x: f64 = 1`, `f(2)` for an `f64` parameter) —
  literal typing, not a conversion. The other convenience is `+`/`+=` on a
  string, where a number, `bool`, or `char` operand is rendered as text
  (`"n = " + n`); this formats the value, it does not convert its type.
  Pointer/`unsafe` casts live in `unsafe`.
- **Coercions are limited to:** `&mut T -> &T`, `[T; N] -> [T]`,
  `T -> dyn Trait`, `never -> T`, and unsizing arrays to slices.
- **Exhaustiveness:** `match` over an `enum` must be exhaustive.
- **Mutability:** `mut` is optional. A `let` binding is mutable when the rest of
  its block assigns to it, to a field or element reachable from it, takes `&mut`
  of it, or calls a method on it; `let mut` states the same thing explicitly.
  The compiler infers this from the block, so it never rejects a `let` for
  lacking `mut`. Mutation through a shared `&T` or a `&self` receiver is still
  an error (E0596), because that reference's type forbids it.
- **Null:** there is no null pointer value in safe code. Absence is `Option<T>`.
  A `*T` cannot be dereferenced from Zexi at all — it is produced by `as` and
  consumed by `extern "C"` calls and `c` bodies, so the C side is where the
  type is checked.

### Casts

`as` converts between numeric types, to and from `char`, and to and from raw
pointers:

| Cast | Rule |
| --- | --- |
| numeric ↔ numeric, numeric ↔ `char` | truncating/saturating as usual; no implicit conversion exists |
| `&T` / `&mut T` → `*T` | the pointee must match (`&i64 as *u8` is `E0308`) |
| `&[T; N]` / `&mut [T; N]` → `*T` | an array borrow decays to its first element, as in C |
| `&[T]` → `*T` | rejected: a slice is a pointer *and* a length, so cast `&xs[i]` instead |
| `str` → `*u8` | the string's byte pointer |
| `*T` ↔ integer | an address as a number, for handles and log lines |

Nothing else casts: strings, structs, and enums are not reinterpreted by `as`.

A float-to-integer cast is checked at run time: the truncated value must fit the
integer type, or the program panics instead of running into C's undefined
behaviour (NaN and the infinities do not fit). A narrowing `f64 as f32` cast is
likewise checked when a finite value is outside `f32`'s range; infinities and
NaN are representable and pass through. An integer-to-float cast rounds, and an
integer-to-integer cast truncates, both as C defines them.

### Checked operations and undefined behaviour

Safe Zexi code does not reach a C operation whose result is undefined. The
compiler chooses a defined lowering, or inserts a check that panics:

| Operation | Lowering |
| --- | --- |
| `+ - *` and unary `-` on signed integers | checked in debug builds (panic on overflow); release builds wrap in two's complement, as `-fwrapv` defines |
| `/` and `%` | divisor zero and the signed `min / -1` case panic in every profile |
| `<<` / `>>` / `<<=` / `>>=` | count must be `0..width`; a constant count outside it is a compile error (`E0073`), a run-time count is checked and panics. A left shift wraps in the unsigned domain, and a signed right shift is an arithmetic shift spelled out rather than left to the implementation |
| bitwise operators and their compound forms | integer operands only (`E0308`); no floating-point bitwise operation exists |
| array / slice index | bounds-checked always (`E`-free at compile time, panic at run time) |
| float → integer `as` cast | checked, as described above |
| `f64 → f32` `as` cast | checked for a finite value outside `f32`'s range; `inf`/NaN pass |

Raw pointers (`*T`) are the deliberate exception: they are produced only by an
explicit `as` cast and consumed by C, and Zexi does not dereference them, so the
safety argument stops at the FFI boundary rather than silently continuing.

### Reading through a borrow

A `&T` behaves like the value it points at in the two places that matter for
iteration and for `&self` methods: method calls resolve on the pointee, and a
comparison reads through the borrow (`n > 7` for `n: &i64`, `s == "b"` for
`s: &String`). Printing a `&T` prints the value. Nothing else is implicit: an
assignment to a borrow is an error, and comparing two references compares the
values they point at, never their addresses.

## 2.5 Control flow & expressions

Everything except declarations is an expression.

```zexi
fn classify(n: i64) -> str {
    if n < 0 { "negative" }
    else if n == 0 { "zero" }
    else { "positive" }
}

fn abs(n: i64) -> i64 {
    match n {
        0 => 0,
        x if x < 0 => -x,   // pattern + guard
        x => x,
    }
}
```

Loops: `loop { }` (infinite), `while cond { }`, `until cond { }` (loops while
the condition is false), and `for pat in iter { }` over an integer range
(`1..4`), an array, a slice, a `Vec`, or a shared borrow of an array or `Vec`.
Iterating a value yields each element by value (so the element must be `Copy`);
`for s in &v` and `for s in &arr` bind `&T` to the live element instead, which
is how an owning element type is visited without moving it. A plain slice value
is already a shared borrow, so `for b in slice` keeps yielding `T`.
`break`/`continue` behave as expected. As with every bound borrow today, the
checker does not track the borrow across the loop body: pushing to, clearing, or
reassigning the collection while iterating it can invalidate the element
reference, so index the collection instead when the body must mutate it. A `loop` may yield
a value with `break <expr>`, and the loop expression then has the type of that
value (`while`/`until`/`for` always evaluate to `()`).

`elif` is sugar for `else if`. `if let pat = expr { .. } else { .. }` and
`while let pat = expr { .. }` are sugar over `match`: the block runs when the
pattern matches; `while let` re-evaluates `expr` each iteration and stops at
the first non-match. Patterns in `match` arms and `let`-patterns may be
combined with `|` (or-patterns, whose alternatives may not bind variables),
may be inclusive/exclusive ranges over integer or `char` literals
(`1..=9`, `'a'..'z'`; an empty range is an error), and a binding may be marked
`mut` (`Step::More(mut v)`) or borrow its value with `ref` (`Step::More(ref v)`,
`ref mut v` through an exclusive path), which is how an owning payload is read
out of a match on a borrowed scrutinee.

`defer expr;` evaluates `expr` when the enclosing block scope exits — by
falling off the end or via `return`/`break`/`continue` — in LIFO order per
scope, before that scope's locals are dropped. The expression is evaluated at
exit time, so it observes the locals' final values; `return`/`break`/
`continue` inside a deferred expression are rejected.

`type Name = Ty;` declares a type alias. An alias is transparent — it is the
same type as `Ty` everywhere (including in `impl` targets and array lengths),
may name another alias, and may not be cyclic. A tuple struct
`struct Pair(i32, i32);` is constructed with call syntax, `Pair(1, 2)`, and
its fields are read as `.0`, `.1`, and so on. Constants may refer to constants
declared later in the same file. A `char` literal holds exactly one Unicode
scalar value; `''` and `'ab'` are errors.

Parameters may declare **default values** (`fn area(w: i64, h: i64 = 10)`):
only trailing parameters may have them, and the default must be a constant
expression. Calls may omit defaulted arguments and may pass any argument
**by name** (`area(h = 4, w = 2)`), in any order, for functions and methods;
an unknown name (E0061), a duplicated argument (E0062), or a missing
required argument (E0061) is an error.

**Return types.** Write `-> T` for any function that uses `return` with a
value. Without `->`, a function's return type is the type of its tail
expression (`fn square(n: i64) { n * n }` returns `i64`). A body with no tail
returns `()`, and so does `main` when it has no `->`. Inside a function without
`->`, `return value` is E0308, and a bare `return;` is allowed only when the
tail is `()`. Generic functions keep the rule that an omitted return type means
`()`. Callers are checked after the callee's type is known, so declaration
order does not matter. An interpolated string `f"...{expr}..."` evaluates to
an owning `String`; interpolated values are borrowed (never moved) and must
be printable (numbers, `bool`, `char`, `str`, `String`). A hole holds a full
expression, so it may contain its own string or char literal, its own braces,
or another interpolation — the scanner matches the inner quoting and bracket
depth, and only a quote outside every hole ends the literal:

```zexi
fn main() {
    let n = 3;
    println(f"nested {"quoted"} works");
    println(f"{ if n > 3 { "long" } else { "short" } }");
    println(f"char {'}'} inside a hole");
}
```

```
nested quoted works
short
char } inside a hole
```

<!-- fragment -->
```zexi
let first = loop {
    if xs[i] > 100 { break xs[i]; }
    i += 1;
    if i == len(xs) { break 0; }
};
```

## 2.6 Ownership (summary — see docs/03)

<!-- fragment -->
```zexi
fn main() {
    let s = String::from("hello");   // s owns heap memory
    consume(s);                      // move; s is now unusable
    // println(s) would be a compile error: use of moved value

    let p = Pair { first: 1, second: String::from("x") };
    let q = Pair { first: p.second, second: p.first };  // field-by-field move: legal
    println(q.first, q.second);
    // println(p.first) would be a compile error: that field was moved out

    let mut v = Vec::new();          // (M1; today the owning type is String)
    v.push(1);
    let r = &v[0];                   // shared borrow
    // v.push(2) would be a compile error while r is live
    println(r);
}
```

Rules:

- Values have a single owner. Assignment/parameter-passing **moves** non-`Copy`
  values. Moves are tracked **per field**, not per variable, so a struct can be
  dismantled piece by piece — `Pair { first: self.second, second: self.first }`
  is the swap every `impl` needs, and `Buffer { data: self.data, .. }` is how
  `into_parts` is written. Reading a field whose sibling was moved stays legal;
  reading the moved field, moving it twice, or reading/moving the whole value
  once any field is gone is `E0382`.
- `Copy` types are copied, not moved. Primitives, references, pointers, and
  function values are `Copy`; arrays/tuples are `Copy` when their components
  are. A `fn` value is the one `Copy` type that also needs `Drop`: its closure
  record is reference-counted, so copying it retains a reference and dropping
  it releases one. **Structs and enums are move-only by default** and opt into
  copying with `#[copy]` (all fields must then be `Copy`), mirroring Rust's
  `derive(Copy)`.
- **Destruction (`Drop`) is deterministic.** A destructor runs for every live
  local at the end of its scope, on early `return`/`break`/`continue`, and
  before an overwritten value. A move transfers ownership and empties the
  source, so the moved-out value is never freed twice. Destructors for a
  `struct`/array recurse into their fields/elements.
- `&T` / `&mut T` borrows must satisfy: any number of `&T`, **or** exactly one
  `&mut T`; a borrow cannot outlive its referent. *(Target rule; today the
  checker validates moves/use-after-move but does not yet track borrow
  lifetimes — bound aliases are not checked, and non-lexical lifetimes arrive in
  M1.)*

### Implemented today vs. target

| Aspect | Implemented (M0) | Target (M1/M2) |
| --- | --- | --- |
| Moves | yes; use-after-move = `E0382`; conditional and per-field (partial) moves tracked | full flow-sensitive reinitialization analysis |
| Drop | yes for `String`, and for `struct`/array values that contain one | user-defined `Drop`, drop flags, drop elision |
| Heap types | `String`, `Vec<T>`, `HashMap<K, V>` | `Box<T>`, user-defined collections |
| Enum payloads | owning payloads work: a match through a borrow binds in place (`ref`), and by-value matching moves the payload with generated drop glue | user-defined `Drop`, drop flags |
| Borrows | `&`/`&mut self` param passing; an intra-function borrow checker rejects returning a reference to a local (`E0515`), storing one where it outlives its lender (`E0597`), and writing to a local while a reference into it is still read (`E0499`); a loan ends at its holder's last use | full NLL borrow checker with lifetimes, and borrows that cross function boundaries |
| Slices | `[T]` / `&[T]` / `&mut [T]` as a `(ptr, len)` value; `a[lo..hi]`, `len`, indexing, and `for x in slice`; `&[T; N]` and `&Vec<T>` both unsize to `&[T]` | explicit lifetimes; unsizing from `String` without a method call |
| Borrowed iteration | `for s in &v` / `for s in &arr` binds `&T` to each live element, so an owning element type is visited without a copy or move; mutable (`&mut`) iteration is rejected with `E0900` | a borrow-checked iterator protocol; `for s in &mut v` |

## 2.7 Error handling

No exceptions. Two mechanisms:

1. **`Result<T, E>` + the `?` operator** for recoverable errors:

   ```zexi
   fn read_cfg() -> Result<Config, IoError> {
       let text = fs::read_to_string("cfg.toml")?;   // early-returns Err
       Ok(parse(text)?)
   }
   ```

   `e?` is ordinary match-based control flow: it yields the `Ok` payload and
   returns the `Err` case from the enclosing function. The function must return
   a `Result` whose error type matches (`E0277`/`E0308` otherwise). The same
   operator works on `Option<T>` (yielding `Some`'s payload and returning
   `None`) inside a function that returns `Option`.

2. **`panic(msg)`** for unrecoverable bugs; unwinds are **not** supported in M0 —
   a panic aborts (or calls a user hook), keeping the binary small and behavior
   predictable. Bounds-check failures and integer-overflow checks (debug) panic.
   `panic` has type `never`, so it may stand where a value of any type is
   expected — typically the arm of a `match` that cannot return. It writes
   `zexi panic: <msg>` to standard error and exits with status **101**; the
   argument is optional (`panic()` reports `panic`) and may be any printable
   value.

## 2.8 Modules & packages

The loader supports **scoped, path-qualified access** on top of the flat M1
preview:

- A **file** can be loaded as a module. `mod foo;` finds `foo.zx` or
  `foo/mod.zx` relative to its declaring file. `mod foo { ... }` is accepted
  for inline organization. Both create a `foo::` qualifier.
- `use` imports a whole library file at compile time. `use "path.zx";` loads a
  relative file; `use a::b;` loads `a/b.zx`, searched next to the importing
  file, then in a `lib/` folder beside it, then in the embedded standard
  library (`use std::math;` also works).
- `import` is an equivalent Python-shaped spelling. It additionally accepts
  dots: `import http.server;` selects the high-level HTTP module and
  `import io.fs;` selects the file helpers. `::` is accepted there too.
- **`as` binds the module to a qualifier**: `import math as m;` makes
  `m::sqrt(2.0)` valid. Without `as`, the last path segment is the qualifier
  (`import http.server;` → `server::Router`), and the full path is accepted too
  (`http::server::Router`).
- **Qualified paths are real lookups**: `alias::fn(..)`,
  `mod::Type { .. }`, `pkg::Type::new(..)`, `mod::Enum::Variant`, and
  `mod::Type` in type position all resolve against the target module's
  declarations, and `pub` is enforced (**E0603** for a private item, **E0412**
  for a missing one, **E0433** for using a module as a value).
- Imports are transitive, every file is loaded once, and cycles are harmless.

**Projects (convention only, no manifest).** The compiler accepts a directory as
well as a file. For a directory, `main.zx` is tried first, then `src/main.zx`;
the **project root** is that directory (for `zexic run src/main.zx`, the root is
the directory above `src`). Named imports (`use foo;`, `use a::b;`, `mod foo;`)
are searched in this order: the importing file's directory, its `lib/` folder,
the project root, the root's `lib/` folder, then the embedded standard library.
If a lookup names a **directory** instead of a file, the whole folder is loaded
as one package: every `.zx` file in it (except `main.zx` and `_`-prefixed files)
is compiled in, and its public names are reachable through the package
qualifier. So a project can be `main.zx` plus a handful of files, or a tree of
folders, and `zexic run .` compiles the entry and everything it links to.
`--root=<dir>` overrides the discovered root.

The preview remains **flat underneath**: items are still merged into one
program namespace, so plain imports continue to expose their names unqualified
(this keeps existing code working and means `pub` is not yet enforced for
*unqualified* access). Name collisions between two loaded modules are still
errors, and there are no re-exports, glob imports, or package metadata yet.
Full isolation — per-module namespaces that make unqualified cross-module
access respect `pub` — is the remaining M1 work. An unresolvable
import/module is E9022/E9023.

Files may also be passed directly on the command line, as before.

## 2.9 Attributes and native code

`#[...]` annotate items: `#[repr(C)]`, `#[inline]`, `#[inline(never)]`,
`#[no_mangle]`, `#[cold]`, `#[packed]`, `#[export]`, `#[deprecated]`,
`#[align(N)]`, `#[link("name")]`. Attributes are declarations to the compiler,
not user-extensible macros.

Two items let a module reach outside the language:

- `extern "C" fn name(..) -> T;` declares a C function to call; the parameter
  list may end with `...` for a variadic C function (printf-shaped), in which
  case extra call arguments are passed through with C's default promotions.
- `c """ ... """` compiles a block of C with the program. The block is appended to
  the generated translation unit, so it can use the runtime types and call
  `#[no_mangle]` functions. The same form as the **entire body of a function**
  writes that function in C, with its parameters in scope under their source
  names and carrying their Zexi C types (`&[T]` is `{ T *ptr; size_t len; }`,
  `&mut T` is `T *`, `str` is `const char *`); see `17-extending.md` §17.3b. It
  is rejected (`E0540`) unless it is the whole body, every parameter and the
  result are free of drop glue (a `fn(..)` value is allowed: the C body owns the
  retained reference and must call `zx_clo_release(name)` before returning),
  the parameter names are C identifiers, and the function is not `main`.

`#[link("m")]` on either item adds `-lname` to the link step (`"pthread"` also
adds `-pthread`). Together they are how a library adds native code without a
change to the compiler; the standard library's C is shipped entirely this way — see [`17-extending.md`](17-extending.md).

## 2.10 Standard library scope (M0)

Deliberately tiny — a "core" that is largely in-language:

- `core`: primitive ops, `Option`, `Result`, `Iterator`, `Clone`, `Copy`,
  `Drop`, `Ord`/`PartialOrd`, `Eq`, formatting traits.
- `alloc` (opt-in): `Box`, `Vec`, `String`, arenas, `GlobalAlloc`.
- `os`/`sys` (opt-in): file, socket, process, time — thin libc or syscall
  wrappers, only linked when used.

The shipped standard library is embedded source modules: `io`, `fs`, `fmt`,
`codec`, `math`, `text`, `regex`, `random`, `sys`/`os`, `net`, `http`, `thread`,
`json`, `html`, and `web`. For example, `import text.regex;` selects the small POSIX-ERE facade,
`import os;` selects local environment/path/process helpers, `use fmt;` selects
pure-Zexi number/value formatting, `use codec;` selects hex/base64 and
checksums, and `use thread;` selects the pthread concurrency preview (threads,
`i64` channels, `i64` atomics; see [`11-concurrency.md`](11-concurrency.md)).
A module that needs C carries it inline in its own `.zx` file, so it is linked
only if that module is selected.

No `std` is linked by default; `#![no_std]` is the default rather than an
opt-in, which is a key part of hitting the binary-size target.
