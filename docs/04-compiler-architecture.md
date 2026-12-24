# 4. Compiler Architecture

The compiler `zexic` is written in Go. It is a **batch, whole-program, ahead-of-time
compiler**: it reads Zexi source and produces a standalone native executable.
There is no interpreter and no bytecode VM in the shipped toolchain.

> For the as-built package-by-package map (where each stage lives today, the
> data that crosses stages, and known drift), see
> [25-internals-map.md](25-internals-map.md).

## 4.1 Why AOT → native, and why C as the M0 backend

**No VM/interpreter** is a hard requirement. A VM would add a runtime image,
startup cost, and a JIT — all hostile to the size goal, and it would make the
memory model's "static drop" story harder (objects would need runtime type info).

For the **M0 backend** we emit **C11** and invoke the system toolchain
(`cc`/`clang`) rather than writing a machine-code emitter immediately. Rationale:

- C is *itself* compiled AOT to native binaries; it is a compile target, not an
  interpreter — the constraint is satisfied.
- We inherit a mature, heavily-tuned optimizer → "Rust-like speed" without
  writing a register allocator first.
- We inherit linkers, section GC (`-ffunction-sections -fdata-sections
  -Wl,--gc-sections`), LTO, and cross-compilation → "C-like size" quickly.
- Emitted C is debuggable (gdb/`-g`) and auditable, which is invaluable while
  the ownership checker matures.

Trade-off: the C backend cannot express everything precisely (e.g. it relies on
compiler-inserted `free` calls and `__attribute__` for `never`/noreturn,
alignment). We accept this for M0 and reserve **M2** for a native backend
(hand-written x86-64/AArch64 emitter *or* Cranelift) once the IR is stable. The
IR is designed so the C backend is one of several backends, not the architecture.

Emitted C is never shown to users as the product, and we ship `--emit=c` only as
a debugging/testing aid (the golden-file test corpus uses it).

## 4.2 Pipeline

```
            ┌──────────┐
 .zx source │  lexer   │ tokens(+spans)
            └────┬─────┘
                 ▼
            ┌──────────┐
            │  parser  │ AST
            └────┬─────┘
                 ▼
            ┌──────────────┐   name resolution, macro-free
            │   resolve    │   module tree, scope graph
            └──────┬───────┘
                   ▼
            ┌──────────────┐   bidirectional type inference,
            │  typecheck   │   trait/bound resolution, coercion
            └──────┬───────┘
                   ▼
            ┌──────────────┐   ownership, moves, borrows (NLL),
            │  borrowck    │   lifetime inference, drop elaboration
            └──────┬───────┘
                   ▼
            ┌──────────────┐   typed, desugared, monomorphized,
            │     HIR      │   drop points explicit
            └──────┬───────┘
                   ▼
            ┌──────────────┐   SSA-ish CFG: locals lowered to
            │     MIR      │   temps, control flow explicit
            └──────┬───────┘
                   ▼            passes: inline, DCE, fold,
            ┌──────────────┐   bounds-check elision, escape→stack
            │  mir-opt     │
            └──────┬───────┘
                   ▼
        ┌──────────┴───────────┐
        ▼                      ▼
  ┌───────────┐         ┌────────────┐
  │ codegen/c │         │ codegen/   │
  └─────┬─────┘         │ llvm       │   MIR → LLVM IR + runtime shim
        │               └─────┬──────┘
        ▼                     ▼
   foo.c ──cc──▶ a.out     foo.ll ──clang──▶ a.out
                (standalone native binary)
```

Key invariant: **every stage is independently testable and dumpable**
(`--emit=ast|hir|mir|c|asm|bin`).

## 4.3 Intermediate representations

### AST
Faithful to source: spans on every node, no desugaring. Used for diagnostics,
formatting (`zexi fmt`), and the LSP.

### HIR (High-level IR)
- Names are **resolved** to IDs (no strings).
- Types are **fully inferred and explicit** on every expression.
- Generics are **monomorphized** (an instantiation table maps `foo::<i32>` →
  concrete item).
- Desugaring done: `for` → iterator calls, `?` → `match`, `defer` → scoped drop,
  operators → trait methods where user-defined.
- **Drop points are explicit** as `Drop(x)` terminators.
- **Ownership annotations** (moved/borrowed/borrowed-mut) are materialized here;
  HIR is the first "provably safe" form.

### MIR (Mid-level IR)
- Per-function **control-flow graph** of basic blocks.
- SSA-like: unlimited virtual registers; `let` bindings become places.
- Explicit `Drop`, `Call`, `Ref`, `Discriminant`, and bounds-checked `Index`
  projections; every `move` transfers ownership and clears a drop flag.
- All addresses/aggregates explicit; no method calls remain.
- **This is where checks are optimized:** bounds-check elision, overflow-check
  removal, drop-elision after move, escape analysis for stack promotion.

