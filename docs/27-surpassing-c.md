# 27 — Where Zexi stands behind C, and what would put it ahead

The standard library now runs within a factor of C on most of its own
benchmarks, and a few rows are faster than the C twin
(`bench/results.md`). That is a good place to be, and it is not the same
thing as being fast. This page is the honest inventory of what still costs
us, why the cost is structural rather than a missing micro-optimisation, and
which changes would move the ceiling. It is the companion to
[`05-roadmap.md`](05-roadmap.md) (which orders work by risk) and to the next
steps in `NEXT_STEPS.md` (which order it by value per week).

Read the numbers below as *ratios to the C twin in this repository*, taken from
the checked-in `bench/results.md` (best of 15 at scale 1 and 4, one machine).
They are noisy at the ±10% level; treat 1.0–1.1 as parity and anything above
1.25 as a real gap. An interleaved run — alternating the two binaries instead
of running each binary's whole block — lands 10–15% lower on the rows that
allocate, which is a fairer figure for a single change but not what the
harness prints.

| benchmark | Zexi / C | what the C twin does differently |
| --- | --- | --- |
| codec, bufio, csv | 0.76–0.98 | nothing; these are ahead because of buffering choices |
| conv, sort | 1.05–1.12 | parity |
| html | 1.18–1.29 | per-template `String` growth |
| path_url | 1.24 | short strings, dominated by `String` allocation |
| strings | 1.26–1.29 | `strlen`-carrying `str` in every call |
| text | 1.34–1.40 | same, plus per-byte loops the C compiler vectorises better |
| math_int | 1.43 | no hardware `sqrt`/`clz`/`ctz`; pure Zexi bit loops |
| math_float | 1.75–1.79 | no libm; `powf` within 29 ulp, `hypot` within 2 |
| hashmap | 2.26–2.28 | one probe per operation instead of two, a cached hash, a 24-byte slot against our 32 |
| json | 2.19–2.24 | reads values in place instead of copying 20 times |

## 27.1 The taxes the design imposes

These are costs every program pays, not benchmark artefacts.

### `str` is a C string

`str` is a `char *`. Every call that takes a `str` and wants its length calls
`strlen`, and a `String` borrowed as `str` cannot contain a NUL. The C twins
carry `(ptr, len)` and pass both.

Cost: one pass over the bytes per call boundary, plus the inability to express
binary data without `Vec<u8>`. This is the single largest tax in `strings`,
`text`, `path` and `url`, and it shows up again every time a `str` reaches C
(`printf`, `strcmp`, `qsort`).

The fix is a representation change, not a local optimisation:
`str` becomes `{ptr, len}` in the generated C, and only the C boundary
functions that need a terminator call `zx_str_cstr` (which can use a
thread-local scratch buffer for short strings). Expect `strings`, `text`,
`path_url` and `conv` to move from ~1.3 to ~1.0–1.05 in one step. It touches
the whole ABI and most of the standard library, so it is a week, not an hour.

### Copies where C would take a pointer

`Vec::get`, `HashMap::get` and every `json::Value` accessor return owned
values when the element is owning (`String`, `Value`). A walk over a JSON
document therefore clones every string it looks at; the C twin reads a
`(char*, len)` and moves on. `json` is 2.0× because of it, and the `hashmap`
benchmark pays a clone per insert.

A borrowed-accessor family exists (`get_str`, `get_ref`, `item`, `key_at`,
`text`) but is not the default. Making borrowing the default needs the
user-facing promise that the compiler will catch the mistake — that is what
the borrow checker (`internal/sema/borrow.go`) now does for locals, within one
function. The next rung is lifetimes across calls (27.3, item 5).

### Bounds checks with a narrow elision rule

The C backend elides a check when the index is `for i in 0..hi`, `hi` is
constant, and the receiver is a fixed array of at least `hi` elements. That
covers a hand-written loop over a constant-sized array and nothing else.

C's own code reads `p[i]` with no check at all, so on any indexing-heavy loop
the comparison is C's cost minus zero. The ways forward, cheapest first:

1. Teach the loop-range proof about *slices* (`for i in 0..v.len()` over
   `v: &[T]` with `v` not reassigned in the body) — a day, and it covers the
   idiomatic loop.
2. Emit `__builtin_unreachable()`-style assumptions from a type invariant
   (`len <= cap`, `index < len` after a check earlier in the same block) so the
   C compiler can fold repeated checks — a week.
3. Offer explicit unchecked accessors (`get_unchecked`) for the few hot spots
   in the standard library — an hour, and it puts the risk in one place.

### Two probes per hash-map operation

`m.get_str(k)` hashes the key, then `m.insert(k, v)` hashes it again. C's twin
keeps the hash in the slot and probes once. The slot is also 32 bytes (control
byte, key `String`, value `i64`) against C's 24, so a probe straddles two cache
lines where C's does not.

The fix is an entry API (`m.entry(k)` returning a handle that can be filled),
which is also what makes `insert` amortise: hash once, probe once, write once.
A `HashMap<K, i64>` whose key is short could then keep the key inline.

### Every allocation is a `malloc`

`String`, `Vec` and `HashMap` call `malloc`/`realloc`/`free` directly. The C
twins do too, so this is parity — but it means a Zexi program cannot be *faster*
than C by allocating better, and a tree-shaped program (parser, JSON, DOM) pays
glibc's size classes for every node. The roadmap's `GlobalAlloc` seam exists for
arenas; nothing uses it yet. An arena for tree-shaped data is the cheapest way
to beat the C twin on `json` and `html` after the copies are gone.

