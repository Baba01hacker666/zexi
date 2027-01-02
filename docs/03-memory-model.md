# 3. Memory Model

Zexi's memory-safety story is the reason it exists. This chapter is the design
contract; docs/02 has the surface syntax.

## 3.1 Design choice: static ownership, no collector

We choose **compile-time ownership with borrow checking** (Rust-like) over:

| Alternative | Why rejected |
| --- | --- |
| Tracing GC | Needs a runtime + metadata → violates size & latency goals |
| Reference counting | Runtime cost on every assignment; cycles leak |
| Region inference alone | Too restrictive/opaque; poor for general code |
| Manual `free` | Not memory-safe |

Static ownership gives **deterministic destruction**, a near-zero runtime, and
no pauses. The cost is compiler complexity — paid once, in Go, by us.

## 3.2 The model in four rules

1. **Every value has exactly one owner.** The owner is a stack slot, a struct
   field, an array element, or a heap allocation reachable from one.
2. **Moves transfer ownership.** Assigning or passing a non-`Copy` value moves
   it; the source becomes *uninitialized* and using it is a compile error.
   *Uninitialized* is tracked per **field**, so a struct may be taken apart one
   field at a time — the compiler records that `p.second` is gone while `p.first`
   is still live. See [§3.4](#34-partial-moves) for the rules.
3. **Borrows are temporary, checked accesses.** `&T` is a shared borrow, `&mut T`
   is exclusive. Aliasing rules (below) are enforced by the checker.
4. **Drop is static.** When an owner goes out of scope (or is moved into a
   `drop`), the compiler inserts the destructor at a statically known point. No
   runtime bookkeeping decides when to free. The one exception is the reference
   count on a closure record: the *points* where references are taken and
   released are still static, only the count is dynamic.

## 3.4 Partial moves

A move takes the field it names, not the whole variable. This is what makes the
swap idiom — the reason `impl` blocks exist — expressible at all:

```zexi
struct Pair { first: i64, second: String }

impl Pair {
    fn swap(self) -> Pair2 {
        return Pair2 { first: self.second, second: self.first };
    }
}
struct Pair2 { first: String, second: i64 }
```

The checker keys moves by *path*: `self.second` is moved, `self.first` is not,
and the two uses are independent. Reading one field after its sibling was moved
is fine, and abandoning the binding once every field has been taken is fine too.
The errors that remain are the ones that would free or duplicate an owner twice:

| Situation | Result |
| --- | --- |
| `let a = p.a; let b = p.b;` — each field once | legal |
| `let a = p.a; let b = p.a;` — one field twice | <code>E0382 use of moved value \`p.a\`</code> |
| `let a = p.a; take(p);` — whole value after a field | <code>E0382 use of partially moved value \`p\`</code> |
| `let a = p.a; println(p.b);` — reading a live sibling | legal |
| `let a = p.a; p.a = v;` — writing the field back | legal (the move is repaired) |
| `let s = o.inner.s; take(o.inner);` — parent of a moved field | `E0382` (paths nest) |
| `if c { let a = p.a; } println(p.a);` — move on one path | `E0382` (joined conservatively) |

Moves recorded inside a branch survive the join, matching the existing
"moved on any path is moved" rule: reinitialization is not yet flow-sensitive,
so a field refilled in the `else` arm stays considered moved. A field written
back on the *same* straight-line path — `p.a = v` — does clear its record, which
is what lets a loop or a retry refill the value it just consumed.

## 3.3 Aliasing rules (the "one mutable XOR many shared")

At any program point, for a given memory location:

- Any number of `&T` borrows are allowed **if no `&mut T` is live**, or
- Exactly one `&mut T` borrow **and no `&T`**.

"Live" is computed by **non-lexical lifetimes (NLL)**: a borrow ends at its last
use, not at the closing brace. The checker in `internal/sema/borrow.go` is a
lexical approximation with one NLL refinement: a loan whose holder is read for
the last time before a write to the lender is not a conflict. It runs inside a
single function body, and it diagnoses three mistakes:

- `E0515` returning a reference to a local (or a field or element of one);
- `E0597` storing a reference in a place that outlives what it borrows — an
  outer local, a field, an element, or a `break`/block value;
- `E0499` writing to a local while a reference derived from it is still read.

What it does **not** see is listed in §3.4; the short version is that a borrow
stored in a container or handed to a function that keeps it is not tracked, and
a borrow derived from a *parameter* is not tied to that parameter.

Borrows may not outlive their referent:

```zexi
fn dangling() -> &i32 {
    let x = 5;
    &x            // error: `x` does not live long enough (E0515)
}
```

Without a lifetime annotation, a call's result borrows from every borrowed
argument, so `let r = first(&a, &b)` keeps both `a` and `b` borrowed while `r`
is used. A `&self` method's result borrows from `self` alone, as the elision
rule says. This is sound without new syntax, and it can reject a valid program
whose result really borrows from one argument; an explicit lifetime
(section 3.4) is the fix for that case.

## 3.4 Lifetimes

M1 introduces explicit lifetime parameters only when elision fails:

<!-- fragment -->
```zexi
fn longest<'a>(a: &'a str, b: &'a str) -> &'a str {
    if a.len() > b.len() { a } else { b }
}
```

Most signatures need no annotation: borrowing a single input, or `self`, elides
automatically. Lifetimes are erased before codegen.

## 3.5 Stack vs heap

- **Stack by default.** Locals live on the stack; escape analysis + inlining
  keep many `Vec`s/`Box`es off the heap entirely (M2 optimization).
- **Large arrays are still stack values.** A local `[T; N]` takes `N * size_of(T)`
  bytes of the thread's stack (8 MB on Linux by default), so a few hundred
  thousand `i64`s fit but a multi-megabyte array of several locals does not.
  Two things keep the cost to one copy: `let a = [v; N]` fills the local in
  place (no temporary is built and copied), and a long `[v; N]` is emitted as
  a loop, not as `N` literal elements. Use a `Vec` for data that must outlive
  a small stack.
- **Heap is explicit.** `Box::new`, `Vec`, `String`, arenas. The one implicit
  allocation is a closure that captures anything: it gets a heap environment
  that owns its captures. There is no boxing from interfaces and no reification
  of generics. A closure record is reference-counted — the narrow exception to
  static destruction — and its last release drops the captures and frees the
  record (`docs/15-closures.md` §15.5).
- **Allocators:** the `GlobalAlloc` trait is the single seam. The default global
  allocator is a small `mmap`-backed bump/free-list allocator; programs may
  install their own or use scoped **arenas**:

  ```zexi
  let arena = Arena::new();
  let s = arena.str("temporary");   // freed when `arena` drops
  ```

## 3.6 Slices, bounds checks, and safety

- `[T]` is `(ptr, len)`; indexing `xs[i]` **bounds-checks** and panics on
  failure.
- Checks are **elided** when the compiler proves `i < len`. The C backend's
  fact analyser (`internal/codegen/c/bounds_facts.go`) proves a conservative
  subset: a loop variable in `[lo, hi)` with a constant `lo >= 0`, from a
  `for` range (`hi` constant, or the length of a local slice, `Vec` or array)
  or from a guard (`while`/`if` on `i < len`, or an unsigned `i < n`, including
  `&&` chains), indexing a local whose length covers it. A write to the index or
  the length local (assignment, deref write, `&mut`, or a mutating method)
  drops the fact, and each loop drops the facts its body may invalidate before
  the body is emitted, so a later write re-arms the check on the next
  iteration. `zexic build|run|emit --report-bounds` prints how many checks were
  elided and how many stayed. Elision is an optimization; soundness never
  depends on it — an unprovable index still panics.
- **`zx_bounds` is the whole cost of hand-written sort.** `bench/sort` (a
  quicksort over a 400 000-element array, every access checked) runs in 151 ms
  against plain C's 132 ms. Replacing `zx_bounds` with an identity function in
  the emitted C and rebuilding makes the Zexi binary run in 132 ms — exactly the
  C time. So there is no other overhead to chase there; the 1.14× is the check.
  A `__builtin_expect` hint does not help (153 ms), so it is not branch
  prediction but the dataflow itself. Closing the gap needs a relational fact,
  not a cheaper check: the partition loop's indices are bounded by `hi`, which
  is bounded by the array length, and today's facts only describe a loop
  variable directly compared against a constant or a length.
- Integer arithmetic **checks overflow in debug** (panic) and wraps in release;
  `+%`/`Wrapping<T>` would opt into wrap everywhere. Unsigned arithmetic wraps
  by definition — there is no "overflow" to report — so only signed overflow is
  checked, and only in debug. (Div-by-zero and `isize::MIN / -1` always trap.)
- Shift counts are **checked in every profile**: a count that is a compile-time
  constant outside `0..width` is the error `E0073`, and a runtime count outside
  that range panics — for `<<`/`>>` and for `<<=`/`>>=` alike (a C shift on an
  out-of-range or negative count is undefined). Signed left shifts are computed
  in the unsigned domain so they wrap; signed right shifts are arithmetic.
  Bitwise operators are integer-only, so no floating-point value ever reaches a
  C bitwise operation.
- **Float casts are checked where C's conversion is undefined.** A float →
  integer cast (`3.9 as i64`) panics when the truncated value does not fit the
  destination integer (NaN and infinities included); a narrowing `f64 as f32`
  cast panics for a finite value outside `f32`'s range. This is what lets the C
  and LLVM backends agree on a defined result instead of inheriting each
  target's undefined-behaviour corner.
- `scripts/ubsan.sh` sweeps every shipped program's generated C through
  UBSan and AddressSanitizer at both optimization levels, so a lowering that
  reintroduces undefined behaviour fails a command rather than waiting for a
  miscompilation.
- `char` is a valid Unicode scalar; `str` is guaranteed valid UTF-8 at the type
  boundary.

## 3.7 Concurrency safety

**Today (preview).** The `thread` module ships real OS threads, `i64` channels,
and lock-free `i64` atomics (see [`11-concurrency.md`](11-concurrency.md)). Only
`i64` values cross a thread boundary — arguments, return values, channel
payloads, atomic cells, and the integer handles to the primitives themselves. No
`String`, struct, enum, or reference is passed by value across a thread; richer
values travel behind `i64` handles (`Shared<T>`, `TypedChan<T>`). The public
thread entry points carry `#[send_boundary]` and the checker rejects a closure
whose captures are not `Send` (`E0700`), so a `fn` value cannot hand two
threads the same owning buffer. That check is structural — primitives and
aggregates of primitives pass; owning types, borrows, pointers, and `fn` values
do not. The C-side tables are mutex- or atomic-guarded. Full `Sync` rules for
shared references remain a target feature.

**Target (M2).** The full model lets owned values and shared references cross
threads, gated by the same aliasing rules:

- A value can be sent to another thread only if it is `Send`.
- A value can be shared by `&T` across threads only if `T: Sync`.
- Interior mutability (`Cell`, `RefCell`, `Mutex`) routes unsafe mutation through
  checked APIs; `RefCell` can panic at runtime, `Mutex` uses OS primitives.

## 3.8 `unsafe` — the escape hatch

`unsafe { }` unlocks: dereferencing `*T`, calling `unsafe fn`, accessing
`union` fields, implementing `unsafe trait`, and `extern` FFI. Everything else
is unchanged. Safety invariants that `unsafe` code must uphold are documented per
API ("Safety" doc section, and flagged by a lint if missing). The soundness
argument for Zexi is: **all memory unsafety in a program is syntactically
confined to `unsafe` blocks.**

## 3.9 Owned enum payloads and `match`

Enum variants may own resources. Constructing a variant moves its arguments
into the enum; dropping the enum drops the active variant's payload.

A by-value `match` over an enum that owns memory **consumes** the scrutinee.
An arm that binds an owned payload moves it out of the scrutinee and drops it
at the end of the arm; the scrutinee's own destructor then runs once and frees
only what the arm did not take. A guarded arm binds a shallow copy for the
guard and takes ownership only once the guard passes, so a failing guard
leaves the scrutinee intact for the next arm.

<!-- fragment -->
```zexi
enum Msg { Text(String), Ping }

match m {
    Msg::Text(s) => println(s),   // `s` owns the buffer here
    Msg::Ping => {}
}                                  // `m` is dropped once, after the arm
```

A payload cannot be moved out through a borrow: matching through a reference
(a `&Enum`, `match *e`, or a field of a borrowed struct such as `match
self.kind`) and binding an owned payload reports `E0507`. Such a match reads
the value and leaves the owner intact. Match by value, or bind the payload by
reference with a `ref` pattern.

<!-- fragment -->
```zexi
fn show(m: &Msg) {
    match m {
        Msg::Text(ref s) => println(s),  // `s: &String`, borrows in place
        Msg::Ping => {},
    }
}
```

`ref s` binds a shared reference to the payload; it works on any match, owned
or borrowed, and it is the right tool whenever the owner outlives the arm.
`ref mut s` binds an exclusive reference and is allowed when the path to the
scrutinee stays exclusive: a `&mut` reference along the way (or a raw pointer,
or the match itself, which owns its scrutinee). A shared `&T` anywhere on the
path rejects the reborrow with `E0596`, as does a scrutinee that is not an
addressable place (`ref mut` through an rvalue temporary). The reference binds
the payload's storage in place — the enum is not copied for the match. Like
every borrow today, a `ref` binding is not region-tracked: do not stash it
past the point the scrutinee's owner goes away (that is the borrow checker's
job, and it has not landed yet — see the spec's ownership section).

## 3.10 The runtime (or lack of one)

The M0/M1 runtime is what the language cannot lower to inline code:

| Component | Size | Notes |
| --- | --- | --- |
| `_start` / entry trampoline | ~200 B | calls `main`, then `exit` |
| panic handler + `abort` | ~300 B | message fmt optional, gated by feature |
| global allocator (opt-in) | ~1 KB | bump + free list over `mmap` |
| formatting machinery (opt-in) | ~2 KB | no reflection; monomorphized |
| libc/syscall shim (opt-in) | ~0.5 KB | direct `syscall` when freestanding |

A `#![no_std]` program that only computes and writes bytes via syscalls should
link a runtime under **2 KB** and a stripped binary under **20 KB** on x86-64.
That is the concrete size target (see docs/05).