**Implemented** in `internal/mir` (`docs/13-mir.md`): the IR, a lowering from
`sema.Info`, a validator, a textual dump (`--emit=mir`), and a reference
interpreter used as a test oracle. It covers the computational core — 93% of the
reachable functions in this repository lower today. The default path is still
the C backend walking the typed AST, but MIR now has a real consumer: the
**LLVM backend** (`internal/codegen/llvm`, behind `--backend=llvm` /
`--emit=llvm`) lowers MIR to LLVM IR and links it with `clang` plus a runtime
shim, rejecting anything outside the mirrored MIR subset. Deliberate deviations
from the plan above, recorded so they are choices rather than drift:

- **No separate HIR.** The checker's `sema.Info` is the typed, monomorphized,
  desugared program (`?` and `if let` are already lowered; generics are already
  instantiated), so MIR lowers from it directly.
- **No `StorageLive`/`StorageDead` yet.** Locals are declared in the body's local
  table and initialized by assignment; stack-slot lifetimes become a backend
  concern when the native emitter lands, which is also when these statements earn
  their place.
- **The pass pipeline (`mir/opt`) does not exist yet.** Checks are represented so
  they *can* be elided — a `ProjIndex` carries a `Checked` bit — but no pass
  clears it yet.

### Backend input contract
A backend consumes MIR + a type/layout table and must be able to emit: functions,
statics, the drop glue, the panic entry, and (if used) allocator calls. Adding a
backend must not require touching the front end — enforced by an interface and a
MIR-conformance test suite that runs N backends against the same golden output.

## 4.4 Go package layout

```
cmd/zexic/                 CLI driver
internal/
  token/                   TokenKind, Token, Position, Span
  lexer/                   hand-written scanner (done)
  ast/                     AST node types + walkers
  parser/                  recursive-descent + Pratt for exprs
  diag/                    Diagnostic, Emitter, error codes (E0xxx)
  resolve/                 module tree, name/scope resolution
  types/                   type repr, inference (HM-lite + bidirectional)
  check/                   typecheck + trait/bound solving
  borrowck/                ownership, move/borrow/lifetime checking
  hir/                     HIR nodes + lowering from AST
  mir/                     MIR CFG + lowering + validator + test interpreter (done)
  mir/opt/                 inlining, DCE, const-fold, bounds elision (future)
  layout/                  size/align/field offsets, ABI (done, verified vs cc)
  codegen/c/               MIR → C11 (M0 backend)
  codegen/x86_64/          native emitter (M2)
  link/                    toolchain invocation, LTO, static/dynamic
  driver/                  pipeline orchestration, incremental cache
testdata/                  golden tests: .zx → expected diagnostics/exit
```

Parallelism: modules type-check and lower concurrently (worker pool); MIR
optimization is per-function parallel. The incremental cache keys on a
content hash of (source, flags) per module.

**Shared language facts have one owner.** A fact that both the checker and a
backend must agree on lives in the lowest package that can express it, not in
per-backend copies: `types.Kind.Bits` is the only table of primitive widths,
`types.Kind.FloatCastBounds` is the only definition of the range in which a
float-to-integer cast is defined, and `ast.IsPlace` is the only predicate for
what is addressable. The checker, MIR interpreter, C backend, and LLVM backend
all call these helpers, so a change to a width or a cast rule cannot land in one
half of the compiler and not the other. `internal/suggest` is the same idea for
spelling: the checker, module loader, and package registry use its one
case-insensitive matcher, so `pnritln`, `Pont`, `doulbe`, and `mat` all get a
consistent "did you mean" hint.

## 4.5 Type checking strategy

- **Bidirectional inference** (`check` vs `infer` modes) rather than full
  Hindley–Milner: function signatures are always written, so we avoid
  let-polymorphism complexity while getting local inference.
- Integer literal defaulting to `i32` at unconstrained sites.
- **Traits** are solved with a small, terminating solver: supertraits, blanket
  impls, associated types (M2). Coherence is enforced (no overlapping impls).
- Errors are collected, not fatal: report multiple diagnostics per compile where
  the AST permits, always with a `Span` and a stable code.

## 4.6 Ownership/borrow checking strategy

- Build a **move/borrow dataflow** over MIR-lite *before* MIR proper (on HIR),
  tracking each place's state: `Uninit | Owned | Moved | Borrowed(sh) |
  Borrowed(mut)`.
- Compute **NLL** by liveness on the CFG: a borrow's region is the set of program
  points from the borrow to its last use.
- **Drop elaboration:** insert `Drop` at scope exit and after conditional moves;
  flag use-after-move and double-drop.
- What ships today is `internal/sema/own.go` (a flow-sensitive move checker over
  the AST, joined at control-flow merges) and `internal/sema/borrow.go` (loans
  collected in source order, then judged: an owner per loan, a holder binding per
  loan, and a last-use rule so a holder read before the write is not a conflict).
  Neither needs MIR, which is why they run on the AST.
- M1 replaces the loan judgement with regions on a CFG, which is what is needed
  for borrows that cross a function boundary (a returned reference tied to a
  parameter) or live inside a container. The diagnostics (`E0499`, `E0515`,
  `E0597`) and the interface to the backend stay the same.

## 4.7 Binary size strategy (first-class, not an afterthought)

1. **No default std/runtime.** `#![no_std]` semantics are the default.
2. **Dead-code elimination at MIR** before codegen (unused monomorphizations,
   unused traits, unused drop glue).
