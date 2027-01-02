# Next steps

Where the language is, what it does well, and the work that would move it
forward most. Ordered by value per unit of risk, not by ambition.

## Where things stand

- **`zexic run` reuses a built binary.** The cache is content-addressed over
  the compiler version, the effective flags, every source file the loader read
  (entry points, imports, `mod` files), extra `--csrc` contents, and the C
  compiler's identity. A hit execs the stored binary; a miss builds once and
  publishes atomically. `--no-cache` skips it, and `ZEXI_CACHE_DIR` moves it.
  Measured on `examples/hello.zx`: 81 ms cold, 3 ms warm.
- **Bounds checks are elided where they are provably dead.** The C backend
  proves a `for i in 0..hi` index is in range when `hi` is constant and the
  receiver is a fixed array of at least `hi` elements, or when `hi` is the
  length of the same shared slice; assigning the loop variable or the slice
  (or taking `&mut` of it) drops the proof. `--report-bounds` prints
  `N elided, M kept`. `bench/bounds` is the target: 2 of 2 checks elided, and
  at `-O0` the loop went 1.48 s → 0.83 s (1.78×) at scale 4. At `-O2` GCC
  already removes this shape, so the row is unchanged there.
- **The benchmark harness compares three languages at three sizes.**
  `bench/run_bench.py` builds the Zexi, C, and (when `rustc` exists) Rust
  twins of each benchmark, runs a warmup plus `--reps` timed rounds, reports
  whole-process time and peak RSS, refuses to rank differing checksums, and
  writes both `results.md` and `results.json`. See `bench/README.md`.
- **C libraries install with one command.** `zexic add` writes a bound module
  (`sqlite`, `zlib`, `crypto`, `curl`, `microhttpd`) into the project's `lib/`,
  reporting whether the system half is installed by compiling and linking a
  probe. A package is one `.zx` file, so it is readable, editable, and
  committable; there is no manifest and no registry server. See
  `docs/19-modules.md`.
- **Closure environments are freed.** `fn` values are `Copy` but need a
  destructor: copying one retains its record, dropping one releases it, and the
  last release runs the generated drop glue for the captures before `free`.
  Owning captures now move into the environment instead of being shallow-copied
  into it. `scripts/leaks.sh tests/closures.zx` is clean. See
  `docs/15-closures.md` §15.5.
- **`eprint`/`eprintln` are builtins**, and `&[T; N]` / `&mut [T; N]` index like
  the array they point at, so a buffer a C function filled can be read back
  (previously `E0608`).
- **`Option`/`Result` have their everyday methods.** `unwrap`, `expect`,
  `unwrap_or`, and the tag tests `is_ok`/`is_err`/`is_some`/`is_none` are
  compiler builtins defined by the `match` they desugar to, so extractors
  consume their receiver (`E0382` on a second `unwrap`) and the tag tests only
  read it. `panic(msg)` is the `never`-typed counterpart they need. There is no
  `impl` block to write, so nothing in the prelude enums can drift.
- **A borrow can become a pointer.** `&buf as *u8`, `&mut n as *mut i64`,
  `str as *u8`, and `*T` ↔ integer are the one explicit way to make a raw
  pointer, which is what a C function that writes back through a borrow needs.
  The pointee must match (`E0308` otherwise), an array borrow decays to its
  first element, and there is still no pointer dereference in Zexi — the type is
  checked on the C side. This was the last known "cannot express it" gap.
- **A function body can be written in C.** `c """..."""` in body position
  compiles that body inside the program's one translation unit: parameters keep
  their source names and their Zexi C types, the C compiler checks them against
  the generated typedefs, and it inlines across the boundary for free. It is the
  fifth rung of the extension ladder (`docs/17-extending.md` §17.3b) and the one
  that most obviously spends the [single-unit design](docs/18-one-translation-unit.md).
- **A borrow reads like the value it points at.** `&T` resolves method calls on
  the pointee, comparisons read through it (`n > 7` for `n: &i64`, `s == "b"` for
  `s: &String`, including `&String` against `&String`), and `println` prints it.
  That is what makes `v.each(|s: &String| ...)` usable: `Vec`'s closure helpers
  (`each`, `count`, `any`, `all`) now accept a closure that *borrows* the
  element, so a `Vec<String>` can be visited without copying or moving.
- **An f-string hole holds a real expression.** Nested string and char
  literals, nested braces, and nested interpolations (`f"{"inner"}"`) no longer
  end the outer literal early — the scanner tracks hole depth and the quoting
  inside it.
