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
| codec, bufio, csv | 0.77–1.00 | nothing; buffering puts `bufio`/`csv` ahead and `codec` at parity |
| conv, sort | 1.07–1.14 | parity |
| strings | 1.16–1.18 | `strlen`-carrying `str` in every call |
| html | 1.17–1.18 | per-template `String` growth |
| hashmap | 1.10–1.15 | one probe per hit through `get_mut_str`; the C twin caches the full hash in its slot |
| json | 1.23 | C's single-pass parser and serializer build narrower nodes; Zexi still builds an owning tree of wide `Value` records |
| path_url | 1.30–1.32 | short strings, dominated by `String` allocation |
| math_int | 1.36–1.37 | no hardware `sqrt`/`clz`/`ctz`; pure Zexi bit loops |
| text | 1.52–1.54 | same `strlen` tax, plus per-byte loops the C compiler vectorises better |
| math_float | 1.94–1.96 | no libm; `powf` within 29 ulp, `hypot` within 2 |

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

### Copies where C would take a pointer (mostly fixed)

`json::Value`'s read accessors now borrow by default: `get`, `item` and
`value_at` return `&Value`, while `get_str`, `text` and `key_at` return `str`
over the stored bytes, and the parser reads its input as `&[u8]` instead of
copying it into a `String`. A walk over a document no longer clones nodes or
strings; call `.clone()` or `String::from(...)` where ownership is actually
needed. That moved `json` from 2.2× to about 1.2× the C twin.

`HashMap` now has `get_mut`/`get_mut_str` returning `Option<&mut V>`, so
updating an existing entry hashes and probes once instead of cloning the value
and reinserting it. A `String` key is stored as `(ptr, len)` rather than a
full `String`, shrinking a `HashMap<String, i64>` slot from 32 to 24 bytes
(matching the C twin) and avoiding capacity bookkeeping in the table.
`Vec::get` already returned `Option<&T>`. Together that moved `hashmap` from
2.3× to about 1.1×.

What remains is the insert-or-update path: `insert` still hashes and probes
even when the key is present, so `match m.get_mut_str(k) { None =>
m.insert(...) }` pays two probes on a miss. Borrowing a value out of a map
also still relies on the local borrow checker rather than lifetimes across
calls (27.5, item 3).

### Bounds checks with a fact analyser

The C backend's fact analyser (`internal/codegen/c/bounds_facts.go`) proves a
check away when an index local is known to be in range at that point:

- `for i in lo..hi` with a constant `lo >= 0` and a constant `hi`, over a fixed
  array of at least `hi` elements;
- `for i in lo..s.len()` with a constant `lo >= 0`, over a fixed array, a
  shared slice `s`, a `&Vec` or an owned `Vec` local, while the body does not
  write or resize `s`;
- `while i < s.len()` (or `i < len(s)`) at the top of the body, and
  `if i < n` / `if i < s.len()` in the then-block, including `&&` chains. The
  index must be unsigned, since `i < n` alone does not rule out a negative one;
- an owned or shared `Vec` local named by any of the above, indexed directly.

A fact dies on the first write to its index or length local: assignment, a
write through a deref or field, `&mut`, or a method other than `len` and
`is_empty` on the receiver. Every loop kills the facts its body may invalidate
before the body is emitted, so a write later in the body, seen again on the
next iteration, re-arms the check. The loop variable is a copy of the C counter
taken at the top of each iteration, so a write to it cannot carry over. A cast
on the index is looked through only when the target type holds every index the
fact allows. Closure bodies start with no facts.

`zexic build --report-bounds` reports how many checks were elided and kept, so
the proof is inspectable. That covers the idiomatic slice walk, including
`bench/bounds` (`2 elided, 0 kept`). Still not covered: indexes derived from a
proven range (`a[i + 1]`), a slice reached through a field or a function call,
a `&mut Vec` receiver, and ranges from an `else` branch or an early return.

C's own code reads `p[i]` with no check at all, so on any indexing-heavy loop
outside those shapes the comparison is still C's cost plus a branch. The ways
forward, cheapest first:

1. Reuse facts from an earlier guard in the same block (`if i < v.len() {
   v[i] }`) and handle compound conditions; extend the slice form to owning
   `Vec` locals while they are not resized or otherwise exclusively borrowed.
2. Emit `__builtin_unreachable()`-style assumptions from a type invariant
   (`len <= cap`, `index < len` after a check) so the C compiler can fold
   repeated checks — a week.
3. Offer explicit unchecked accessors (`get_unchecked`) for the few hot spots
   in the standard library — an hour, and it puts the risk in one place.

### Hash-map probe and hash costs (narrowed)

`get_mut_str(k)` now updates an existing value in place: one hash, one probe,
no clone or reinsert. `String` slots keep only `(ptr, len)`, so an
`HashMap<String, i64>` slot is 24 bytes like the C twin's instead of 32.

What is left is the insert-or-update path. `insert` hashes and probes
regardless, and a miss handled as `match m.get_mut_str(k) { None =>
m.insert(...) }` hashes and probes twice. The C twin also caches the full
64-bit hash in the slot and scans `String` keys with `strcmp`, while Zexi
stores only a 1-byte control tag and rehashes keys on resize and backward-shift
deletion.

The fix is an entry API (`m.entry(k)` returning a handle that can be filled),
which is also what makes `insert` amortise: hash once, probe once, write once
for both hit and miss. A `HashMap<K, i64>` whose key is short could then keep
the key inline.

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
2. **Entry API for `HashMap`** — borrowed JSON accessors are now the default
   and `get_mut`/`get_mut_str` handle in-place updates; the remaining API-shaped
   cost is insert-or-update with one probe (`hashmap` is ~1.1×, `json` ~1.2×).
3. **Lifetimes across calls** (`docs/04` §4.6: regions on a CFG in MIR) — makes
   item 2 safe to push further, and is the prerequisite for `noalias`.
4. **`noalias` + niche layouts** — the first two things that make us faster
   than the C twin rather than merely equal.
5. **Broaden bounds-check elision** beyond local slice loops (earlier guards,
   compound conditions, owning `Vec` receivers), then `assume` from type
   invariants.
6. **An arena seam in the allocator and one tree-shaped user** (`json`
   parsing, `html` templating).
7. **PGO by default in `--release`, and `-march=` passthrough.**
8. **A perf gate in CI**, so all of the above stay won.

Nothing in that list requires abandoning the C backend, and every item except
(3) is worth doing even if the LLVM backend later becomes the default.