3. **Monomorphize only used instantiations.**
4. **Section GC** at link: `-ffunction-sections -fdata-sections
   -Wl,--gc-sections -Wl,--strip-all`.
5. **`-Os`** in the size profile; `opt-level` = `debug|size|speed`.
6. **No RTTI/reflection/exception tables**; panics abort instead of unwinding.
7. **Static linking** by default (`-static` where the target supports it).

## 4.8 Speed strategy

1. **Monomorphized generics** → direct calls, inlinable.
2. **Value semantics** + escape analysis → stack allocation.
3. **MIR inlining** for small/`#[inline]` functions before codegen; the C
   backend then sees pre-inlined code and tunes further with `-O2`.
4. **Bounds/overflow check elision** in provable cases.
5. **No GC pauses**; deterministic memory.
6. **Profile-guided optimization** passthrough (`--pgo`) in M2.

One measurement worth keeping: `-O1` builds a program that pulls in the
HTTP/thread C blocks in 1.36 s against `-O2`'s 2.43 s, but it runs 2.6–4.3×
slower (fib 0.570 s vs 0.221 s, matmul 0.444 s vs 0.104 s). `-O2` is not
negotiable for the default profile; the build cost is gcc's interprocedural
passes over runtime code that every program links, not something the compiler
driver can trade away. What *is* available is `--opt-level=0` for the
edit/run loop, where process start-up and one-shot work dominate.

## 4.9 CLI

```
zexi build [file.zx] [flags]      compile to a native binary
zexi run   [file.zx] [flags]      build (warm-cached) and execute
zexi check [file.zx]              parse + typecheck + borrowck only
zexi fmt   [file.zx]              format source
zexi doc   ...                    generate docs (M2)
zexi emit  --emit=<mir|c> file.zx     (ast/hir/asm/bin are planned)
zexi lsp   [entry.zx]             language server on stdio (LSP)
zexi add   [package]              install a C-library module into lib/ (no argument: list)

Options:
  -o <path>            output path
  --opt-level=<0|1|2|3|s>   default: 2 (speed); 's' for size profile
  --target=<triple>    cross-compile (via backend toolchain)
  --static / --dynamic
  --no-std             freestanding (default for libs)
  --edition=2026
  --emit               dump an intermediate form
  --report-bounds      count index checks elided/kept by the C backend
  --no-cache           do not reuse `run`'s content-addressed binary
```

Exit codes: `0` ok, `1` diagnostics, `2` I/O or toolchain error. Diagnostics are
machine-readable with `--message-format=json` for editors.

## 4.10 Diagnostics

Every token carries a `Span` (file id + byte range + line/col) from the lexer
onward. Diagnostics have a severity, a stable code (`E0102`), a primary span,
optional notes and a suggested fix. Example:

```
error[E0308]: mismatched types
  --> examples/hello.zx:4:18
   |
 4 |     let n: i32 = "hi";
   |                  ^^^^ expected `i32`, found `str`
   |
   = help: use `let n: i32 = 42;` or convert explicitly with `parse::<i32>()`
```

The rendering is shared by CLI and the language server (`zexic lsp`); the
emitter is the only place that formats, so `--message-format` is a pure view
change. Spans live in one shared offset space across every file a program
loads, so each diagnostic resolves to the file and position it came from even
when the error is in an imported file.

## 4.11 Testing strategy

- **Golden tests:** `testdata/**/*.zx` with expected `.stderr`/`.stdout`/exit
  codes; run at the `check` level and at the `run` level.
- **Backend conformance:** same MIR → assert equivalent observable behavior
  across C and native backends.
- **Fuzzing:** `go test -fuzz` on the lexer and parser (must never panic; must
  always terminate). A parsing panic is a bug even on invalid input.
- **Self-hosting path (long term):** because the compiler is in Go, self-hosting
  is *not* required for credibility; it is a stretch goal after M2, once the
  language has a string/collection/io story.

## 4.12 Bootstrapping reality check

The compiler is free to use Go's GC, maps, and strings — Zexi's size/speed goals
constrain *Zexi programs*, not the compiler's own memory. This separation is
deliberate: it keeps the compiler simple and lets us move fast, which matters
more than dogfooding early.