- **Borrows to locals are checked.** `internal/sema/borrow.go` collects a loan
  (owner + holder) for every reference made in a function body and judges them
  afterwards: returning a reference to a local is `E0515`, storing one in a
  place that outlives its lender is `E0597`, and writing to a local while a
  reference derived from it is still read is `E0499`. A loan ends at its
  holder's last use, so `let t = s.as_str(); use(t); s.push(..)` stays
  accepted. The gaps it does not cover are listed in `docs/03` §3.3, and the
  reason they need lifetimes rather than a bigger pass is `docs/27` §27.2.
- **A `return` inside a closure leaves the closure.** `return` and `?` inside a
  lambda body used to be checked against the *enclosing function's* return
  type, so `apply(|s| { return s + 1; })` in `main` was rejected with "this
  function returns `()`". They now target the closure, the locals a closure
  owns are dropped on that path, and both are pinned by tests.
- **A temporary is freed in every position.** Match-arm values, `break` values
  and the operand of `?` (`let v = f(mk().as_str())?`) bound a temporary inside
  a statement expression that nothing could free; they are now hoisted into the
  arm, the loop body or the match block and released with it.

- **Self-extension works.** A library adds native code with `c """..."""`,
  `#[link("name")]`, `#[link_dir("path")]`, `#[include("header.h")]`,
  `extern "C"` and `#[no_mangle]`. The compiler holds no C for the standard
  library: `sys`, `regex`, `json`, `net`, `http`, and `thread` each ship their
  C inside their own `.zx` file, and `TestStandardLibraryNeedsNoCompilerC`
  fails if any of it moves back into the driver. See `docs/17-extending.md`.
- **The server survives hostile input.** Oversized heads get `431`, malformed
  ones `400`, oversized bodies `413`; a connection that sends nothing is dropped
  after 250 ms and a slow head after 1 s; responses are drained out before the
  close so a reset cannot swallow them. See `docs/08-networking.md` §8.7.
- **Closures, worker pools, JSON, HTML, and a folder-based web layer** are in,
  with tests (`go test ./...`, the doc-example gate, and the examples folder).
  Closures may now *call* a captured handler (a `fn(..)` value read from the
  enclosing scope is carried in the environment), which is what makes
  `spawn(|| ...)` wrappers and Result-returning handlers possible.
- **The thread boundary is checked.** The public `thread` entry points carry
  `#[send_boundary]`: a closure passed to them must capture only `Send` values
  (`E0700` otherwise), and a stored `fn` value is rejected because its captures
  cannot be seen. Richer values cross through `i64` handles (`Shared<T>`,
  `TypedChan<T>`), which stay `Send`. See `docs/11-concurrency.md` §11.1.
- **Handlers can fail.** `get_result`/`post_result`/... and the `add_result`
  family accept `fn(&Request) -> Result<Response, String>`; `Err(e)` becomes a
  logged 500 and the message never reaches the client, and `?` propagates a
  lookup failure to that turn without a match at every step.
- **Templates compose.** `web::page_text(name, values)` returns the rendered
  body as a `String`, and a `templates/_layout.html` whose `{{@@content@@}}`
  slot exists wraps the page in it — substitution only, no second language.
  `{{name}}` substitution is unchanged.
- **Buffers are borrowed, not copied.** `[T]`, `&[T]`, and `&mut [T]` are a
  two-word `(ptr, len)` value: `&[T; N]` unsizes, `a[lo..hi]` takes a sub-slice
  without copying, `for x in slice` yields elements by value, and indexing is
  bounds-checked. `String::push_bytes`/`as_bytes` and `str::as_bytes` bridge
  owned text and borrowed bytes.
- **I/O errors are values.** `sys` is the POSIX substrate (`errno`, `IoError`,
  byte I/O, files, environment, clocks); `io` and `fs` build on it and return
  `Result<_, IoError>`, so a missing file is `Err(NotFound)` rather than the
  same empty string as an empty file.
- **The standard library speaks bytes natively.** `text`, `codec`, and `html`
  are written over `&[u8]`: every encoder, checksum, escaper, and search has a
  `_bytes` twin, decoders return `Result` so bad input is not empty output, and
  no scan copies its input first — passing a `String` means lending its bytes.
  The buffer shims in `net`, `http`, `json`, and `sys` push whole slices instead
  of walking byte by byte. The move checker also understands a branch that
  returns: a value returned from an `if` or `match` arm is no longer reported as
  moved on the path that continues past it.
