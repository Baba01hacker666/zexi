# 25. Internals map (current tree)

`docs/04-compiler-architecture.md` describes the intended architecture. This
page is the as-built map: which package does what today, how the stages are
wired, where a change belongs, and which parts of the design are still ahead of
the code. Keep it current when a package boundary moves.

## 25.1 What a build actually does

The CLI (`cmd/zexic`) parses flags and calls `internal/driver`. A normal
`zexic build` is:

```
source files
   │
   ▼
driver.FrontEndFiles                internal/driver/{driver,modules,isolate}.go
   │  loader: read + parse entry files, imports, `mod` files
   │  build module symbols, resolve `pub use` re-exports
   │  rewrite qualified paths (`m::x`, `http::server::Router`)
   │  merge modules into one ast.File
   ▼
sema.Check                          internal/sema
   │  name resolution, type inference, const eval, generics
   │  move/borrow checking, closure capture, `?`/`if let` lowering
   │  reachability (Info.ReachedFns)
   ▼
codegen/c.Generate or GenerateSplit internal/codegen/c
   │  typed AST -> C11 (single file, or header + units for -j)
   ▼
driver.CompileC / CompileUnits      invokes $CC, links the binary
```

Two side paths:

```
sema.Info ──mir.Lower──▶ internal/mir ──internal/codegen/llvm──▶ LLVM IR
                              │
                              └── reference interpreter (test oracle)

sema.Info ──front end──▶ internal/lsp (hover, definition, completion)
```

Important: the **default C backend walks the typed AST**, not MIR. MIR is a
real IR with a validator and interpreter, but today its only production
consumer is the LLVM backend. That is the largest design/code gap; see
`docs/04 §4.3` and `docs/13-mir.md`.

## 25.2 Package map

| Package | Role | Start here |
| --- | --- | --- |
| `internal/token` | Token kinds, spans, keywords, C identifier helpers. No dependencies. | `token.go` |
| `internal/lexer` | Hand-written scanner; total on arbitrary bytes. | `lexer.go` (`Next`, `All`, `scanOperator`) |
| `internal/ast` | Source-faithful AST, spans on every node, `Clone`, canonical `Walk`, `CalleeName`. | `ast.go`, `walk.go`, `names.go` |
| `internal/parser` | Recursive descent + Pratt expressions; resynchronizes on errors. | `parser.go` |
| `internal/diag` | Diagnostic codes, spans, human/JSON rendering. | `diag.go` |
| `internal/types` | Semantic types and shared predicates (`Deref`, `SliceElem`, `BorrowIterElem`, attributes). | `types.go` |
| `internal/driver` | Orchestration, module loader, C toolchain invocation, project entry resolution, stdlib embedding, run cache lives in `cmd/zexic`. | `driver.go`, `modules.go`, `isolate.go` |
| `internal/sema` | Checker, `Info` (the typed program), monomorphization, move and borrow checks, reachability. | `sema.go`, `vec.go`, `map.go`, `own.go`, `borrow.go`, `reach.go` |
| `internal/mir` | CFG IR, lowering from `sema.Info`, validator, interpreter. | `mir.go`, `lower.go` |
| `internal/layout` | Size/alignment/offset/tag computation for non-C backends. Not used by the C backend (it lets `cc` decide). | `layout.go` |
| `internal/codegen/c` | Default backend: typed AST -> C11. Also split-unit generation and bounds-check counters. | `codegen.go`, `vec.go`, `map.go` |
| `internal/codegen/llvm` | MIR -> LLVM IR + runtime shim; rejects unsupported MIR. | `llvm.go`, `irgen.go` |
| `internal/bindgen` | C header -> `extern "C"` Zexi declarations. | `bindgen.go` |
| `internal/registry` | `zexic add` catalog; each package is one `.zx` file. | `registry.go` |
| `internal/suggest` | Shared "did you mean" matching. | `suggest.go` |
| `internal/lsp` | JSON-RPC LSP over stdio: diagnostics, hover, definition, completion, symbols. | `server.go`, `positions.go` |
| `cmd/zexic` | Flag parsing, command dispatch, run cache, output formatting. | `main.go`, `runcache.go` |

The standard library is **not** a Go package: it is `internal/driver/std/*.zx`,
embedded with `go:embed` and resolved by `stdModuleAliases` in
`internal/driver/modules.go`. C that a module needs ships inside that module as
a `c """..."""` block; `TestStandardLibraryNeedsNoCompilerC` enforces this.

## 25.3 The data that crosses stages

- `ast.File` — parsed source. The loader mutates paths/names in place while
  rewriting modules, then merges all items into one file.
- `module` + `symbol` (`internal/driver/modules.go`, `isolate.go`) — the loader
  graph. `symbol.internal` is the unique C-facing name chosen by
  `assignInternalNames`.