## 27.2 What the compiler cannot express yet

These are not slow, they are absent, and each one blocks work that a systems
language needs.

- **Lifetimes across calls.** The borrow checker is intra-function. A function
  that returns a reference into its parameter is not tied to that parameter, so
  the caller can drop the lender and keep the reference. Today the only defence
  is discipline (`docs/03-memory-model.md` §3.3 lists the exact gaps).
- **A borrow inside a container.** `v.push(&x)` is allowed and untracked; the
  checker treats the container as opaque. Rust rejects it; we cannot see it.
- **Borrows captured by closures.** The closure body is checked alone, so a
  reference captured from the enclosing function is not followed.
- **Drop flags.** A conditional move or a partially-initialised struct needs a
  per-binding "is it live?" bit; today the codegen either drops or does not,
  decided statically, which is why some conditional-initialisation programs
  leak instead of being rejected.
- **User-defined `Drop`.** `impl Drop` is the missing piece that would let the
  standard library express `Vec`/`HashMap` in Zexi itself.
- **`Box`, `dyn Trait`, associated types, const generics, tuple values.** Each
  is a known gap (README, `docs/05-roadmap.md`).

## 27.3 What would put Zexi *ahead* of C

Nothing above makes us faster than C; it makes us stop being slower. There are
four things a language with safety information can do that C cannot, and each
is a real, measurable win.

1. **Aliasing information (`noalias`).** C's biggest optimisation handicap is
   that a `char *` may point anywhere and may alias anything, so every load
   after a store must be re-read. A `&mut T` in Zexi is, by the language's own
   rules, the only way to reach that memory — the C backend can emit
   `restrict` (or `__restrict`) on those parameters and hand GCC facts it never
   gets from C source. Rust does exactly this and it is worth 5–20% on
   pointer-chasing code. Requires lifetimes (27.2, first item) to be sound; it
   is the reason to do lifetimes *first*.
2. **Niche layout.** `Option<&T>` is currently a tag plus a union (16 bytes).
   The borrow checker proves the null pointer is never a valid `&T`, so the
   enum can be the pointer itself (8 bytes) — a whole word per link in every
   tree. The same trick covers `Option<Vec<T>>` (null `ptr`), `Option<String>`,
   and `Result<T, E>` where one side has an unused bit pattern. This is a
   layout change, not an optimisation pass, and it makes linked structures
   smaller than C's hand-rolled version, where the null check is the
   program's job.
3. **Whole-program devirtualisation.** A `fn` value in Zexi is a record plus an
   indirect call. Most `fn` values are a single known function
   (`sort::i64(&mut v)`, `v.each(|s| ...)`), and a single translation unit
   already gives us the whole call graph — the compiler can call directly and
   inline, which C cannot do for a function pointer passed in from a library.
   The `std_sort` row (1.08×) and `std_html` (1.04×) are already close; this is
   how they go below 1.0.
4. **Profile-guided and whole-program optimisation as a default.** Because
   the language owns the whole program and the build, `--pgo` can be a one-word
   flag that instruments, runs the test suite, and rebuilds — no build-system
   integration. C can do PGO too, but nobody does it; making it the default in
   `--release` is a real advantage. Similarly, the single translation unit
   (docs/18) is an information advantage that a multi-TU C build gives up at
   the first `extern`.

Beyond speed: **compile times and safety**. A C program with a use-after-free
is a debugging session; a Zexi program with one inside the checked subset does
not compile. That is the argument for finishing lifetimes, not a performance
argument, and it is the one that matters for the language's niche.

## 27.4 Measurement discipline

Every claim above is only worth acting on if it can be measured, and the
current setup is weak in three places:

- **No profiler in the development sandbox.** `perf` is unavailable, so the
  analysis here is by ablation (per-op microbenchmarks that vary one thing) and
  by reading the generated C. A CI job with `perf stat` and flamegraphs should
  gate every optimisation PR.
- **Runs are not interleaved.** `bench/run_bench.py --reps N` runs all of one
  binary's rounds before the other's, so a change in the machine's state
  between blocks lands in the ratio; alternating the two binaries per round
  moves several rows by 10–15% on this hardware. Report median and minimum as
  well as the best, and record the machine (CPU, governor, libc) with the
  results.
- **No regression gate.** `results.json` is written but nothing fails when a
  row doubles. CI should run the suite at one size with `--reps 3` and compare
  against the checked-in numbers with a tolerance, failing only on large
  regressions so noise does not block work.

## 27.5 Order of work

Ordered by value per unit of risk, with the reason:

1. **`str` as `(ptr, len)`** — removes the largest tax across four benchmarks
   and every C interop call; no semantic change for programs (the NUL
   restriction is already documented).
2. **Entry API for `HashMap`, borrowed JSON accessors as the default** — the
   two biggest remaining gaps (1.9× and 2.0×) are API-shaped, not
   compiler-shaped.
3. **Lifetimes across calls** (`docs/04` §4.6: regions on a CFG in MIR) — makes
   item 2 safe to push further, and is the prerequisite for `noalias`.
4. **`noalias` + niche layouts** — the first two things that make us faster
   than the C twin rather than merely equal.
5. **Bounds-check elision over slices**, then `assume` from type invariants.
6. **An arena seam in the allocator and one tree-shaped user** (`json`
   parsing, `html` templating).
7. **PGO by default in `--release`, and `-march=` passthrough.**
8. **A perf gate in CI**, so all of the above stay won.

Nothing in that list requires abandoning the C backend, and every item except
(3) is worth doing even if the LLVM backend later becomes the default.