- **Borrowed map lookups and in-place updates.** `HashMap<String, V>` has
  `get_str`/`contains_str` that hash and compare over the borrowed bytes, so a
  template lookup no longer allocates a key for every `{{name}}`.
  `get_mut`/`get_mut_str` return `Option<&mut V>` so an existing value is
  updated without cloning and reinserting, and a `String` key's slot stores
  only `(ptr, len)` (24 bytes total with an `i64` value, matching the C twin).
- **JSON reads borrow by default.** `json::Value::get`/`item`/`value_at`
  return `&Value` and `get_str`/`text`/`key_at` return `str`, so walking a
  document copies nothing; `json::parse` reads its input as `&[u8]` instead of
  copying it into a `String`. Call `.clone()` or `String::from(...)` for
  ownership.
- **A `match` on a borrowed enum binds a pointer, not a copy.** `match self`
  through `&self` (or any `&T`/`*T` scrutinee, a dereference, or a field of one)
  now matches the referent in place: `ref s` in a pattern borrows the payload
  instead of moving it out (`E0507`), `ref mut s` borrows exclusively through a
  `&mut`/raw-pointer path (`E0596` otherwise, like a `&mut` method call), and
  `ref` works in `if let` and `while let` too. The old lowering shallow-copied
  the enum per match; the discard-per-arm copy is gone entirely.
- **A function's locals are dropped before its implicit `return 0`.** A `main`
  (or any valued function ending by falling off its end) had its destructors
  emitted *after* the implicit `return` as unreachable C, leaking every
  owning local at exit — caught by `scripts/leaks.sh`. A function body that
  reaches an explicit `return` always runs its destructors there first; the
  closing frames then re-emit the drops as dead code after the `return`
  (unreachable C, harmless).
- **A project is a tree of files, and diagnostics help you name the right one.**
  `mod`, `use`, `import`, aliases, `pub` re-exports, inline modules, and folder
  packages are one loader; a directory entry (`zexic run .`) derives the project
  root and loads only what is reachable. Spelling mistakes now get a consistent
  "did you mean" hint for files, module items, functions, fields, methods,
  variants, and types, and privacy/import errors say what to change. See
  `docs/20-projects-and-modules.md` and `examples/project/`.
- **Safe code has a defined lowering.** Integer shifts are checked in every
  profile (`E0073` for a constant count outside the width, a panic for a
  run-time one) and `<<=`/`>>=` use the same check; bitwise operators are
  integer-only; division, remainder, and the signed `min / -1` case panic
  instead of trapping; float → integer and narrowing `f64 as f32` casts panic
  when C's conversion would be undefined. `scripts/ubsan.sh` sweeps every
  shippable program's generated C through UBSan at `-O0` and `-O2` and fails
  on the first runtime error.
- **Verification in place:** unit tests, an end-to-end demo site, ASan/UBSan
  builds, a truncation fuzzer over every `.zx` file, and adversarial socket
  probes. The worker pool's `map` no longer loses a batch when the queue
  wraps: it banks its results at the real wrap point, measured against the
  queue's actual occupancy (including jobs an earlier caller left queued).

## 0. The road to 1.0 — ordered gates, each with an exit criterion

The compiler is useful today, but "mature" is a promise about what will not
break. These gates are ordered: each one makes the next measurable, and none is
closed by a feature landing without its check. The state that makes gate 1 the
first gate: CI does not yet run on two architectures, the benchmark report is
generated by hand rather than compared against a baseline, and the fuzzers in
gate 3 do not exist. (Two failures this document used to open with were
re-probed and are gone rather than merely quiet: all 19 loopback HTTP tests —
server, client, keep-alive, budget, trickle, worker pool — pass, `scripts/leaks.sh
tests/closures.zx` reports `clean`, and `scripts/ubsan.sh` is clean at `-O0` and
`-O2`. Neither claim was true at this commit; do not treat a line here as
evidence without re-running it.)

**Gate 1 — a test signal that cannot lie.**

- Make `go test ./...` green in CI on Linux amd64 and arm64, including the HTTP
  round-trip, worker-pool, and `net` tests. If a test needs a network namespace
  or a privileged port, the test must create what it needs or the failure must
  be an explicit skip; "fails in this environment" stops being acceptable.