- `sema.Info` — the typed program. The maps that matter most:
  - `Fns`, `FnOrder`, `Methods` — callable declarations, including
    monomorphized generic instances.
  - `Types` — inferred type per expression; codegen never re-derives types.
  - `Resolved`, `FnValues`, `Indirect` — call/function-value resolution.
  - `Closures`, `ClosureOrd` — lifted closure environments.
  - `TryMatches`, `PreludeMatches`, `PreludeTag` — desugarings shared by the
    checker and both backends.
- `sema.Info.ReachedFns()` — the single reachability definition. Both backends
  call it; do not add another used-function walk.
- `mir.Program` — per-function CFGs, one basic block list plus typed locals.
- `driver.Artifacts` — front-end output: C source or split units, extra C,
  link flags, and the sorted list of source files the loader read.

## 25.4 Where a change belongs

**New token / syntax**
1. `internal/token`: kind, spelling, keyword table if needed.
2. `internal/lexer`: scan it.
3. `internal/ast`: node and `Span`; add a `Walk` case in `internal/ast/walk.go`
   and a `Clone` case if the node is cloneable.
4. `internal/parser`: parse it.
5. `internal/sema`: check/infer/lower it; put the type in `Info.Types`.
6. `internal/codegen/c`: emit it. If MIR should support it, also extend
   `internal/mir/lower.go` and mirror it in the LLVM backend.
7. Add a driver test and, if it is user-visible, a docs example.

**New builtin method on `Vec` / `String` / `Map`**
- `internal/sema/vec.go`, `stringMethods` in `sema.go`, or
  `internal/sema/map.go`.
- `internal/codegen/c/vec.go` / `map.go` (and `codegen.go` for String).
- Update `docs/07-cheatsheet.md` if the surface is user-facing.

**New standard-library module**
- Add `internal/driver/std/<name>.zx`; if it needs a facade path, add it to
  `stdModuleAliases`.
- Keep its C in a `c """..."""` block in the same file; never add a driver-side
  C blob.
- Add a test that imports it and runs a representative call.

**New backend**
- Consume `mir.Program` (preferred) or `sema.Info`; use
  `Info.ReachedFns()` for pruning.
- Keep process concerns (temp files, invoking a linker) in `internal/driver`.
- Add `--emit=` and `--backend=` wiring in `cmd/zexic/main.go`.

**New diagnostic**
- Use `diag.New("Exxxx", ...)` with the span of the construct; add a fixture
  under `tests/errors/` when it is a user-facing error.

## 25.5 Test map and cost

- Unit-level: `go test ./internal/{lexer,parser,sema,types,ast,mir,lsp}`.
- End-to-end and toolchain: `internal/driver` (about 110 tests, compiles and
  runs programs, dominates `go test ./...`).
- CLI: `cmd/zexic` (flag parsing, run cache).
- Benchmarks: `go test ./internal/lexer -run '^$' -bench .` and
  `go test ./internal/driver -run '^$' -bench BenchmarkFrontEndHTTP`.
- `go test -short ./...` skips the long end-to-end builds; use it while
  iterating on the front end.
- Driver tests all use their own temp directories and reserve loopback ports,
  so they are independent; the suite is CPU-bound on `cc` invocations.

Current speed facts (2026-12, 2-core box):

- `go test ./internal/driver` takes about 2½ minutes: the driver tests compile
  and run programs, which is the slow part of the suite, not Go compilation.
- Driver tests run in parallel and default to `-O1` (`testOptions()` in
  `internal/driver/codegen_scoping_test.go`). `-O1` keeps release semantics
  (the debug overflow checks are only enabled at `-O0`) while compiling much
  faster than the production default `-O2`. Tests that care about the
  optimization level or overflow behavior pass an explicit `driver.Options`.
- Tests must not share global state (working directory, environment, fixed
  ports) to stay parallel-safe; each uses its own temp dir and reserves a
  loopback port.
- `zexic run` warm hits are ~3 ms; a cold miss pays one check-only front end
  plus the real front end and `cc`.

## 25.6 Known drift and rough edges

- **No separate HIR.** `sema.Info` is the typed, desugared, monomorphized
  program; the AST it points at is still the source AST.
- **The C backend is AST-based.** `internal/layout` and `internal/mir` exist for
  the day a backend needs machine layout, but the shipped C path does not use
  them.
- **LLVM covers a subset.** `codegen/llvm` rejects MIR it cannot lower; the C
  backend remains the reference path.
- **Split builds vs single builds** share `commonCFlags` now, so include dirs
  and warning flags cannot drift. Keep it that way.
- **`Vec::new()` needs an element type from context.** Writing
  `let mut v = Vec::new()` in a function returning `Vec<T>` still asks for an
  annotation; `Vec::<T>::new()` works. Found while writing `examples/tasks.zx`.
- **The run cache keys source files, `--csrc` contents, and `#[include]`
  headers resolved through `IncludeDirs`.** A header from the system search
  path is only named, not hashed; use `--no-cache` when iterating on one.
- **`docs/04` still names an `--emit=ast|hir|asm` surface** that the CLI does
  not fully expose; today `emit` supports `c`, `mir`, and `llvm`.
