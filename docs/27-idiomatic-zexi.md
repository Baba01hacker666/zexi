# 27. Writing idiomatic Zexi

This chapter collects practical choices for production-style Zexi programs. It
complements [26. Writing Zexi](26-writing-zexi.md): chapter 26 teaches the
language step by step; this one focuses on choosing the safest, most direct
library and language feature for a task. Zexi is still evolving, so treat the
compiler and the embedded sources in `internal/driver/std/` as the executable
reference when an older example disagrees.

## 27.1 Prefer the standard library before adding a dependency

Most day-to-day work is already covered by embedded modules. Import only what
you use; they are compiled into the program, so there is no package download or
runtime dependency.

| Task | Reach for | Notes |
| --- | --- | --- |
| Text search and ASCII transformations | `text` | Offsets are byte offsets; case conversion is ASCII, not Unicode case folding. |
| Binary comparisons and search | `bytes` | Works on arbitrary `&[u8]`, including NUL and invalid UTF-8. |
| Files and console input | `fs`, `io`, `sys` | Operations that can fail return `Result`; inspect or propagate errors. |
| Paths and recursive traversal | `path` | Lexical path operations are not filesystem security checks. |
| JSON and HTML | `json`, `html` | Build typed JSON values; HTML helpers escape by default. |
| HTTP and websites | `http`, `web` | `web` is the small site-oriented facade; use `http` for lower-level control. |
| Sorting and command-line flags | `sort`, `flag` | Give a module a qualifier when its short names collide with yours. |
| Time, logging, CSV, buffered I/O, processes | `time`, `log`, `csv`, `bufio`, `process` | Go-inspired APIs are available without pulling in Go or C libraries. |

The [standard-library reference](16-stdlib-reference.md) documents exact
signatures and limits. For example, use `bytes` rather than sending binary data
through text helpers:

```zx
use bytes;
use codec;

fn main() -> i32 {
    let frame: [u8; 5] = [0, 65, 0, 255, 65];
    let marker: [u8; 2] = [0, 255];
    println(bytes::index(&frame, &marker));
    println(bytes::count(&frame, &marker));
    println(codec::hex_encode_bytes(&frame));
    0
}
```

```
2
1
004100ff41
```

These are byte offsets, not character indices. Empty-needle rules are
intentional: `bytes::index` returns zero, `bytes::last_index` returns the haystack
length, and `bytes::count` returns zero. See [the implementation](../internal/driver/std/bytes.zx)
for the complete API.

## 27.2 Make failure explicit at the boundary

Use `Result` when an operation can fail. Handle the error where you can add
context, or return it to a caller whose error type matches. Reserve `unwrap()`
for an invariant that is truly guaranteed; input, filesystem, network, and
configuration boundaries are not such invariants.

<!-- check-only -->
```zx
use fs;
use sys;

fn show_file(path: str) -> i32 {
    match fs::read(path) {
        Ok(contents) => {
            println(contents);
            return 0;
        }
        Err(err) => {
            eprintln("cannot read " + path + ": " + sys::message(err));
            return 1;
        }
    }
}

fn main() -> i32 {
    if arg_count() < 2 {
        eprintln("usage: show-file PATH");
        return 2;
    }
    return show_file(arg_at(1));
}
```

For a reusable function, use `?` when the same error type is meaningful to the
caller:

```zx
use fs;

fn load_text(path: str) -> Result<String, IoError> {
    let contents = fs::read(path)?;
    return Ok(contents);
}
```

A `Result` is not a logging instruction: a low-level helper should usually
return it unchanged, while the command or request handler decides how to
explain it. `Option` is appropriate for an expected absence (a missing map key
or an optional flag), not for swallowing an I/O error.

## 27.3 Keep ownership visible and borrow for inspection

Owning values move. Borrow them when reading, and clone only when a second
owner is actually needed. `HashMap::get` and `get_str` return optional borrows;
match them instead of extracting blindly:

```zx
fn describe(counts: &HashMap<String, i64>, name: str) -> String {
    match counts.get_str(name) {
        Some(count) => return f"{name}: {count}",
        None => return f"{name}: not present",
    }
}
```

Use a `Vec` for an ordered sequence and a `HashMap` for keyed lookup. Zexi's
`for item in &items` / `for item in &mut items` borrow elements; `for i in
0..n` is useful when more than one vector must be indexed together. Keep
parallel vectors aligned only within a small, explicit scope. For richer rows,
prefer a struct, as `FileRec` and `ExtStat` do in [`audit.zx`](../examples/audit.zx).

## 27.4 Qualify modules instead of renaming useful functions

Imports can be aliased, which is preferable to weakening a useful API just to
avoid an identifier collision:

```zx
use flag;
use sort as ordering;

fn main() -> i32 {
    let mut values: [i64; 5] = [9, 2, 7, 1, 4];
    ordering::i64(&mut values[0..5]);
    println(values[0], values[4]);
    0
}
```

```
1 9
```

`ordering::i64` and `flag::str` can coexist. This also keeps call sites
self-documenting: `json::parse`, `path::join`, and `bytes::index` show where an
operation comes from. Qualified imports are checked against a module's public
items; the language still has a compatibility flat namespace for some
unqualified imports, so prefer the qualified form in new code.

## 27.5 Use typed builders for structured output

Do not hand-assemble JSON by quoting strings and concatenating punctuation.
Build a `json::Value` tree and serialize it once; this correctly escapes quotes,
backslashes, and control bytes, and preserves integer values:

```zx
use json;

fn main() -> i32 {
    let mut report = json::object();
    report.set_str("tool", "zexi");
    report.set_int("files", 3);
    let mut warnings = json::array();
    warnings.push_str("one file could not be read");
    report.set("warnings", warnings);
    println(json::stringify(&report));
    0
}
```

```
{"tool":"zexi","files":3,"warnings":["one file could not be read"]}
```

The corresponding HTML rule is the inverse: pass untrusted strings to the
escaping `html` builders or escaped template placeholders; use a `|raw`
placeholder only for content you intentionally trust. See
[JSON and HTML](14-json-and-html.md).

## 27.6 A complete example is better than a clever snippet

[`examples/audit.zx`](../examples/audit.zx) is the repository's reference-size
command-line program. It demonstrates ownership, enums, generic helpers,
closures, `Result` handling, a bounded producer/consumer pipeline, atomics,
logging, flags, stable JSON construction, and readable text output. In
particular, it records file sizes during traversal rather than asking the
filesystem repeatedly, handles files that disappear during reads, sorts module
calls through an alias, and delegates JSON escaping to `json`.

Other examples are smaller by design: [`wordcount.zx`](../examples/wordcount.zx)
shows a focused streaming/text task, [`zxutils/`](../examples/zxutils/) shows a
multi-file command suite, [`site/`](../examples/site/) shows the web facade, and
[`minidb/`](../examples/minidb/) shows a larger project split into modules.
Choose the smallest example that resembles your problem, then use `audit.zx`
when you want a full-program design reference.

## 27.7 Keep documentation and behavior in sync

The Zexi code blocks in the Markdown documentation are checked against the
compiler. Before changing a public API or writing a new example, run:

```sh
go test ./...
python3 scripts/check_doc_examples.py --run
```

The documentation checker compiles all checked blocks and runs complete
examples whose output is shown beneath the code. Use `<!-- fragment -->` only
for intentionally incomplete snippets, and `<!-- check-only -->` for a valid
program that should not be executed (for example, a server). A code sample that
cannot be checked is a warning that it may have drifted from the implementation.