- Add `go test -race ./...` for the runtime files and a nightly `-count=50` run
  for the flaky-prone packages (`internal/driver`, `internal/mir`, `cmd/zexic`).
- Keep the doc-example gate (`scripts/check_doc_examples.py --run`) and the
  ASan/UBSan sweeps in CI; a doc block that stops compiling should fail a PR.
- Exit: a red build always means a real regression, and a green build on two
  architectures means the same thing.

**Gate 2 — memory that a long-running process can trust.**

- Give the closure environment a release path (`zx_clo_release`), deciding
  first whether a copied `fn` moves or bumps a count (§2 has the design note).
- Replace the print-only temporary drop with statement-scoped drops plus escape
  information, so `let s = t.as_str()` stops keeping `t` alive without creating
  a dangling borrow.
- Add the whole corpus to `scripts/leaks.sh` and fail CI on any nonzero leaked
  byte count. A new leak should be a build failure, not a paragraph in a doc.
- Then measure peak RSS on `bench/strbuild` and `bench/sort`; `Vec`/`HashMap`
  already free correctly, so this phase is about shrink-on-clear and table
  release, not correctness.
- Exit: the ASan corpus reports 0 bytes leaked and no sanitizer errors, and the
  benchmark RSS column stays within 1.25× the C twin.

**Gate 3 — soundness under generated input.**

- Keep the existing truncation fuzzer, and add a differential fuzzer that runs
  the same generated program through the C backend and the MIR interpreter and
  compares output and exit status. This is the cheapest way to find the codegen
  divergence that hand-written tests miss.
- Define and test the panic contract: every checked operation either succeeds
  or exits with a documented status and a diagnostic that names the operation;
  no undefined behavior may be reachable from safe code. `scripts/ubsan.sh` is
  the current evidence, not a proof.
- Add a regression test for every soundness bug fixed, in the shape that would
  have caught it (the bounds-fact alias test added with BCE is the model).
- Exit: 24 hours of differential fuzzing with no mismatch and no sanitizer
  report, and every fixed soundness bug has a named regression test.

**Gate 4 — concurrency that degrades fairly.**

- Finish §1: poll pending partial heads between accepts, add
  `zxn_recv_available`, and expire with `408`. The acceptance test is the one
  already written down: a stalled head must not delay a normal request by more
  than one poll interval, not `n / workers × timeout`.
- Decide the `Send`/`Sync` story before widening `spawn`: **done** — the
  `#[send_boundary]` attribute marks the public `thread` entry points, and the
  checker rejects a lambda capture that is not `Send` (`E0700`) or a stored
  `fn` value whose captures are not visible (§7). Handles (`i64`) remain the
  way to send richer values.
- Exit: the HTTP fairness test passes at 2 and 8 workers, and `-race` is clean
  on the server and pool tests.

**Gate 5 — a language surface that is closed enough to document.**

- Pick the 1.0 surface and write it into `docs/02-language-spec.md` as normative
  text: today that means no traits, no `dyn`, no user `Drop`, no lifetimes, and
  a documented borrow model. Anything listed as "not yet implemented" in
  `docs/05-roadmap.md` is explicitly out of 1.0 unless it is promoted here.
- `for s in &v` / `for s in &arr` now binds `&T` to the live element, so a
  `Vec<String>` can be visited without a copy. `&mut` iteration is rejected with
  `E0900` until the borrow-checked protocol in §8 exists. `Vec::fold` now folds
  owning elements through a borrowed element parameter and an owned accumulator.
- Turn every example in `docs/` and `examples/` into a conformance case whose
  output is checked, not just compiled.
- Exit: the spec and the compiler agree on every normative sentence, and no
  error code is reachable only by reading the implementation.

**Gate 6 — performance measured against a baseline, not a memory.**

- Turn `bench/results.json` into a checked-in baseline and make the harness
  compare against it (`--baseline`), failing on a regression beyond a stated
  tolerance. Today the report is regenerated by hand, so a slowdown can land
  unnoticed.
- Widen bounds-check elimination only where there is a benchmark that shows the
  win: indexes derived from a proven range (`a[i + 1]`) and slices reached
  through a field or a call. The fact analyser already covers guards, `Vec`
  locals and nonzero lower bounds. Keep the current rule that a fact dies on
  any write to its index or length local, and on a resizing method call.
- Measure the distance to C on every row at `-O2`; the current gaps (sort 596 ms
  vs 543 ms at scale 4, bounds 41 ms vs 32 ms) are the working list. Investigate
  before optimizing: some of the gap is `String`/`Vec` call overhead, which is
  Gate 2 and inlining work, not a codegen trick.
- Exit: every benchmark row is within 1.25× of its C twin at `-O2`, or the
  remaining gap has a written cause and an owning step.

**Gate 7 — tooling and distribution that a stranger can use.**

- `zexi fmt` and a complete LSP (completion, go-to-definition, rename, code
  actions) driven by the same analysis the compiler uses; no second parser.
- Debug info: emit `-g` line tables that map generated C back to `.zx` spans so
  a debugger and a panic report point at source.
- Versioned releases with prebuilt binaries for Linux amd64/arm64 and macOS,
  an install script, and a `zexic --version` that matches the tag. Add a Windows
  build or state plainly in the README that Windows is unsupported.
- Exit: a clean machine can install a tagged release, build `examples/site`,
  and run the test suite without reading a contributor doc.

**Gate 8 — the 1.0 declaration.**

- Freeze the language and the CLI; every subsequent breaking change needs a
  deprecation window and a migration note.
- Publish a stability policy: which parts of `docs/` are normative, how error
  codes are versioned, and what counts as a security bug (memory unsafety,
  sandbox escape through `c """..."""`, or a panic that corrupts output).
- Tag `v1.0.0` only when gates 1–7 are closed and the release checklist is in
  the repository, not in someone's head.

## 1. A connection engine that cannot be stalled — done

Landed (2026-10-31, measured in `bench/http-results.md` on a 2-core box):
HTTP/1.1 keep-alive in every serve loop (≈2–4× close-mode throughput at
concurrency ≥ 8; 33k–54k req/s tiny-body across runs), `TCP_NODELAY` on
all sockets (fixed a 40 ms delayed-ACK stall: 23 req/s → 12k+ req/s at c=1),
prompt `400` + close for a stalled partial head (was: answer, then a 5 s
keep-alive idle hold), request-counted pool budgets with a non-blocking listener
(fixed a poll/accept race that hung budget shutdown with workers > 1), and a
repeatable harness (`bench/http_load.py` + `bench/http_bench.zx`).

Compared against a raw C twin (`bench/http_bench.c`, `--server c`): same
throughput ballpark and same ~1 MiB RSS, but the zexi server uses ~1.8× more
CPU per request (0.76 vs 0.42 cores sustained at ~40k req/s) — the parser/
`String`/dispatch overhead the microbenchmarks measure in isolation
(`bench/http-c-results.md`, docs/08 §8.7).

Fairness landed (2026-12-06). The serving engine is now C, inside `http.zx`'s
inline block: `zxh_engine_run` owns accept, `poll`, partial-head buffering, and
the worker threads. A head is accumulated with `zxn_recv_available`
(`MSG_DONTWAIT`, added to `net`) in the poller and only handed to a worker once
its `\r\n\r\n` terminator has arrived, so a trickling client costs a poll slot,
not a worker. A head that starts but never finishes gets `408 Request Timeout`
at its deadline; an oversized one gets `431`; EOF mid-head still gets `400`.
Request handling itself stayed in Zexi: the C worker calls the generated
`Router::serve_one_with_head`, so handlers, hooks, mounts, and templates are
unchanged. `scripts` and `bench` numbers:

| 8 stalled half-heads | before | after |
| --- | ---: | ---: |
| probe latency, 2 workers | 4430 ms | 1 ms |
| probe latency, 8 workers | 1082 ms | 1 ms |

Quick-run keep-alive throughput also improved at moderate concurrency (c=8:
~10k → ~13k req/s), with the same ~2 MiB RSS. The 100-request-per-connection
cap still makes the load harness reconnect and counts as pre-existing client
errors; it is not a fairness regression. `TestTricklingHeadCannotHoldWorkers`
pins the one-poll-interval bound with 8 tricklers on 2 workers.

## 2. Free what we allocate — closure leaks and borrowed temporaries done

`scripts/leaks.sh <prog>` builds a program with AddressSanitizer and
LeakSanitizer and prints the summary, so the state is a number:

```sh
$ scripts/leaks.sh tests/vec.zx
tests/vec.zx: clean (no leaks, no sanitizer errors)

$ scripts/leaks.sh tests/closures.zx
tests/closures.zx: clean (no leaks, no sanitizer errors)
```

Both leaks previously reported here are closed:

- **Closure environments are released.** A `fn` value is `Copy` and needs a
  destructor — the one type that is both. Its record carries a reference count
  and a destructor for its captures: `zx_clo_retain` on a by-value copy,
  `zx_clo_release` from the generated `Drop` glue for `fn(..)` types, and a
  generated per-environment destructor that drops each capture in reverse order
  before `free`. Static records for named functions and non-capturing closures
  use `rc = -1` and ignore both operations. Captures of owning values are now
  *moved* into the environment (`zx_move_<T>`), so the enclosing binding's drop
  cannot free the same buffer; `fn` captures are retained. Indirect-call
  temporaries (`maker(n)(x)`, `handlers[i](x)`) and the `Vec` closure-helper
  loop also release the reference they take. A C body taking a `fn` parameter
  must call `zx_clo_release` itself — the test suite pins one such case.
- **A `String` borrowed out of a temporary is dropped at the end of its
  statement.** A method returning a borrow of a temporary receiver (`as_str`,
  `as_bytes`) now schedules the receiver's drop with the statement-scoped
  temporary list. The previously leaky shape runs clean:

  ```sh
  $ echo 'fn main() { println((String::from("a") + "bc").as_str()); }' > /tmp/l.zx
  $ scripts/leaks.sh /tmp/l.zx
  /tmp/l.zx: clean (no leaks, no sanitizer errors)
  ```

A third family is closed too: a temporary used in a **value position** that
stores the result somewhere else — a `match` arm's value, a `break` value, or
the operand of `?` — used to be bound inside `({ ... })` with no destructor in
scope. Those temporaries are now hoisted into the arm block, the loop body or
the match block and dropped with it (`scopedValue` in
`internal/codegen/c/codegen.go`), which also fixed the `?` case's "variable
used outside its block" C error.

All of it is pinned by ASan tests in `internal/driver/leak_test.go`; the
closure cases cover a moved owning capture, a copied `fn` value, an inline
returned closure, and a C-body parameter. `TestLeakCorpus` runs the same
sanitizer build over the clean-control programs, so a new leak cannot grow
unnoticed.

Still open, in order of value:

1. A temporary whose borrow *escapes* into a container or an outer variable is
   still leaked rather than rejected (the codegen cannot decide, and guessing
   would dangle). `docs/27` item 3 is the real fix.
2. Tune `Vec`/`HashMap` (shrink on `clear`, free the table on scope exit) — they
   are not the current leak.

A `fn` value handed to C that keeps it (`thread::spawn`, `Pool::submit`) crosses
as an owned reference: the caller retains it at the call site and the stdlib's C
code in `internal/driver/std/thread.zx` calls `zx_clo_release` when the entry
finishes, or on the submit/spawn failure paths. Named-function records are
static (`rc = -1`) and ignore both operations.

## 3. Errors that a request handler can return — done

`get_result`/`post_result`/... and the `add_result` family accept
`fn(&Request) -> Result<Response, String>`; `Err(e)` becomes a logged 500 whose
message never reaches the client, and `?` propagates inside any handler. The one
piece that belonged here — a compile-time complaint about a non-`Send`-able
capture — is now tracked in §7, because it needs the spawn machinery there.

## 4. Templates without a template language — done

`page_text(path, values)` renders `{{name}}` substitution into a `String`, and a
`templates/_layout.html` whose `{{@@content@@}}` slot exists wraps the page.
Substitution only, no second language. Layouts that need a value computed per
request go through `page` returning a `Response`; nothing further is planned.

## 5. Reach further out of the language — done, one gap

**Done:** `#[link("name")]`, `#[link_dir("path")]`, and `#[include("header.h")]`
work, and the bindings that used to be "still to do" now ship: `zexic add`
installs `sqlite`, `zlib`, `crypto` (OpenSSL digests/HMAC), `curl`, and
`microhttpd` into the project's `lib/`, each carrying its own C and its own
extern declarations (`docs/19-modules.md`). `sqlite`, `zlib`, `crypto`, and
`curl` are exercised against the real system libraries by
`internal/registry`'s end-to-end tests.

**Done:** `extern "C"` variadics. `extern "C" fn printf(fmt: str, ...) -> i32;`
declares a `printf`-shaped API directly: the parser accepts `...` as the last
parameter of an `extern` declaration (E0202 elsewhere), sema marks the `Fn`
variadic and requires only the fixed parameters (E0061 when missing) while
checking each extra argument against its own type, and codegen emits `...` in
the C prototype so the C compiler applies the default promotions (`f32` →
`double`, narrow ints → `int`). `zexic bindgen` emits the `...` tail for
variadic header functions too. Covered by `tests/c_variadic.zx` and the error
fixtures in `tests/errors/`.

## 6. Language gaps worth closing

Collected while writing the library, each small, each has bitten. Each row was
re-checked against the current compiler rather than trusted: some were fixed
this round (`Vec` closure helpers, variadic `push_str`, and the `ref` binding),
two turned out to be stale claims (they already work), and the rest are
still open.

| Gap | State |
| --- | --- |
| `Vec` closure helpers (`each`, `count`, `any`, `all`) needed `Copy` elements | **fixed** — a closure may take `&T` and borrow each element in place |
| `while` conditions could not allocate | **stale claim** — a temporary owner in the condition works (`while (String::from("ab") + "c").len() > 0 && n < 2 {}`); the generated loop drops it per iteration |
| Matching an enum through a borrow reported `E0507` | **stale claim** for `Copy` payloads — `match s { Shape::Circle(r) => … }` on `s: &Shape` binds by value and works. The real restriction is binding an *owning* payload, listed below |
| `HashMap::get` allocated a key per lookup | **fixed** — `get_str`/`contains_str` hash the borrowed bytes; `get_mut`/`get_mut_str` update in place and `String` keys keep a compact `(ptr, len)` slot |
| A `Vec` could not be passed where a slice was wanted | **fixed** — `&Vec<T>` / `&mut Vec<T>` unsize to `&[T]` / `&mut [T]` (the headers share `(ptr, len)`), so `sort::i64(&mut v)`, `sort::by_i64(&mut v, …)`, and any `&[T]` parameter accept a `Vec` directly |
| `sort::by_i64` broke qsort's comparator contract | **fixed** — with a caller `less`, the comparator returned only `-1`/`+1`, so no pair ever compared equal and the result depended on libc internals; it now asks the predicate both ways |
| Appending a number to a `String` allocated | **fixed** — `String::push_int` / `push_uint` / `push_float` write the digits in place, reusing the receiver's buffer (the runtime already had them; only the method table was missing) |
| `Vec::fold` over owning elements | **fixed** — the element parameter can borrow in place (`|acc: String, x: &String| …`) and the owned accumulator is moved into the closure and back out, so the value it replaces is dropped; `TestVecFoldOwning` covers reuse, replacement and the empty case |
| `for x in v` copies each element | **fixed for the common case** — `for s in &v` (and `for s in &arr`) binds `&T`, so a `Vec<String>` is visited without a copy; `&mut` iteration is still `E0900`, and a bare `for s in v` remains `E0507` for owning elements |
| No `ref`-style pattern | **fixed** — `ref s` binds a shared reference and `ref mut s` an exclusive one, borrowing the payload in place; `ref mut` needs a `&mut` (or raw pointer, or the match's own ownership) along the path, `E0596` otherwise. A borrowed match now binds a pointer to the referent instead of copying the enum, and `ref` works in `if let` / `while let` too. `let ref` and `for ref` are still rejected (`E0900`) |
| Variadic string building | **fixed** — `push_str` takes one or more arguments (`s.push_str("a", "b", "c")`); each is appended in order and a `String` argument is borrowed, not moved |
| `io::read_line` does one `read` syscall per byte | **fixed** — `use bufio;` provides a Go-style `Reader` with an 8 KiB C window; `read_line` refills only when the window runs dry (docs/24-c-backed-stdlib.md) |
| `str` is C-ABI-shaped at the boundary | **open, and now the top item** — NUL-terminated with no independent length, so every call that takes a `str` calls `strlen`. That tax is measured at 1.27–1.30× the C twin in `strings`, `text` and `path_url`; `docs/27` §27.1 makes the case for `(ptr, len)` and names it the first piece of work |
| A reference could outlive what it points at | **fixed for locals** — `internal/sema/borrow.go` rejects returning a reference to a local (`E0515`), storing one where it outlives its lender (`E0597`), and writing to a local while a reference into it is still read (`E0499`). A borrow stored in a container, kept by a callee, or derived from a parameter is still untracked: that needs lifetimes (`docs/27` §27.2) |
| `return` inside a closure was checked against the enclosing function | **fixed** — `return` and `?` now target the innermost closure, and the locals a closure owns are dropped on that path |
| Pointer identity comparison | **not a gap by choice** — a comparison through a borrow compares values, never addresses; two `*T` cannot be compared at all. Use integer addresses if that is what you mean |

## 7. Multi-threading, next layer — Send boundary done, rest open

- **Done:** the `Send` story. `Shared<T>` is the read-only-after-start guard
  (`shared_new`/`shared_clone`/`shared_get`/`shared_drop` in `thread.zx`), and
  `#[send_boundary]` marks every public thread/pool entry point. At such a
  call the checker accepts a named function or a lambda whose captures are all
  `Send`, and reports `E0700` for an owning (`String`/`Vec`/`Map`), borrowed,
  pointer, or `fn` capture, or for a stored `fn` value whose captures cannot
  be seen. `sema_test.go::TestSendBoundary` pins both sides. The last leak in
  the runtime path — a spawn that runs out of thread slots without releasing
  the retained closure — is closed too.
- Still open: `spawn` takes a function and integers; closures are legal, so a
  `spawn(|| ...)` wrapper that packs an environment is a natural fit.
- Still open: cancellation — a worker should be able to abandon a request that
  has run past a deadline.

## 8. Things that stay out of scope for now

- A renderer or template engine (the folder-and-`page` approach covers the
  cases we have).
- TLS. `#[link("ssl")]` plus a small binding is the intended route; doing it in
  the language today would mean implementing a protocol, not using one.
- Windows. The C blocks are POSIX; a Windows port means per-platform blocks,
  which the inline-C mechanism now makes possible without touching the driver.
- A borrow-checked iterator protocol (`for s in &mut v`, custom iterators).
  Shared-borrow iteration over `&Vec` and `&[T; N]` is now a compiler-known
  form; widening it to mutable iteration or a user type needs a trait, or an
  equivalent hand-rolled protocol the compiler knows about.

## 9. Beating C, not just catching up

The standard library is at or ahead of the C twin on three of its thirteen
benchmarks and within 1.25× on six more (`bench/results.md`); four are
between 1.30× and 2.0× behind. Closing that is a sequence of known taxes, not
research: `str` as `(ptr, len)` instead of `strlen`, an entry API for
one-probe insert-or-update, and a bounds-check proof that understands more
slice and `Vec` shapes. `docs/27-surpassing-c.md` prices each of them and
gives the order.

Beyond parity, four things a safe language can do that C cannot, all of which
need the work above first:

| Lever | Why C cannot match it | What it needs |
| --- | --- | --- |
| `restrict`/`noalias` on `&mut` parameters | C source cannot prove that two `char *` do not alias; the language can, and GCC optimises accordingly | lifetimes across calls |
| Niche layouts (`Option<&T>` = one pointer, `Option<Vec<T>>` = null `ptr`) | hand-written C pays the tag by convention, not by proof | the borrow checker plus layout work |
| Whole-program devirtualisation of `fn` values | a C library receives a function pointer it cannot inline into | MIR inlining, which the single translation unit already makes possible |
| PGO as a build flag (`--pgo`) that instruments and rebuilds | C needs build-system surgery that almost nobody does | driver work, mostly wiring |

## How to verify a change here

```sh
go build ./... && go vet ./... && go test ./...
python3 scripts/check_doc_examples.py --run     # every doc block compiles/runs

zexic run tests/cinline.zx        # inline C, #[link], #[no_mangle]
zexic run tests/c_body.zx         # a function body written in C
zexic run tests/pointer_cast.zx   # &t as *T
zexic build bench/bounds/bounds.zx --report-bounds  # 2 elided, 0 kept
python3 bench/run_bench.py --only bounds  # three sizes, Zexi vs C (vs Rust)
zexic run --no-cache examples/hello.zx    # bypass the warm-run cache
zexic run tests/vec_visit.zx      # visiting a Vec<String> by borrow
zexic run tests/prelude_methods.zx  # unwrap / is_ok / panic
zexic run tests/ref_pattern.zx   # ref / ref mut bindings borrow payloads

scripts/leaks.sh tests/closures.zx   # ASan + LeakSanitizer summary
scripts/leaks.sh tests/vec.zx        # ... and a clean control
scripts/ubsan.sh                     # UBSan sweep over every shipped program
scripts/ubsan.sh tests/shift.zx      # ... or one program
```

`scripts/leaks.sh` builds the program as one translation unit with
`-fsanitize=address` and prints either `clean` or the leak summary, so §2 has a
number to move rather than a feeling to argue about.
